package transfers

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/wu-sheng/remote-dev-desktop/internal/codeview"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// call is one request the fake files service received.
type call struct {
	Method, Path, RawPath, Query, Host string
	Header                             http.Header
	Body                               []byte
}

// fakeFiles serves the files service's socket as the contract says: the agent API under
// /control/transfers, scoped by X-File-Session, and, for the proxy, anything under
// /desk-api/transfers, which it records and answers with a fixed transfer.
type fakeFiles struct {
	t    *testing.T
	sock string

	mu        sync.Mutex
	calls     []call
	transfers map[string]*Transfer // by id
	owner     map[string]string    // id: session
	next      int
	// failPut, when set, fails the PUT of that file name with a 400.
	failPut string
	// web, when set, answers a web call instead of the default.
	web func(w http.ResponseWriter, r *http.Request)
	// foreign, when set, makes every answer claim another session.
	foreign bool
}

func socketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "rdd-files-")
	must(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func newFiles(t *testing.T) *fakeFiles {
	t.Helper()
	f := &fakeFiles{t: t, sock: filepath.Join(socketDir(t), "files.sock"), transfers: map[string]*Transfer{}, owner: map[string]string{}}
	l, err := net.Listen("unix", f.sock)
	must(t, err)
	srv := &http.Server{Handler: http.HandlerFunc(f.serve)}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	return f
}

func (f *fakeFiles) seen() []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]call(nil), f.calls...)
}

func (f *fakeFiles) newID() string {
	f.next++
	id := strings.Repeat("0", 32)
	s := []byte(id)
	n := f.next
	for i := 31; n > 0; i-- {
		s[i] = "0123456789abcdef"[n%16]
		n /= 16
	}
	return string(s)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeFiles) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.calls = append(f.calls, call{Method: r.Method, Path: r.URL.Path, RawPath: r.URL.EscapedPath(), Query: r.URL.RawQuery,
		Host: r.Host, Header: r.Header.Clone(), Body: body})
	web := f.web
	f.mu.Unlock()
	if strings.HasPrefix(r.URL.Path, WebPrefix) {
		if web != nil {
			web(w, r)
			return
		}
		writeJSON(w, http.StatusOK, Transfer{ID: strings.Repeat("a", 32), Title: "x", Kind: "upload", Access: "upload", Status: "active", Files: []File{}})
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	sess := r.Header.Get(SessionHeader)
	if sess == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "no session"})
		return
	}
	rest := strings.TrimPrefix(r.URL.EscapedPath(), ControlPrefix)
	segs := strings.Split(strings.TrimPrefix(rest, "/"), "/")
	answer := func(t *Transfer) {
		out := *t
		out.SessionID = f.owner[t.ID]
		if f.foreign {
			out.SessionID = "ffffffffffffffff"
		}
		writeJSON(w, http.StatusOK, out)
	}
	if rest == "" {
		switch r.Method {
		case http.MethodGet:
			list := []Transfer{}
			for id, t := range f.transfers {
				if f.owner[id] == sess {
					list = append(list, *t)
				}
			}
			writeJSON(w, http.StatusOK, map[string]any{"transfers": list})
		case http.MethodPost:
			var raw map[string]any
			if err := json.Unmarshal(body, &raw); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad json"})
				return
			}
			if _, ok := raw["session_id"]; ok {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "session_id is not taken"})
				return
			}
			var cr Create
			_ = json.Unmarshal(body, &cr)
			t := &Transfer{ID: f.newID(), Title: cr.Title, Kind: cr.Kind, Access: cr.Access, Sensitive: cr.Sensitive,
				Status: "active", CreatedAt: 1765596000000, ExpiresAt: 1765596000000 + 3600000, Message: cr.Message,
				MinFiles: cr.MinFiles, MaxFiles: cr.MaxFiles, Extensions: cr.Extensions, Files: []File{}}
			if cr.Kind == "download" {
				t.Status = "staging"
			}
			t.Directory = "/home/u/.local/share/remote-dev-desktop/transfers/sessions/" + sess + "/" + t.ID
			f.transfers[t.ID], f.owner[t.ID] = t, sess
			answer(t)
		}
		return
	}
	t, ok := f.transfers[segs[0]]
	if !ok || f.owner[segs[0]] != sess {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such transfer"})
		return
	}
	switch {
	case len(segs) == 1 && r.Method == http.MethodGet:
		answer(t)
	case len(segs) == 1 && r.Method == http.MethodDelete:
		delete(f.transfers, t.ID)
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	case len(segs) == 2 && r.Method == http.MethodPost:
		switch segs[1] {
		case "complete":
			t.Status = "active"
		case "unmount":
			t.Status = "unmounted"
		case "mount":
			delete(f.transfers, t.ID)
			old := t.ID
			t.ID = f.newID()
			t.Status = "active"
			f.transfers[t.ID], f.owner[t.ID] = t, f.owner[old]
		}
		answer(t)
	case len(segs) == 3 && segs[1] == "files" && r.Method == http.MethodPut:
		name, _ := url.PathUnescape(segs[2])
		if name == f.failPut {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "refused"})
			return
		}
		t.Files = append(t.Files, File{Name: name, Size: int64(len(body))})
		answer(t)
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no route"})
	}
}

// world is a machine with aoe's session records: a repository a session works in, another
// repository, a session launched in the home directory with a project under it, and an
// archived session.
type world struct {
	t                              *testing.T
	base, home, aoe, state         string
	main, other, homeProj, outside string
}

const (
	sessLive     = "0123456789abcdef"
	sessArchived = "aaaaaaaaaaaaaaaa"
	sessOther    = "bbbbbbbbbbbbbbbb"
	sessHome     = "cccccccccccccccc"
	site         = "https://remotedev.ws"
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
	w.other = filepath.Join(base, "src", "other")
	w.homeProj = filepath.Join(w.home, "proj")
	w.outside = filepath.Join(base, "outside")
	for _, r := range []string{w.main, w.other, w.homeProj} {
		w.git("init", "-q", "-b", "main", r)
		writeFile(t, filepath.Join(r, "README.md"), "hello\n")
	}
	writeFile(t, filepath.Join(w.main, "docs", "report.csv"), "a,b\n1,2\n")
	writeFile(t, filepath.Join(w.outside, "secret.txt"), "secret\n")
	writeFile(t, filepath.Join(w.home, ".ssh", "id_ed25519"), "key\n")
	writeFile(t, w.aoe, "")
	w.records([]map[string]any{
		{"id": sessLive, "title": "AI agent monitoring", "project_path": w.main},
		{"id": sessArchived, "title": "Old work", "project_path": w.main, "archived_at": "2026-12-01T00:00:00Z"},
		{"id": sessOther, "title": "Other repo", "project_path": w.other},
		{"id": sessHome, "title": "User Root", "project_path": w.home},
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
	must(w.t, os.WriteFile(p, b, 0o600))
}

func writeFile(t *testing.T, p, body string) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(p), 0o755))
	must(t, os.WriteFile(p, []byte(body), 0o644))
}

// agent runs the file tools as an agent of an AoE session does: through desktop-server's MCP
// server, with the session aoe gave it.
type agent struct {
	t       *testing.T
	w       *world
	session string
	cwd     string
	tools   []codeview.MCPTool
}

func newAgent(t *testing.T, w *world, f *fakeFiles, session string) *agent {
	return &agent{t: t, w: w, session: session, cwd: w.main, tools: Tools(ToolOptions{Client: NewClient(f.sock)})}
}

func (a *agent) rpc(msgs ...map[string]any) []map[string]any {
	a.t.Helper()
	var in bytes.Buffer
	for _, m := range msgs {
		b, _ := json.Marshal(m)
		in.Write(append(b, '\n'))
	}
	var out bytes.Buffer
	must(a.t, codeview.ServeMCP(context.Background(), &in, &out, codeview.MCPOptions{
		Home: a.w.home, AOEConfig: a.w.aoe, StateDir: a.w.state, PublicURL: site, Session: a.session, Cwd: a.cwd,
		Version: "test", Tools: a.tools, Instructions: Instructions}))
	var replies []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var m map[string]any
		must(a.t, json.Unmarshal([]byte(line), &m))
		replies = append(replies, m)
	}
	return replies
}

// call runs one tool and returns its text and whether it is an error.
func (a *agent) call(name string, args any) (string, bool) {
	a.t.Helper()
	r := a.rpc(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
	res, ok := r[0]["result"].(map[string]any)
	if !ok {
		a.t.Fatalf("no result: %v", r[0])
	}
	return res["content"].([]any)[0].(map[string]any)["text"].(string), res["isError"] == true
}
