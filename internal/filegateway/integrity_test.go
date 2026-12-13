package filegateway

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mountBody() map[string]any {
	return map[string]any{"title": "M", "kind": "mount", "access": "both"}
}

// A session directory replaced by a symlink is never followed by delete: nothing outside the
// root is removed, the error is reported and the record is kept.
func TestDropRefusesSymlinkedParent(t *testing.T) {
	x := newTest(t)
	id := x.must(201, "POST", Q, sessA, mountBody())["id"].(string)
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(outside, id), 0o700); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(outside, id, "keep.txt")
	os.WriteFile(keep, []byte("x"), 0o600)
	sp := filepath.Join(x.root, "sessions", sessA)
	if err := os.RemoveAll(sp); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, sp); err != nil {
		t.Fatal(err)
	}
	x.must(500, "DELETE", Q+"/"+id, sessA, nil)
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("file outside the root removed: %v", err)
	}
	if x.recs[id] == nil {
		t.Fatal("record forgotten although its directory was not removed")
	}
	if _, err := os.Stat(x.metaPath(id)); err != nil {
		t.Fatalf("metadata removed: %v", err)
	}
	if err := x.drop(x.recs[id]); err == nil {
		t.Fatal("drop returned no error")
	}
}

func TestDropRemovesFrozenSnapshot(t *testing.T) {
	x := newTest(t)
	id := x.must(201, "POST", Q, sessA, map[string]any{"title": "S", "kind": "download", "access": "download"})["id"].(string)
	x.must(200, "PUT", Q+"/"+id+"/files/a.txt", sessA, "abc")
	x.must(200, "POST", Q+"/"+id+"/complete", sessA, nil)
	x.must(200, "DELETE", Q+"/"+id, sessA, nil)
	if _, err := os.Lstat(filepath.Join(x.root, "sessions", sessA, id)); !os.IsNotExist(err) {
		t.Fatalf("snapshot directory left: %v", err)
	}
	if _, err := os.Lstat(x.metaPath(id)); !os.IsNotExist(err) {
		t.Fatalf("metadata left: %v", err)
	}
}

// A session directory that is a symlink is refused when creating, never written through.
func TestCreateRefusesSymlinkedSession(t *testing.T) {
	x := newTest(t)
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(x.root, "sessions", sessB)); err != nil {
		t.Fatal(err)
	}
	x.must(500, "POST", Q, sessB, mountBody())
	if ents, _ := os.ReadDir(outside); len(ents) != 0 {
		t.Fatalf("created outside the root: %v", ents)
	}
	// The sessions directory itself replaced after startup.
	sessions := filepath.Join(x.root, "sessions")
	os.Rename(sessions, sessions+".old")
	if err := os.Symlink(outside, sessions); err != nil {
		t.Fatal(err)
	}
	x.must(500, "POST", Q, sessA, mountBody())
	if ents, _ := os.ReadDir(outside); len(ents) != 0 {
		t.Fatalf("created outside the root: %v", ents)
	}
}

// A file hard-linked into storage is not listed, served or chmodded by complete.
func TestHardlinkNotExposed(t *testing.T) {
	x := newTest(t)
	id := x.must(201, "POST", P, "", map[string]any{"title": "U", "kind": "upload", "access": "upload", "max_files": 3})["id"].(string)
	x.must(200, "PUT", P+"/"+id+"/files/ok.txt", "", "fine")
	secret := filepath.Join(filepath.Dir(x.root), "secret.txt")
	if err := os.WriteFile(secret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(secret, filepath.Join(x.root, "inbox", id, "linked.txt")); err != nil {
		t.Skipf("hard links unavailable: %v", err)
	}
	m := x.must(200, "GET", P+"/"+id, "", nil)
	if got := strings.Join(names(m), ","); got != "ok.txt" {
		t.Fatalf("files = %q, want ok.txt only", got)
	}
	x.must(200, "POST", P+"/"+id+"/complete", "", nil)
	if fi, _ := os.Stat(secret); fi.Mode().Perm() != 0o600 {
		t.Fatalf("outside file chmodded to %v", fi.Mode().Perm())
	}
	if fi, _ := os.Stat(filepath.Join(x.root, "inbox", id, "ok.txt")); fi.Mode().Perm() != 0o400 {
		t.Fatalf("uploaded file mode %v, want 0400", fi.Mode().Perm())
	}

	d := x.must(201, "POST", P, "", mountBody())["id"].(string)
	if err := os.Link(secret, filepath.Join(x.root, "inbox", d, "linked.txt")); err != nil {
		t.Fatal(err)
	}
	x.must(404, "GET", P+"/"+d+"/files/linked.txt", "", nil)
}

// Uploads in flight count against free space, so concurrent uploads cannot overcommit it.
func TestReservationCountsInFlight(t *testing.T) {
	x := newTest(t)
	x.freeSpace = func(string) (int64, error) { return x.lim.reserveBytes + 100, nil }
	id := x.must(201, "POST", P, "", mountBody())["id"].(string)
	x.reserved = 60 // another upload of 60 bytes is being received
	x.must(507, "PUT", P+"/"+id+"/files/a.txt", "", strings.Repeat("a", 50))
	x.reserved = 0
	x.must(200, "PUT", P+"/"+id+"/files/a.txt", "", strings.Repeat("a", 50))
	if x.reserved != 0 || x.recs[id].puts != 0 {
		t.Fatalf("reservation not released: %d bytes, %d puts", x.reserved, x.recs[id].puts)
	}
}

func TestCompleteWaitsForUploads(t *testing.T) {
	x := newTest(t)
	id := x.must(201, "POST", P, "", map[string]any{"title": "U", "kind": "upload", "access": "upload"})["id"].(string)
	x.must(200, "PUT", P+"/"+id+"/files/a.txt", "", "a")
	x.recs[id].puts = 1
	x.must(409, "POST", P+"/"+id+"/complete", "", nil)
	x.recs[id].puts = 0
	x.must(200, "POST", P+"/"+id+"/complete", "", nil)
}

// A view holds a copy of its record, so it can be encoded after g.mu is released.
func TestViewIsCopy(t *testing.T) {
	x := newTest(t)
	id := x.must(201, "POST", P, "", mountBody())["id"].(string)
	x.mu.Lock()
	v, err := x.view(x.recs[id], scope{})
	x.mu.Unlock()
	if err != nil || v.record == x.recs[id] {
		t.Fatalf("view shares the record (err %v)", err)
	}
}
