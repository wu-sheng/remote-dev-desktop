package demogateway

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPublicationLifetime(t *testing.T) {
	dir := t.TempDir()
	g, fp, clock := envGateway(t, dir)
	fp.up(4000, 11)
	a := register(t, g, "app", 4000, sessA, "/w/a")
	signIn(t, g, a)
	clock.Add(365 * 24 * time.Hour)
	g.mu.Lock()
	g.pruneLocked()
	g.mu.Unlock()
	must(t, len(g.sessions) == 0 && len(g.list()) == 1, "visitor expiry ended the publication")
	signIn(t, g, a)
	g.issueGrant(a.ID, "/")
	g.Close()
	reopen := func() *Gateway {
		next, _, _ := envGateway(t, dir, func(o *Options) { o.Prober = fp })
		return next
	}
	next := reopen()
	ds := next.list()
	must(t, len(ds) == 1 && ds[0] == a && len(next.grants) == 0 && len(next.sessions) == 0, "restored: %+v", ds)
	must(t, control(next, "DELETE", "/demos/"+a.ID, "", SessionHeader, sessB).Code == 403, "wrong session deleted")
	next.Close()
	fp.up(4000, 12)
	next = reopen()
	ds = next.list()
	must(t, len(ds) == 1 && ds[0].Status == StatusOffline && ds[0].ID == a.ID, "adopted a different listener: %+v", ds)
	resume := func(g *Gateway, id string, inode int) int {
		var body map[string]any
		json.Unmarshal([]byte(regBody("app", 4000, sessA, "/w/a")), &body)
		body["resume_id"], body["listener_inode"] = id, inode
		b, _ := json.Marshal(body)
		return control(g, "POST", "/demos", string(b), SessionHeader, sessA).Code
	}
	must(t, resume(next, a.ID, 11) == 409 && resume(next, "aaaaaaaaaaaaaaaa", 12) == 409, "unrelated resume accepted")
	must(t, resume(next, a.ID, 12) == 200 && next.list()[0] == a, "original link did not recover")
	next.Close()
	next = reopen()
	must(t, next.list()[0] == a, "reconnect did not persist")
	must(t, control(next, "DELETE", "/demos/"+a.ID, "", SessionHeader, sessA).Code == 204, "delete failed")
	next.Close()
	next = reopen()
	must(t, resume(next, a.ID, 12) == 409 && len(next.list()) == 0, "resurrected unpublished site")
}

func TestDifferentBootNeverReusesInode(t *testing.T) {
	dir := t.TempDir()
	g, fp, _ := envGateway(t, dir)
	fp.up(4000, 11)
	g.bootID = "previous-boot"
	a := register(t, g, "app", 4000, sessA, "/w/a")
	g.Close()
	for i := 0; i < 2; i++ {
		g, _, _ = envGateway(t, dir, func(o *Options) { o.Prober = fp })
		ds := g.list()
		must(t, len(ds) == 1 && ds[0].ID == a.ID && ds[0].Status == StatusOffline, "reused inode on another boot: %+v", ds)
		fp.up(4001, 12)
		b := register(t, g, "another", 4001, sessB, "/w/b")
		must(t, control(g, "DELETE", "/demos/"+b.ID, "").Code == 204, "desktop delete failed")
		g.Close()
	}
}

func TestCatalogFailureDoesNotChangeRoutes(t *testing.T) {
	dir := t.TempDir()
	g, fp, _ := envGateway(t, dir)
	fp.up(4000, 11)
	fp.up(4001, 12)
	a := register(t, g, "app", 4000, sessA, "/w/a")
	path := g.store.publications
	info, err := os.Stat(path)
	must(t, err == nil && info.Mode().Perm() == 0600, "file permissions: %v %v", info, err)
	g.store.publications = filepath.Join(dir, "missing", "file")
	must(t, control(g, "DELETE", "/demos/"+a.ID, "").Code == 503, "revoked despite failed save")
	must(t, control(g, "POST", "/demos", regBody("other", 4001, sessB, "/w/b")).Code == 503, "published despite failed save")
	ds := g.list()
	must(t, len(ds) == 1 && ds[0] == a, "lost live publication: %+v", ds)
	g.Close()
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err = New(Options{StateDir: dir})
	must(t, err != nil, "silently discarded invalid catalog")
}
