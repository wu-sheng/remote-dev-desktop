package filegateway

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// runCleanup posts /control/cleanup and decodes the answer strictly.
func (x *tg) runCleanup(dry bool) CleanupResult {
	x.t.Helper()
	path := "/control/cleanup"
	if dry {
		path += "?dry_run=1"
	}
	code, _, rec := x.do("POST", path, "", nil)
	if code != 200 {
		x.t.Fatalf("cleanup: HTTP %d", code)
	}
	var got CleanupResult
	dec := json.NewDecoder(bytes.NewReader(rec.Body.Bytes()))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&got); err != nil {
		x.t.Fatalf("cleanup answer %s: %v", rec.Body.String(), err)
	}
	return got
}

// expireUpload makes a transfer that expires an hour from now, then moves the clock past it.
func (x *tg) expiringUpload(sess string) string {
	x.t.Helper()
	prefix := P
	if sess != "" {
		prefix = Q
	}
	return x.must(201, "POST", prefix, sess, map[string]any{"title": "old", "kind": "upload", "access": "upload", "ttl_hours": 1})["id"].(string)
}

// replaceWithSymlink moves the storage directory name out of the root and puts a symlink to
// it in its place. It returns where the directory went.
func (x *tg) replaceWithSymlink(name string) string {
	x.t.Helper()
	outside := filepath.Join(x.t.TempDir(), name)
	p := filepath.Join(x.root, name)
	if err := os.Rename(p, outside); err != nil {
		x.t.Fatal(err)
	}
	if err := os.Symlink(outside, p); err != nil {
		x.t.Fatal(err)
	}
	return outside
}

func mustExist(t *testing.T, p string) {
	t.Helper()
	if _, err := os.Lstat(p); err != nil {
		t.Errorf("%s removed: %v", p, err)
	}
}

// The answer is an object of nonnegative integers only, with no dry_run field: the CLI
// refuses anything else and adds dry_run itself.
func TestCleanupAnswerIsCountsOnly(t *testing.T) {
	x := newTest(t)
	os.WriteFile(filepath.Join(x.root, "partial", "dead.part"), []byte("x"), 0o600)
	count := regexp.MustCompile(`^(0|[1-9][0-9]*)$`)
	for _, path := range []string{"/control/cleanup?dry_run=1", "/control/cleanup"} {
		_, _, rec := x.do("POST", path, "", nil)
		dec := json.NewDecoder(bytes.NewReader(rec.Body.Bytes()))
		dec.UseNumber()
		var m map[string]any
		if err := dec.Decode(&m); err != nil {
			t.Fatal(err)
		}
		if _, ok := m["dry_run"]; ok {
			t.Errorf("%s: answer has dry_run: %s", path, rec.Body.String())
		}
		for k, v := range m {
			n, ok := v.(json.Number)
			if !ok || !count.MatchString(string(n)) {
				t.Errorf("%s: %s is %v, not a nonnegative integer", path, k, v)
			}
		}
		for _, k := range []string{"expired", "stale_staging", "partial_files", "orphans", "skipped_active", "failed"} {
			if _, ok := m[k]; !ok {
				t.Errorf("%s: %s missing", path, k)
			}
		}
	}
}

// A storage directory replaced by a symlink is neither listed nor deleted through: what it
// points at stays, the symlink stays, and cleanup reports a failure instead of removals.
func TestCleanupRefusesSymlinkedStorageDirs(t *testing.T) {
	for _, name := range []string{"partial", "meta", "inbox"} {
		t.Run(name, func(t *testing.T) {
			x := newTest(t)
			id := x.expiringUpload("")
			outside := x.replaceWithSymlink(name)
			bait := filepath.Join(outside, "orphan"+strings.Repeat("0", 26)+".json")
			os.WriteFile(bait, []byte("{}"), 0o600)
			x.clock = x.clock.Add(2 * time.Hour)
			for _, dry := range []bool{true, false} {
				got := x.runCleanup(dry)
				if got.Failed == 0 || got.PartialFiles != 0 || got.Orphans != 0 {
					t.Fatalf("dry %v: %+v", dry, got)
				}
				// The expired record's own entries are under the replaced directory (meta,
				// inbox) or not (partial): it is dropped only when that is safe.
				if name == "partial" && !dry && got.Expired != 1 {
					t.Fatalf("expired transfer not dropped: %+v", got)
				}
				if name != "partial" && !dry && (got.Expired != 0 || x.recs[id] == nil) {
					t.Fatalf("expired transfer dropped through a symlink: %+v", got)
				}
			}
			mustExist(t, bait)
			if name != "partial" {
				mustExist(t, filepath.Join(outside, map[string]string{"meta": id + ".json", "inbox": id}[name]))
			}
			if fi, err := os.Lstat(filepath.Join(x.root, name)); err != nil || fi.Mode()&os.ModeSymlink == 0 {
				t.Fatalf("symlink %s changed: %v", name, err)
			}
		})
	}
}

func TestCleanupRefusesSymlinkedSessions(t *testing.T) {
	x := newTest(t)
	id := x.expiringUpload(sessA)
	outside := x.replaceWithSymlink("sessions")
	orphan := filepath.Join(outside, sessB, strings.Repeat("e", 32))
	os.MkdirAll(orphan, 0o700)
	x.clock = x.clock.Add(2 * time.Hour)
	got := x.runCleanup(false)
	// The record's drop and the listing of sessions both fail.
	if got != (CleanupResult{Failed: 2}) {
		t.Fatalf("cleanup %+v", got)
	}
	if x.recs[id] == nil {
		t.Fatal("record forgotten although its directory was not removed")
	}
	mustExist(t, orphan)
	mustExist(t, filepath.Join(outside, sessA, id))
	mustExist(t, x.metaPath(id))
}

// A session directory replaced by a symlink is removed as a symlink: what it pointed at
// stays. The record inside cannot be dropped and counts as failed.
func TestCleanupSessionSymlinkRemovedNotFollowed(t *testing.T) {
	x := newTest(t)
	id := x.expiringUpload(sessA)
	outside := t.TempDir()
	keep := filepath.Join(outside, id, "keep.txt")
	os.MkdirAll(filepath.Dir(keep), 0o700)
	os.WriteFile(keep, []byte("x"), 0o600)
	sp := filepath.Join(x.root, "sessions", sessA)
	os.RemoveAll(sp)
	if err := os.Symlink(outside, sp); err != nil {
		t.Fatal(err)
	}
	x.clock = x.clock.Add(2 * time.Hour)
	if got := x.runCleanup(true); got != (CleanupResult{Expired: 1, Orphans: 1}) {
		t.Fatalf("dry run %+v", got)
	}
	mustExist(t, sp)
	got := x.runCleanup(false)
	if got != (CleanupResult{Failed: 1, Orphans: 1}) {
		t.Fatalf("cleanup %+v", got)
	}
	mustExist(t, keep)
	if _, err := os.Lstat(sp); !os.IsNotExist(err) {
		t.Fatalf("session symlink left: %v", err)
	}
	if x.recs[id] == nil {
		t.Fatal("record forgotten although its directory was not removed")
	}
}

// deepTree makes p with more nested directories than removeIn goes into.
func deepTree(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(p, strings.Repeat("d/", 20)), 0o700); err != nil {
		t.Fatal(err)
	}
}

// Entries that cannot be removed count as failed, not as removed, and stay listed in the
// next run; a session directory with one left is kept.
func TestCleanupCountsRemoveFailures(t *testing.T) {
	x := newTest(t)
	inboxID := x.expiringUpload("")
	deepTree(t, filepath.Join(x.root, "inbox", inboxID))
	orphan := filepath.Join(x.root, "sessions", sessB, strings.Repeat("e", 32))
	deepTree(t, orphan)
	deepTree(t, filepath.Join(x.root, "partial", "dead.part"))
	x.clock = x.clock.Add(2 * time.Hour)

	if got := x.runCleanup(true); got != (CleanupResult{Expired: 1, PartialFiles: 1, Orphans: 1}) {
		t.Fatalf("dry run %+v", got)
	}
	for i := 0; i < 2; i++ {
		if got := x.runCleanup(false); got != (CleanupResult{Failed: 3}) {
			t.Fatalf("run %d: %+v", i, got)
		}
	}
	if x.recs[inboxID] == nil {
		t.Fatal("record forgotten although its directory was not removed")
	}
	mustExist(t, x.metaPath(inboxID))
	mustExist(t, orphan)
	mustExist(t, filepath.Join(x.root, "sessions", sessB))
}

// A storage directory that is not a directory at all, or missing, counts as failed; the
// others are still cleaned.
func TestCleanupListingFailures(t *testing.T) {
	x := newTest(t)
	p := filepath.Join(x.root, "partial")
	os.RemoveAll(p)
	os.WriteFile(p, []byte("x"), 0o600)
	os.RemoveAll(filepath.Join(x.root, "inbox"))
	orphan := filepath.Join(x.root, "sessions", sessB, strings.Repeat("e", 32))
	os.MkdirAll(orphan, 0o700)
	if got := x.runCleanup(false); got != (CleanupResult{Failed: 2, Orphans: 1}) {
		t.Fatalf("cleanup %+v", got)
	}
	if _, err := os.Lstat(filepath.Join(x.root, "sessions", sessB)); !os.IsNotExist(err) {
		t.Fatalf("empty session directory left: %v", err)
	}
	mustExist(t, p)
}
