package codeview

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type server struct {
	*env
	m   *Module
	srv *httptest.Server
}

func newServer(t *testing.T) *server {
	e := newEnv(t)
	m := New(Options{Home: e.home, AOEConfig: e.aoe, StateDir: e.state, Owner: "Sheng"})
	e.svc = m.svc
	mux := http.NewServeMux()
	m.Register(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &server{env: e, m: m, srv: srv}
}

func (s *server) get(t *testing.T, path string, into any) *http.Response {
	t.Helper()
	resp, err := http.Get(s.srv.URL + path)
	must(t, err)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if into != nil {
		if err := json.Unmarshal(b, into); err != nil {
			t.Fatalf("GET %s: %d %q: %v", path, resp.StatusCode, b, err)
		}
	}
	return resp
}

func TestPageIsServedWithStrictHeaders(t *testing.T) {
	s := newServer(t)
	resp, err := http.Get(s.srv.URL + "/code-view/abcdefghijklmnop")
	must(t, err)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), `<script src="/code-view/-/code-view.js"`) ||
		!strings.Contains(string(body), "Sheng&#39;s Remote Development Desktop") {
		t.Fatalf("page: %d %.200s", resp.StatusCode, body)
	}
	csp := resp.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "script-src 'self'") || strings.Contains(csp, "unsafe") || !strings.Contains(csp, "frame-ancestors 'self'") {
		t.Errorf("CSP = %q", csp)
	}
	for k, want := range map[string]string{"X-Content-Type-Options": "nosniff", "Cache-Control": "no-store", "Referrer-Policy": "no-referrer"} {
		if got := resp.Header.Get(k); got != want {
			t.Errorf("%s = %q", k, got)
		}
	}
	if strings.Contains(string(body), "<script>") || strings.Contains(string(body), " on") && strings.Contains(string(body), "onclick") {
		t.Error("the page has inline script")
	}
	for _, p := range []string{"/code-view/NOT-AN-ID", "/code-view/abcdefghijklmnop/x", "/code-view/-/nope.js"} {
		if r := s.get(t, p, nil); r.StatusCode != 404 {
			t.Errorf("%s = %d", p, r.StatusCode)
		}
	}
	r := s.get(t, "/code-view/-/code-view.js", nil)
	if r.StatusCode != 200 || !strings.HasPrefix(r.Header.Get("Content-Type"), "text/javascript") || r.Header.Get("ETag") == "" {
		t.Fatalf("script: %d %v", r.StatusCode, r.Header)
	}
	req, _ := http.NewRequest("GET", s.srv.URL+"/code-view/-/code-view.css", nil)
	req.Header.Set("If-None-Match", s.m.assets["code-view.css"].etag)
	r2, err := http.DefaultClient.Do(req)
	must(t, err)
	r2.Body.Close()
	if r2.StatusCode != http.StatusNotModified {
		t.Errorf("cached style sheet = %d", r2.StatusCode)
	}
}

func TestAPIServesTreeAndFilesAsData(t *testing.T) {
	s := newServer(t)
	dir := gitRepo(t, filepath.Join(s.base, "repo"), "feat/x")
	write(t, dir, "web/page.html", "<script>alert(1)</script>\n<img src=x onerror=alert(2)>\n")
	write(t, dir, "main.go", "package main\n")
	r := s.register(dir, "")

	var info rootInfo
	s.get(t, "/desk-api/code-view/roots/"+r.ID, &info)
	if info.Name != "repo" || info.Branch != "feat/x" || !info.Git || info.Href != "/code-view/"+r.ID {
		t.Fatalf("info = %+v", info)
	}
	if strings.Contains(mustJSON(t, info), s.base) {
		t.Error("root info shows the local path")
	}
	var tree dirView
	s.get(t, "/desk-api/code-view/roots/"+r.ID+"/tree", &tree)
	if got := strings.Join(names(&tree), " "); got != "web:dir main.go:file" {
		t.Fatalf("tree = %s", got)
	}
	var f fileView
	resp := s.get(t, "/desk-api/code-view/roots/"+r.ID+"/file?path=web/page.html", &f)
	if resp.Header.Get("Content-Type") != "application/json" || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("headers = %v", resp.Header)
	}
	if f.Text != "<script>alert(1)</script>\n<img src=x onerror=alert(2)>\n" || f.Lang != "Markup" || f.Lines != 2 || len(f.Tokens) == 0 {
		t.Fatalf("file = %+v", f)
	}
	var e struct{ Error, State string }
	for path, code := range map[string]int{
		"/desk-api/code-view/roots/" + r.ID + "/file?path=../x":        400,
		"/desk-api/code-view/roots/" + r.ID + "/file?path=/etc/passwd": 400,
		"/desk-api/code-view/roots/" + r.ID + "/file?path=.git/config": 404,
		"/desk-api/code-view/roots/" + r.ID + "/file?path=web":         400,
		"/desk-api/code-view/roots/" + r.ID + "/tree?path=main.go":     400,
		"/desk-api/code-view/roots/abcdefghijklmnop":                   404,
		"/desk-api/code-view/roots/not-an-id/tree":                     404,
	} {
		e = struct{ Error, State string }{}
		if got := s.get(t, path, &e); got.StatusCode != code || e.Error == "" {
			t.Errorf("%s = %d %+v, want %d", path, got.StatusCode, e, code)
		}
	}

	replaceDir(t, dir)
	if resp := s.get(t, "/desk-api/code-view/roots/"+r.ID+"/tree", &e); resp.StatusCode != 410 || e.State != "replaced" {
		t.Errorf("replaced root = %d %+v", resp.StatusCode, e)
	}
	must(t, os.RemoveAll(dir))
	if resp := s.get(t, "/desk-api/code-view/roots/"+r.ID, &e); resp.StatusCode != 410 {
		t.Errorf("removed root = %d %+v", resp.StatusCode, e)
	}
	// Only GET: there is nothing to write through the API.
	for _, p := range []string{"/desk-api/code-view/roots/" + r.ID, "/desk-api/code-view/sessions/x"} {
		resp, err := http.Post(s.srv.URL+p, "application/json", strings.NewReader(`{"path":"/"}`))
		must(t, err)
		resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("POST %s = %d", p, resp.StatusCode)
		}
	}
}

func mustJSON(t *testing.T, v any) string {
	b, err := json.Marshal(v)
	must(t, err)
	return string(b)
}

func TestSessionRootsComeFromAoERecords(t *testing.T) {
	s := newServer(t)
	main := gitRepo(t, filepath.Join(s.home, "work", "app"), "main")
	wt := worktree(t, main, filepath.Join(s.home, "work", "app-two"), "app-two", "two")
	other := filepath.Join(s.base, "plain")
	must(t, os.MkdirAll(other, 0o755))
	s.sessions("main",
		fakeSession{ID: "0123456789abcdef", Title: "App", Path: main},
		fakeSession{ID: "aaaaaaaaaaaaaaaa", Title: "Home", Path: s.home},
		fakeSession{ID: "bbbbbbbbbbbbbbbb", Title: "Old", Path: main, Trashed: true})
	s.sessions("work", fakeSession{ID: "cccccccccccccccc", Title: "Plain", Path: other})

	var v sessionView
	s.get(t, "/desk-api/code-view/sessions/0123456789abcdef", &v)
	if v.Title != "App" || len(v.Roots) != 1 || !v.Roots[0].Primary || v.Roots[0].Name != "app" || v.Roots[0].Branch != "main" {
		t.Fatalf("session = %+v", v)
	}
	primary := v.Roots[0].ID
	// An agent registered a second worktree for the session.
	sec := s.register(wt, "0123456789abcdef")
	s.get(t, "/desk-api/code-view/sessions/0123456789abcdef", &v)
	if len(v.Roots) != 2 || v.Roots[0].ID != primary || v.Roots[1].ID != sec.ID || v.Roots[1].Primary || v.Roots[1].Branch != "two" {
		t.Fatalf("with a secondary worktree = %+v", v)
	}
	// Removed worktrees drop out of the list.
	must(t, os.RemoveAll(wt))
	s.get(t, "/desk-api/code-view/sessions/0123456789abcdef", &v)
	if len(v.Roots) != 1 {
		t.Fatalf("after removing the worktree = %+v", v)
	}

	s.get(t, "/desk-api/code-view/sessions/aaaaaaaaaaaaaaaa", &v)
	if len(v.Roots) != 0 || !strings.Contains(v.Note, "home directory") {
		t.Errorf("home session = %+v", v)
	}
	s.get(t, "/desk-api/code-view/sessions/cccccccccccccccc", &v)
	if len(v.Roots) != 1 || v.Roots[0].Git || v.Roots[0].Branch != "" || v.Roots[0].Detached {
		t.Fatalf("non-Git session in another profile = %+v", v)
	}
	var e struct{ Error string }
	for _, id := range []string{"bbbbbbbbbbbbbbbb", "ffffffffffffffff", "..%2F..", "x%20y"} {
		if r := s.get(t, "/desk-api/code-view/sessions/"+id, &e); r.StatusCode != 404 {
			t.Errorf("session %s = %d", id, r.StatusCode)
		}
	}
	// A session's root list shows each root's directory, for the File Workspaces menu; the
	// root call the code view page makes, and the links, carry the id only.
	if v.Roots[0].Path != other {
		t.Errorf("session root path = %q, want %q", v.Roots[0].Path, other)
	}
	var info map[string]any
	s.get(t, "/desk-api/code-view/roots/"+v.Roots[0].ID, &info)
	if _, ok := info["path"]; ok || strings.Contains(mustJSON(t, info), s.base) || strings.Contains(v.Roots[0].Href, s.base) {
		t.Errorf("root info or link shows the local path: %v, %q", info, v.Roots[0].Href)
	}
}

// Each session root says what it is: a Git working tree on a branch, one with a detached
// HEAD (its branch is then the short commit id), or a plain directory.
func TestSessionRootsTellGitDetachedAndPlainDirectories(t *testing.T) {
	s := newServer(t)
	main := gitRepo(t, filepath.Join(s.home, "work", "svc"), "main")
	det := worktree(t, main, filepath.Join(s.home, "work", "svc-pinned"), "svc-pinned", "x")
	write(t, filepath.Join(main, ".git", "worktrees", "svc-pinned"), "HEAD", strings.Repeat("ab", 20)+"\n")
	plain := filepath.Join(s.base, "notes")
	must(t, os.MkdirAll(plain, 0o755))
	s.sessions("main", fakeSession{ID: "0123456789abcdef", Title: "Svc", Path: main})
	s.register(det, "0123456789abcdef")
	s.register(plain, "0123456789abcdef")

	var v sessionView
	s.get(t, "/desk-api/code-view/sessions/0123456789abcdef", &v)
	type row struct {
		Name, Path, Branch     string
		Git, Detached, Primary bool
	}
	var got []row
	for _, r := range v.Roots {
		got = append(got, row{r.Name, r.Path, r.Branch, r.Git, r.Detached, r.Primary})
	}
	want := []row{
		{"svc", main, "main", true, false, true},
		{"svc-pinned", det, "abababa", true, true, false},
		{"notes", plain, "", false, false, false},
	}
	if len(got) != len(want) {
		t.Fatalf("roots = %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("root %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	var info map[string]any
	s.get(t, "/desk-api/code-view/roots/"+v.Roots[1].ID, &info)
	if info["detached"] != true || info["branch"] != "abababa" || info["path"] != nil {
		t.Errorf("detached root info = %v", info)
	}
}
