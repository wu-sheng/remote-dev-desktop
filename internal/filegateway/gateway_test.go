package filegateway

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const sessA, sessB = "cd7e1d58e4ae4170", "0123456789abcdef"

type tg struct {
	*gateway
	t     *testing.T
	clock time.Time
}

func newTest(t *testing.T) *tg {
	t.Helper()
	lim := productionLimits()
	lim.maxFileBytes, lim.reserveBytes, lim.maxConcurrent = 64, 1000, 2
	lim.maxUploadFiles, lim.maxDownloadFiles, lim.maxRequestFiles = 3, 5, 100
	g, err := newGateway(filepath.Join(t.TempDir(), "transfers"), lim)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { // snapshots are read-only; let TempDir remove them
		filepath.Walk(g.root, func(p string, fi os.FileInfo, _ error) error {
			if fi != nil && fi.IsDir() {
				os.Chmod(p, 0o700)
			}
			return nil
		})
	})
	x := &tg{gateway: g, t: t, clock: time.UnixMilli(1_800_000_000_000)}
	g.now = func() time.Time { return x.clock }
	g.freeSpace = func(string) (int64, error) { return 1 << 40, nil }
	return x
}

// do sends a request; sess "" is the browser (with X-Desk-Request), otherwise an agent.
func (x *tg) do(method, path, sess string, body any) (int, map[string]any, *httptest.ResponseRecorder) {
	x.t.Helper()
	var rd io.Reader = http.NoBody
	switch b := body.(type) {
	case string:
		rd = strings.NewReader(b)
	case []byte:
		rd = bytes.NewReader(b)
	case nil:
	default:
		j, _ := json.Marshal(b)
		rd = bytes.NewReader(j)
	}
	req := httptest.NewRequest(method, path, rd)
	if sess != "" {
		req.Header.Set(sessionHeader, sess)
	} else {
		req.Header.Set("X-Desk-Request", "1")
	}
	rec := httptest.NewRecorder()
	x.handler.ServeHTTP(rec, req)
	var m map[string]any
	if strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
			x.t.Fatalf("%s %s: bad JSON: %v", method, path, err)
		}
	}
	if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		x.t.Fatalf("%s %s: missing no-store/nosniff", method, path)
	}
	return rec.Code, m, rec
}

func (x *tg) must(code int, method, path, sess string, body any) map[string]any {
	x.t.Helper()
	got, m, rec := x.do(method, path, sess, body)
	if got != code {
		x.t.Fatalf("%s %s = %d, want %d: %s", method, path, got, code, rec.Body.String())
	}
	return m
}

func names(m map[string]any) []string {
	var out []string
	for _, f := range m["files"].([]any) {
		out = append(out, f.(map[string]any)["name"].(string))
	}
	return out
}

const P, Q = publicPrefix, privatePrefix

func TestUploadRequestLifecycle(t *testing.T) {
	x := newTest(t)
	m := x.must(201, "POST", P, "", map[string]any{"title": "Logs", "kind": "upload", "access": "upload",
		"min_files": 2, "extensions": []string{".txt", ".log"}})
	id := m["id"].(string)
	if !idRE.MatchString(id) || m["directory"] != nil || m["status"] != "active" || m["max_files"].(float64) != 3 {
		t.Fatalf("create = %v", m)
	}
	if fi, _ := os.Stat(filepath.Join(x.root, "inbox", id)); fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", fi.Mode())
	}
	f := P + "/" + id + "/files/"
	x.must(200, "PUT", f+"a.txt", "", "hello")
	x.must(409, "PUT", f+"a.txt", "", "again")         // no overwrite
	x.must(415, "PUT", f+"b.exe", "", "x")             // extension
	x.must(409, "POST", P+"/"+id+"/complete", "", nil) // min_files 2
	x.must(403, "GET", f+"a.txt", "", nil)             // upload-only: no web download
	x.must(403, "GET", P+"/"+id+"/zip", "", nil)
	x.must(200, "PUT", f+"b.LOG", "", "")
	m = x.must(200, "PUT", f+"c.txt", "", "c")
	x.must(409, "PUT", f+"d.txt", "", "d") // max_files
	m = x.must(200, "DELETE", f+"c.txt", "", nil)
	if got := names(m); strings.Join(got, ",") != "a.txt,b.LOG" {
		t.Fatalf("files %v", got)
	}
	m = x.must(200, "POST", P+"/"+id+"/complete", "", nil)
	if m["status"] != "completed" {
		t.Fatal(m)
	}
	if fi, _ := os.Stat(filepath.Join(x.root, "inbox", id, "a.txt")); fi.Mode().Perm() != 0o400 {
		t.Fatalf("completed file mode %v", fi.Mode())
	}
	x.must(409, "PUT", f+"e.txt", "", "e")
	x.must(409, "DELETE", f+"a.txt", "", nil)
	x.must(200, "DELETE", P+"/"+id, "", nil)
	x.must(404, "GET", P+"/"+id, "", nil)
	if _, err := os.Lstat(filepath.Join(x.root, "inbox", id)); !os.IsNotExist(err) {
		t.Fatal("directory left behind")
	}
}

// readZip returns the archive's names and contents, joined as name=content.
func readZip(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
	if rec.Code != 200 || err != nil {
		t.Fatalf("zip %d %v", rec.Code, err)
	}
	var out []string
	for _, f := range zr.File {
		r, _ := f.Open()
		b, _ := io.ReadAll(r)
		r.Close()
		out = append(out, f.Name+"="+string(b))
	}
	return strings.Join(out, ",")
}

func TestPersonalUploadBoth(t *testing.T) {
	x := newTest(t)
	m := x.must(201, "POST", P, "", map[string]any{"title": "Inbox", "kind": "upload", "access": "both"})
	id := m["id"].(string)
	if m["access"] != "both" || m["status"] != "active" || m["session_id"] != nil {
		t.Fatalf("create = %v", m)
	}
	f := P + "/" + id + "/files/"
	x.must(200, "PUT", f+"a.txt", "", "aa")
	x.must(200, "PUT", f+"b.txt", "", "b")
	check := func(when string) {
		_, _, rec := x.do("GET", f+"a.txt", "", nil)
		if rec.Code != 200 || rec.Body.String() != "aa" ||
			!strings.HasPrefix(rec.Header().Get("Content-Disposition"), `attachment; filename="a.txt"`) {
			t.Fatalf("%s: get %d %q", when, rec.Code, rec.Body.String())
		}
		_, _, rec = x.do("GET", P+"/"+id+"/zip", "", nil)
		if got := readZip(t, rec); got != "a.txt=aa,b.txt=b" {
			t.Fatalf("%s: zip %s", when, got)
		}
		_, _, rec = x.do("GET", P+"/"+id+"/zip?name=b.txt", "", nil)
		if got := readZip(t, rec); got != "b.txt=b" {
			t.Fatalf("%s: zip one %s", when, got)
		}
		x.must(404, "GET", f+"nope.txt", "", nil)
	}
	check("before complete")
	if m = x.must(200, "POST", P+"/"+id+"/complete", "", nil); m["status"] != "completed" {
		t.Fatal(m)
	}
	check("after complete")
	x.must(409, "PUT", f+"c.txt", "", "c")
	x.must(409, "DELETE", f+"a.txt", "", nil)

	// Upload-only from the browser still has no web download, before or after Complete.
	u := x.must(201, "POST", P, "", map[string]any{"title": "U", "kind": "upload", "access": "upload"})["id"].(string)
	x.must(200, "PUT", P+"/"+u+"/files/a.txt", "", "a")
	x.must(403, "GET", P+"/"+u+"/files/a.txt", "", nil)
	x.must(403, "GET", P+"/"+u+"/zip", "", nil)
	x.must(200, "POST", P+"/"+u+"/complete", "", nil)
	x.must(403, "GET", P+"/"+u+"/files/a.txt", "", nil)
	x.must(403, "GET", P+"/"+u+"/zip", "", nil)
}

func TestAgentUploadStaysUploadOnly(t *testing.T) {
	x := newTest(t)
	for _, access := range []string{"both", "download", ""} {
		x.must(400, "POST", Q, sessA, map[string]any{"title": "t", "kind": "upload", "access": access})
	}
	id := x.must(201, "POST", Q, sessA, map[string]any{"title": "Logs", "kind": "upload", "access": "upload"})["id"].(string)
	f := P + "/" + id + "/files/"
	x.must(200, "PUT", f+"a.txt", "", "a")
	x.must(403, "GET", f+"a.txt", "", nil)
	x.must(403, "GET", P+"/"+id+"/zip", "", nil)
	// Even a record changed on disk to access both stays unreadable from the web.
	x.mu.Lock()
	x.recs[id].Access = accessBoth
	x.mu.Unlock()
	x.must(403, "GET", f+"a.txt", "", nil)
	x.must(403, "GET", P+"/"+id+"/zip", "", nil)
	x.mu.Lock()
	x.recs[id].Access = accessUpload
	x.mu.Unlock()
	x.must(200, "POST", P+"/"+id+"/complete", "", nil)
	x.must(403, "GET", f+"a.txt", "", nil)
	x.must(403, "GET", P+"/"+id+"/zip", "", nil)
}

func TestArchiveForLargeRequest(t *testing.T) {
	x := newTest(t)
	x.must(400, "POST", P, "", map[string]any{"title": "t", "kind": "upload", "access": "upload", "max_files": 10, "extensions": []string{".txt"}})
	id := x.must(201, "POST", P, "", map[string]any{"title": "t", "kind": "upload", "access": "upload", "min_files": 8, "max_files": 10})["id"].(string)
	x.must(200, "PUT", P+"/"+id+"/files/all.zip", "", "PK")
	x.must(200, "POST", P+"/"+id+"/complete", "", nil)
}

func TestAgentDownloadSnapshot(t *testing.T) {
	x := newTest(t)
	m := x.must(201, "POST", Q, sessA, map[string]any{"title": "Report", "kind": "download", "access": "download", "session_title": "Build"})
	id := m["id"].(string)
	dir := m["directory"].(string)
	if m["status"] != "staging" || dir != filepath.Join(x.root, "sessions", sessA, id) || m["session_id"] != sessA {
		t.Fatalf("create = %v", m)
	}
	// Staging is hidden from the browser and events; other sessions never see it.
	if l := x.must(200, "GET", P, "", nil); len(l["transfers"].([]any)) != 0 {
		t.Fatal("staging listed")
	}
	x.must(404, "GET", P+"/"+id, "", nil)
	x.must(404, "GET", Q+"/"+id, sessB, nil)
	x.must(404, "PUT", Q+"/"+id+"/files/x.txt", sessB, "x")
	x.must(404, "DELETE", Q+"/"+id, sessB, nil)
	x.must(409, "POST", Q+"/"+id+"/complete", sessA, nil) // empty
	x.must(200, "PUT", Q+"/"+id+"/files/report.html", sessA, "<script>x</script>")
	x.must(200, "PUT", Q+"/"+id+"/files/b.txt", sessA, "bb")
	if e := x.must(200, "GET", "/control/events", "", nil); len(e["events"].([]any)) != 0 {
		t.Fatal("staging in events")
	}
	m = x.must(200, "POST", Q+"/"+id+"/complete", sessA, nil)
	if m["status"] != "active" {
		t.Fatal(m)
	}
	x.must(409, "PUT", Q+"/"+id+"/files/c.txt", sessA, "c")
	x.must(403, "PUT", P+"/"+id+"/files/c.txt", "", "c")
	x.must(403, "DELETE", P+"/"+id+"/files/b.txt", "", nil)
	m = x.must(200, "GET", P+"/"+id, "", nil)
	if m["directory"] != nil || m["session_title"] != "Build" {
		t.Fatal(m)
	}
	_, _, rec := x.do("GET", P+"/"+id+"/files/report.html", "", nil)
	if rec.Code != 200 || rec.Body.String() != "<script>x</script>" ||
		rec.Header().Get("Content-Type") != "application/octet-stream" ||
		!strings.HasPrefix(rec.Header().Get("Content-Disposition"), `attachment; filename="report.html"`) {
		t.Fatalf("download %d %v", rec.Code, rec.Header())
	}
	_, _, rec = x.do("GET", P+"/"+id+"/zip?name=b.txt&name=report.html&name=b.txt", "", nil)
	zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
	if rec.Code != 200 || err != nil || len(zr.File) != 2 || zr.File[0].Name != "b.txt" {
		t.Fatalf("zip %d %v", rec.Code, err)
	}
	r, _ := zr.File[0].Open()
	if b, _ := io.ReadAll(r); string(b) != "bb" {
		t.Fatal("zip content")
	}
	x.must(404, "GET", P+"/"+id+"/zip?name=nope.txt", "", nil)
	m = x.must(200, "POST", P+"/"+id+"/complete", "", nil) // Done
	if m["status"] != "completed" {
		t.Fatal(m)
	}
	e := x.must(200, "GET", "/control/events", "", nil)["events"].([]any)
	if len(e) != 1 || e[0].(map[string]any)["status"] != "completed" || e[0].(map[string]any)["title"] != nil {
		t.Fatalf("events %v", e)
	}
}

func TestMountRotationAndRestart(t *testing.T) {
	x := newTest(t)
	m := x.must(201, "POST", Q, sessA, map[string]any{"title": "Work", "kind": "mount", "access": "both"})
	id, dir := m["id"].(string), m["directory"].(string)
	os.WriteFile(filepath.Join(dir, "agent.txt"), []byte("hi"), 0o600)
	os.Symlink("/etc/passwd", filepath.Join(dir, "link.txt"))
	os.Mkdir(filepath.Join(dir, "sub"), 0o700)
	m = x.must(200, "GET", P+"/"+id, "", nil)
	if strings.Join(names(m), ",") != "agent.txt" {
		t.Fatalf("files %v", names(m))
	}
	x.must(404, "GET", P+"/"+id+"/files/link.txt", "", nil)
	x.must(200, "PUT", P+"/"+id+"/files/user.txt", "", "u")
	x.must(200, "POST", P+"/"+id+"/unmount", "", nil)
	x.must(409, "GET", P+"/"+id+"/files/agent.txt", "", nil)
	x.must(409, "PUT", P+"/"+id+"/files/z.txt", "", "z")
	m = x.must(200, "POST", Q+"/"+id+"/mount", sessA, nil)
	nid := m["id"].(string)
	if nid == id || m["status"] != "active" || m["directory"] == dir {
		t.Fatal(m)
	}
	x.must(404, "GET", P+"/"+id, "", nil)
	x.must(404, "GET", P+"/"+id+"/files/agent.txt", "", nil)

	// A new gateway over the same root sees the same transfers.
	g2, err := newGateway(x.root, x.lim)
	if err != nil {
		t.Fatal(err)
	}
	if len(g2.recs) != 1 || g2.recs[nid] == nil || g2.recs[nid].Status != "active" {
		t.Fatalf("after restart: %v", g2.recs)
	}
}

func TestValidation(t *testing.T) {
	x := newTest(t)
	base := map[string]any{"title": "t", "kind": "upload", "access": "upload"}
	with := func(k string, v any) map[string]any {
		m := map[string]any{}
		for a, b := range base {
			m[a] = b
		}
		m[k] = v
		return m
	}
	for _, body := range []any{
		with("session_id", sessA), with("session_title", "x"), with("path", "/tmp"), with("kind", "download"),
		with("access", "download"), with("access", ""), with("title", ""), with("title", "a\x00b"), with("ttl_hours", 337),
		map[string]any{"title": "t", "kind": "upload", "access": "upload", "sensitive": true, "ttl_hours": 25},
		with("extensions", []string{"txt"}), with("extensions", []string{".TXT"}), with("min_files", 0),
		with("max_files", 0), map[string]any{"title": "t", "kind": "mount", "access": "both", "min_files": 1},
		`{"title":"t","kind":"upload","access":"upload"} {}`, `not json`,
	} {
		if code, _, rec := x.do("POST", P, "", body); code != 400 {
			t.Errorf("POST %v = %d %s", body, code, rec.Body)
		}
	}
	m := x.must(201, "POST", P, "", with("sensitive", true))
	if m["expires_at"].(float64)-m["created_at"].(float64) != 24*3600*1000 {
		t.Fatal("sensitive default ttl")
	}
	id := m["id"].(string)
	// Header separation and CSRF header.
	req := httptest.NewRequest("POST", P, strings.NewReader(`{}`))
	rec := httptest.NewRecorder()
	x.handler.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Fatalf("no X-Desk-Request = %d", rec.Code)
	}
	req = httptest.NewRequest("GET", P, nil)
	req.Header.Set(sessionHeader, sessA)
	rec = httptest.NewRecorder()
	x.handler.ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Fatalf("public with session header = %d", rec.Code)
	}
	for _, s := range []string{"", "../x", "a/b", strings.Repeat("a", 65)} {
		req = httptest.NewRequest("GET", Q, nil)
		req.Header.Set(sessionHeader, s)
		rec = httptest.NewRecorder()
		x.handler.ServeHTTP(rec, req)
		if rec.Code != 401 {
			t.Fatalf("session %q = %d", s, rec.Code)
		}
	}
	// Names and ids.
	for _, n := range []string{"%2E%2E", ".git", "a%2Fb", "a%5Cb", "a%00b", "%20pad", "bidi%E2%80%AE"} {
		x.must(400, "PUT", P+"/"+id+"/files/"+n, "", "x")
	}
	if code, _, _ := x.do("PUT", P+"/"+id+"/files/..", "", "x"); code < 300 {
		t.Fatal("dot-dot accepted")
	}
	x.must(404, "GET", P+"/ABCDEF", "", nil)
	x.must(404, "GET", P+"/"+strings.ToUpper(id), "", nil)
	// Sizes, space and lengths.
	x.must(413, "PUT", P+"/"+id+"/files/big.txt", "", strings.Repeat("x", 65))
	req = httptest.NewRequest("PUT", P+"/"+id+"/files/n.txt", strings.NewReader("abc"))
	req.Header.Set("X-Desk-Request", "1")
	req.ContentLength = -1
	rec = httptest.NewRecorder()
	x.handler.ServeHTTP(rec, req)
	if rec.Code != 411 {
		t.Fatalf("no length = %d", rec.Code)
	}
	req = httptest.NewRequest("PUT", P+"/"+id+"/files/n.txt", strings.NewReader("abc"))
	req.Header.Set("X-Desk-Request", "1")
	req.ContentLength = 2
	rec = httptest.NewRecorder()
	x.handler.ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Fatalf("long body = %d", rec.Code)
	}
	x.freeSpace = func(string) (int64, error) { return 1003, nil }
	x.must(507, "PUT", P+"/"+id+"/files/n.txt", "", "abcd")
	x.freeSpace = func(string) (int64, error) { return 1 << 40, nil }
	x.sem <- struct{}{}
	x.sem <- struct{}{}
	x.must(429, "PUT", P+"/"+id+"/files/n.txt", "", "abcd")
	<-x.sem
	<-x.sem
	if ents, _ := os.ReadDir(filepath.Join(x.root, "partial")); len(ents) != 0 {
		t.Fatal("partial files left")
	}
	// Error bodies never echo user content.
	_, m, _ = x.do("PUT", P+"/"+id+"/files/secret-name.exe%00", "", "x")
	if strings.Contains(m["error"].(string), "secret") {
		t.Fatal("error echoes input")
	}
}

func TestCleanup(t *testing.T) {
	x := newTest(t)
	keep := x.must(201, "POST", P, "", map[string]any{"title": "keep", "kind": "mount", "access": "both", "ttl_hours": 48})["id"].(string)
	old := x.must(201, "POST", P, "", map[string]any{"title": "old", "kind": "upload", "access": "upload", "ttl_hours": 1})["id"].(string)
	busy := x.must(201, "POST", Q, sessA, map[string]any{"title": "busy", "kind": "upload", "access": "upload", "ttl_hours": 1})["id"].(string)
	stage := x.must(201, "POST", Q, sessA, map[string]any{"title": "s", "kind": "download", "access": "download"})["id"].(string)
	x.must(200, "PUT", Q+"/"+stage+"/files/a.txt", sessA, "a")
	os.WriteFile(filepath.Join(x.root, "partial", "dead.part"), []byte("x"), 0o600)
	os.Mkdir(filepath.Join(x.root, "inbox", strings.Repeat("f", 32)), 0o700)
	os.MkdirAll(filepath.Join(x.root, "sessions", sessB, strings.Repeat("e", 32)), 0o700)
	x.recs[busy].busy++
	x.clock = x.clock.Add(2 * time.Hour)
	x.must(410, "GET", P+"/"+old, "", nil)

	want := CleanupResult{Expired: 1, StaleStaging: 1, PartialFiles: 1, Orphans: 2, SkippedActive: 1}
	var got CleanupResult
	_, _, rec := x.do("POST", "/control/cleanup?dry_run=1", "", nil)
	json.Unmarshal(rec.Body.Bytes(), &got)
	if got != want || len(x.recs) != 4 {
		t.Fatalf("dry run %+v", got)
	}
	x.must(400, "POST", "/control/cleanup?dry_run=0", "", nil)
	_, _, rec = x.do("POST", "/control/cleanup", "", nil)
	got = CleanupResult{}
	json.Unmarshal(rec.Body.Bytes(), &got)
	if got != want || len(x.recs) != 2 || x.recs[keep] == nil || x.recs[busy] == nil {
		t.Fatalf("cleanup %+v %v", got, x.recs)
	}
	for _, p := range []string{"partial/dead.part", "inbox/" + old, "sessions/" + sessB, "sessions/" + sessA + "/" + stage, "meta/" + old + ".json"} {
		if _, err := os.Lstat(filepath.Join(x.root, p)); !os.IsNotExist(err) {
			t.Errorf("%s left", p)
		}
	}
	x.recs[busy].busy--
	_, _, rec = x.do("POST", "/control/cleanup", "", nil)
	got = CleanupResult{}
	json.Unmarshal(rec.Body.Bytes(), &got)
	if got != (CleanupResult{Expired: 1}) {
		t.Fatalf("second cleanup %+v", got)
	}
}

func TestStorageSymlinkRefused(t *testing.T) {
	x := newTest(t)
	m := x.must(201, "POST", Q, sessA, map[string]any{"title": "w", "kind": "mount", "access": "both"})
	dir := m["directory"].(string)
	os.RemoveAll(dir)
	os.Symlink(t.TempDir(), dir)
	x.must(500, "GET", P+"/"+m["id"].(string), "", nil)
	x.must(500, "PUT", P+"/"+m["id"].(string)+"/files/a.txt", "", "a")
	if _, err := New("relative/path"); err == nil {
		t.Fatal("relative root accepted")
	}
}

func TestIndependentRangeCapacity(t *testing.T) {
	x := newTest(t)
	m := x.must(201, "POST", Q, sessA, map[string]any{"title": "Test", "kind": "mount", "access": "both"})
	path := P + "/" + m["id"].(string) + "/files/test.txt"
	x.must(200, "PUT", path, "", "hello")
	read := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Range", "bytes=1-2")
		rec := httptest.NewRecorder()
		x.handler.ServeHTTP(rec, req)
		return rec
	}
	for range cap(x.sem) {
		x.sem <- struct{}{}
	}
	if r := read(); r.Code != 206 || r.Body.String() != "el" || len(x.ranges) != 0 {
		t.Fatal("range failed or slot not released")
	}
	for range cap(x.sem) {
		<-x.sem
	}
	for range cap(x.ranges) {
		x.ranges <- struct{}{}
	}
	if r := read(); r.Code != 429 || r.Header().Get("Retry-After") == "" {
		t.Fatal("expected retry when range slots are full")
	}
	x.must(200, "GET", path, "", nil)
}

func TestPublicationTime(t *testing.T) {
	x := newTest(t)
	m := x.must(201, "POST", Q, sessA, map[string]any{"title": "build", "kind": "download", "access": "download"})
	id := m["id"].(string)
	if _, ok := m["published_at"]; ok {
		t.Fatal("staged download has a publication time")
	}
	x.must(200, "PUT", Q+"/"+id+"/files/test.txt", sessA, "data")
	x.clock = x.clock.Add(time.Minute)
	x.must(200, "POST", Q+"/"+id+"/complete", sessA, nil)
	want := float64(x.clock.UnixMilli())
	x.clock = x.clock.Add(time.Minute)
	if got := x.must(200, "GET", P+"/"+id, "", nil)["published_at"]; got != want {
		t.Fatal(got)
	}
	if got := x.must(200, "POST", P+"/"+id+"/complete", "", nil)["published_at"]; got != want {
		t.Fatal(got)
	}
}
