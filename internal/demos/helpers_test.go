package demos

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// gwCall is one request the fake gateway received.
type gwCall struct {
	Method, Path, Session string
	Header                http.Header
	Body                  PublishRequest
	Raw                   string // a POST's body as sent
}

// fakeGateway serves the gateway's control API on a Unix socket in a private directory, as
// the real one does: GET /demos, POST /demos and DELETE /demos/{id}, which with X-Demo-Session
// removes only that session's demos. Publishing is idempotent as the gateway's is: the same
// name, session, root and port answer 200 with the demo already there; the same name, session
// and root on another port, or a port already published, are a 409. A static environment is
// reserved for the project that published it first; another project gets a 409, as does the
// project while a demo of the environment is published.
type fakeGateway struct {
	t    *testing.T
	sock string
	site string

	mu       sync.Mutex
	demos    []Demo
	calls    []gwCall
	nextID   int
	reserved map[string]string // environment: project
	// fail, when set, answers every call with this status and body.
	failStatus int
	failBody   string
	// listener, when set, stands for the gateway's check of the port's listener: an error
	// it returns is a 400 with its text.
	listener func(port int) error
	// publish, when set, changes the demo a POST answers with, new or already there.
	publish func(PublishRequest, Demo) Demo
}

// socketDir is a short private directory: Unix socket paths are limited to about 100 bytes.
func socketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "rdd-demo-")
	must(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func newGateway(t *testing.T) *fakeGateway {
	t.Helper()
	g := &fakeGateway{t: t, sock: filepath.Join(socketDir(t), "demo.sock"), site: "https://remotedev.ws", reserved: map[string]string{}}
	l, err := net.Listen("unix", g.sock)
	must(t, err)
	srv := &http.Server{Handler: http.HandlerFunc(g.serve)}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	return g
}

func (g *fakeGateway) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	c := gwCall{Method: r.Method, Path: r.URL.Path, Session: r.Header.Get(SessionHeader), Header: r.Header.Clone()}
	if r.Method == http.MethodPost {
		b, _ := io.ReadAll(r.Body)
		c.Raw = string(b)
		_ = json.Unmarshal(b, &c.Body)
	}
	g.calls = append(g.calls, c)
	if g.failStatus != 0 {
		w.WriteHeader(g.failStatus)
		io.WriteString(w, g.failBody)
		return
	}
	reply := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(v)
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/demos":
		reply(200, map[string]any{"demos": g.demos})
	case r.Method == http.MethodPost && r.URL.Path == "/demos":
		p := c.Body
		answer := func(code int, d Demo) {
			if g.publish != nil {
				d = g.publish(p, d)
			}
			reply(code, d)
		}
		if g.listener != nil {
			if err := g.listener(p.Port); err != nil {
				reply(400, map[string]string{"error": err.Error()})
				return
			}
		}
		if p.Environment != "" {
			if proj, ok := g.reserved[p.Environment]; ok && proj != p.Project {
				reply(409, map[string]string{"error": "environment " + p.Environment + " is reserved for another project on this machine"})
				return
			}
		}
		for _, d := range g.demos {
			identical := d.Name == p.Name && d.Session == p.Session && d.Root == p.Root
			same := d.Environment == p.Environment && (p.Environment != "" || identical)
			switch {
			case same && identical && d.Port == p.Port:
				answer(200, d)
				return
			case same && p.Environment != "":
				reply(409, map[string]string{"error": "environment " + p.Environment + " is served by demo " + d.ID})
				return
			case same:
				reply(409, map[string]string{"error": "demo " + d.ID + " already publishes " + d.Name + " for this session and worktree"})
				return
			case d.Port == p.Port:
				reply(409, map[string]string{"error": "port is already published as demo " + d.ID})
				return
			}
		}
		if p.Environment != "" {
			g.reserved[p.Environment] = p.Project
		}
		g.nextID++
		id := "d" + strings.Repeat("0", 14) + string(rune('a'+g.nextID))
		d := Demo{ID: id, Name: p.Name, Port: p.Port, Session: p.Session, SessionName: p.SessionName, Root: p.Root,
			Branch: p.Branch, URL: g.site + "/demo/" + p.Name + "/" + id, Status: "running", Environment: p.Environment}
		g.demos = append(g.demos, d)
		answer(201, d)
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/demos/"):
		id := strings.TrimPrefix(r.URL.Path, "/demos/")
		for i, d := range g.demos {
			if d.ID != id {
				continue
			}
			if c.Session != "" && c.Session != d.Session {
				reply(403, map[string]string{"error": "another session's demo"})
				return
			}
			g.demos = append(g.demos[:i], g.demos[i+1:]...)
			w.WriteHeader(204)
			return
		}
		reply(404, map[string]string{"error": "no such demo"})
	default:
		reply(405, map[string]string{"error": "method not allowed"})
	}
}

func (g *fakeGateway) add(ds ...Demo) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.demos = append(g.demos, ds...)
}

func (g *fakeGateway) fail(status int, body string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.failStatus, g.failBody = status, body
}

func (g *fakeGateway) set(fn func(g *fakeGateway)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	fn(g)
}

func (g *fakeGateway) seen() []gwCall {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]gwCall(nil), g.calls...)
}

func (g *fakeGateway) published() []Demo {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]Demo(nil), g.demos...)
}

// world is a machine with aoe's session records and Git checkouts made by git: a repository
// with a second worktree, an unrelated repository and a plain directory.
type world struct {
	t                         *testing.T
	base, home, aoe, state    string
	main, second, other, note string
}

const (
	sessLive     = "0123456789abcdef"
	sessArchived = "aaaaaaaaaaaaaaaa"
	sessOther    = "bbbbbbbbbbbbbbbb"
)

func newWorld(t *testing.T) *world {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	w := &world{t: t, base: base, home: filepath.Join(base, "home")}
	w.aoe = filepath.Join(w.home, ".config", "agent-of-empires", "config.toml")
	w.state = filepath.Join(w.home, ".local", "state", "desktop-server")
	w.main = filepath.Join(base, "src", "monitor")
	w.second = filepath.Join(base, "wt", "monitor-install")
	w.other = filepath.Join(base, "src", "other")
	w.note = filepath.Join(base, "scratch")
	for _, r := range []string{w.main, w.other} {
		w.git("init", "-q", "-b", "main", r)
		writeFile(t, filepath.Join(r, "index.html"), "<p>hi</p>\n")
		w.git("-C", r, "add", ".")
		w.git("-C", r, "-c", "user.name=T", "-c", "user.email=t@example.invalid", "commit", "-qm", "base")
	}
	w.git("-C", w.main, "worktree", "add", "-q", "-b", "installation", w.second)
	writeFile(t, filepath.Join(w.note, "a.txt"), "a\n")
	w.records([]map[string]any{
		{"id": sessLive, "title": "AI agent monitoring", "group_path": "tetrate/ai", "project_path": w.main},
		{"id": sessArchived, "title": "Old work", "group_path": "tetrate", "project_path": w.main, "archived_at": "2026-12-01T00:00:00Z"},
		{"id": sessOther, "title": "Other repo", "project_path": w.other},
		{"id": "cccccccccccccccc", "title": "Trashed", "project_path": w.main, "trashed_at": "2026-12-01T00:00:00Z"},
	})
	return w
}

func (w *world) git(args ...string) {
	w.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	if out, err := cmd.CombinedOutput(); err != nil {
		w.t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

func (w *world) records(recs []map[string]any) {
	w.t.Helper()
	b, _ := json.Marshal(recs)
	p := filepath.Join(filepath.Dir(w.aoe), "profiles", "main", "sessions.json")
	must(w.t, os.MkdirAll(filepath.Dir(p), 0o700))
	must(w.t, os.WriteFile(p+".tmp", b, 0o600))
	must(w.t, os.Rename(p+".tmp", p))
}

func writeFile(t *testing.T, p, body string) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(p), 0o755))
	must(t, os.WriteFile(p, []byte(body), 0o644))
}
