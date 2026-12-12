package codeview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// sessionWorld is a repository with a linked worktree outside it, an unrelated repository, a
// plain directory and aoe sessions over them, made by git itself.
type sessionWorld struct {
	*env
	main, outside, other, forged, scratch string
}

func newSessionWorld(t *testing.T) *sessionWorld {
	t.Helper()
	w := &sessionWorld{env: newEnv(t)}
	w.main = filepath.Join(w.base, "src", "obs")
	w.outside = filepath.Join(w.base, "elsewhere", "obs-demo")
	w.other = filepath.Join(w.base, "src", "other")
	w.forged = filepath.Join(w.base, "src", "forged")
	w.scratch = filepath.Join(w.base, "scratch")
	for _, r := range []string{w.main, w.other} {
		runGit(t, "init", "-q", "-b", "main", r)
		write(t, r, "web/index.html", "<p>hi</p>\n")
		runGit(t, "-C", r, "add", ".")
		runGit(t, "-C", r, "-c", "user.name=T", "-c", "user.email=t@example.invalid", "commit", "-qm", "base")
	}
	runGit(t, "-C", w.main, "worktree", "add", "-q", "-b", "demo-branch", w.outside)
	b, err := os.ReadFile(filepath.Join(w.outside, ".git"))
	must(t, err)
	write(t, w.forged, "x.go", "package x\n")
	must(t, os.WriteFile(filepath.Join(w.forged, ".git"), b, 0o644)) // claims to be obs-demo
	write(t, w.scratch, "app/index.html", "scratch\n")
	w.sessions("main",
		fakeSession{ID: "0123456789abcdef", Title: "Obs", Path: w.main},
		fakeSession{ID: "aaaaaaaaaaaaaaaa", Title: "Old", Path: w.main, Archived: true},
		fakeSession{ID: "bbbbbbbbbbbbbbbb", Title: "Gone", Path: w.main, Trashed: true},
		fakeSession{ID: "cccccccccccccccc", Title: "Scratch", Path: w.scratch},
		fakeSession{ID: "dddddddddddddddd", Title: "Home", Path: w.home},
	)
	return w
}

func TestSessionsFindAndDescribeCheckouts(t *testing.T) {
	w := newSessionWorld(t)
	ss := NewSessions(w.home, w.aoe, w.state)
	if s, ok := ss.Find("0123456789abcdef"); !ok || s.Title != "Obs" || s.Group != "Work" || s.Archived {
		t.Errorf("live session = %+v %v", s, ok)
	}
	if s, ok := ss.Find("aaaaaaaaaaaaaaaa"); !ok || !s.Archived {
		t.Errorf("archived session = %+v %v", s, ok)
	}
	for _, id := range []string{"bbbbbbbbbbbbbbbb", "ffffffffffffffff", "../x", ""} {
		if s, ok := ss.Find(id); ok {
			t.Errorf("Find(%q) = %+v", id, s)
		}
	}
	// Both worktrees of obs share its common Git directory; the forged .git names none.
	common := filepath.Join(w.main, ".git")
	for dir, want := range map[string]Checkout{
		w.main:    {Path: w.main, Name: "obs", Project: "obs", Branch: "main", Git: true, CommonDir: common},
		w.outside: {Path: w.outside, Name: "obs-demo", Project: "obs", Branch: "demo-branch", Git: true, CommonDir: common},
		filepath.Join(w.outside, "web"): {Path: filepath.Join(w.outside, "web"), Name: "web", Project: "obs", Branch: "demo-branch",
			Git: true, CommonDir: common},
		w.scratch: {Path: w.scratch, Name: "scratch", Project: "scratch"},
		w.forged:  {Path: w.forged, Name: "forged", Project: "forged"},
	} {
		if got, ok := w.svc.describe(dir); !ok || got != want {
			t.Errorf("describe(%s) = %+v %v, want %+v", dir, got, ok, want)
		}
	}
	if _, ok := w.svc.describe(filepath.Join(w.base, "missing")); ok {
		t.Error("a missing directory was described")
	}
	if _, ok := w.svc.describe(filepath.Join(w.main, "web", "index.html")); ok {
		t.Error("a file was described as a directory")
	}
}

func TestSessionCheckout(t *testing.T) {
	w := newSessionWorld(t)
	sess, _ := w.svc.aoe.find("0123456789abcdef")
	for _, c := range []struct{ root, cwd, top string }{
		{w.main, "", w.main},
		{filepath.Join(w.main, "web"), "", w.main},      // inside the main worktree: the worktree
		{w.outside, "", w.outside},                      // another worktree of the session's repository
		{"web", w.outside, w.outside},                   // relative to the agent's directory
		{"../../elsewhere/obs-demo", w.main, w.outside}, // likewise
	} {
		got, err := w.svc.sessionCheckout(sess, c.root, c.cwd)
		if err != nil || got.Path != c.top {
			t.Errorf("checkout(%s) = %+v, %v; want %s", c.root, got, err, c.top)
		}
	}
	if got, _ := w.svc.sessionCheckout(sess, w.outside, ""); got.Branch != "demo-branch" || got.Project != "obs" || got.Name != "obs-demo" {
		t.Errorf("worktree described as %+v", got)
	}
	for _, root := range []string{"", w.other, w.forged, w.scratch, w.home, "/", filepath.Join(w.base, "missing"),
		filepath.Join(w.main, "web", "index.html"), filepath.Join(w.main, ".git")} {
		if got, err := w.svc.sessionCheckout(sess, root, ""); err == nil {
			t.Errorf("checkout(%q) = %+v, want an error", root, got)
		}
	}
	// A session in a plain directory: directories inside it, even a clone, are its own.
	scratch, _ := w.svc.aoe.find("cccccccccccccccc")
	clone := filepath.Join(w.scratch, "clone")
	runGit(t, "init", "-q", "-b", "trunk", clone)
	for root, top := range map[string]string{filepath.Join(w.scratch, "app"): filepath.Join(w.scratch, "app"), clone: clone} {
		if got, err := w.svc.sessionCheckout(scratch, root, ""); err != nil || got.Path != top {
			t.Errorf("scratch checkout(%s) = %+v, %v", root, got, err)
		}
	}
	if _, err := w.svc.sessionCheckout(scratch, w.main, ""); err == nil {
		t.Error("another session's repository counted for the scratch session")
	}
	// A session launched in the home directory owns nothing there until it links a checkout.
	home, _ := w.svc.aoe.find("dddddddddddddddd")
	if _, err := w.svc.sessionCheckout(home, w.other, ""); err == nil || !strings.Contains(err.Error(), "code_view_link") {
		t.Errorf("unlinked checkout of a home session: %v", err)
	}
	if _, isErr := link(t, w.env, "dddddddddddddddd", w.base, map[string]any{"root": w.other}); isErr {
		t.Fatal("linking failed")
	}
	if got, err := w.svc.sessionCheckout(home, filepath.Join(w.other, "web"), ""); err != nil || got.Path != w.other {
		t.Errorf("linked checkout = %+v, %v", got, err)
	}
}

// Extra tools are listed and called beside code_view_link, with the caller's session checked on
// every call and never taken from the arguments.
func TestMCPExtraTools(t *testing.T) {
	w := newSessionWorld(t)
	var seen []string
	tool := MCPTool{
		Name: "probe", Title: "Probe", Description: "test", InputSchema: map[string]any{"type": "object"},
		Annotations: map[string]any{"readOnlyHint": true},
		Call: func(ctx context.Context, c *MCPCaller, args json.RawMessage) (string, error) {
			if _, ok := ctx.Deadline(); !ok {
				return "", errors.New("no deadline")
			}
			sess, err := c.Session()
			if err != nil {
				return "", err
			}
			co, err := c.Checkout(sess, string(args[1:len(args)-1]))
			if err != nil {
				return "", err
			}
			seen = append(seen, sess.ID)
			return sess.Title + " " + co.Name + " " + c.PublicURL(), nil
		},
	}
	run := func(session, root string) (string, bool) {
		var out bytes.Buffer
		msg, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": "probe", "arguments": root}})
		must(t, ServeMCP(context.Background(), bytes.NewReader(append(msg, '\n')), &out, MCPOptions{
			Home: w.home, AOEConfig: w.aoe, StateDir: w.state, PublicURL: site, Session: session, Cwd: w.main,
			Tools: []MCPTool{tool}, Instructions: "Extra words."}))
		var reply struct {
			Result struct {
				Content []struct{ Text string }
				IsError bool
			}
		}
		must(t, json.Unmarshal(out.Bytes(), &reply))
		return reply.Result.Content[0].Text, reply.Result.IsError
	}
	if got, isErr := run("0123456789abcdef", "web"); isErr || got != "Obs obs "+site {
		t.Errorf("live session: %q %v", got, isErr)
	}
	for session, want := range map[string]string{
		"aaaaaaaaaaaaaaaa": `probe: AoE session "Old" is archived`,
		"bbbbbbbbbbbbbbbb": "probe: AoE session bbbbbbbbbbbbbbbb is not in aoe's records",
		"ffffffffffffffff": "probe: AoE session ffffffffffffffff is not in aoe's records",
	} {
		if got, isErr := run(session, "web"); !isErr || !strings.HasPrefix(got, want) {
			t.Errorf("session %q: %q %v", session, got, isErr)
		}
	}
	// No session at all (ServeMCP would look in this test's own environment for one).
	if _, err := (&MCPCaller{s: &mcpServer{svc: w.svc}}).Session(); err == nil ||
		!strings.HasPrefix(err.Error(), "this agent is not running in an AoE session") {
		t.Errorf("no session: %v", err)
	}
	if got, isErr := run("0123456789abcdef", w.other); !isErr || !strings.Contains(got, "not a checkout of this AoE session") {
		t.Errorf("another repository: %q %v", got, isErr)
	}
	if len(seen) != 1 {
		t.Errorf("calls that got through: %v", seen)
	}

	r := mcpRunWith(t, w.env, MCPOptions{Tools: []MCPTool{tool}, Instructions: "Extra words."},
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if !strings.HasSuffix(r[0]["result"].(map[string]any)["instructions"].(string), " Extra words.") {
		t.Errorf("instructions = %v", r[0])
	}
	tools := r[1]["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 2 || tools[0].(map[string]any)["name"] != "code_view_link" || tools[1].(map[string]any)["name"] != "probe" ||
		tools[1].(map[string]any)["annotations"].(map[string]any)["readOnlyHint"] != true {
		t.Errorf("tools = %v", tools)
	}
	for _, bad := range [][]MCPTool{{tool, tool}, {{Name: "code_view_link", Call: tool.Call}}, {{Name: "x"}}, {{Call: tool.Call}}} {
		if err := ServeMCP(context.Background(), strings.NewReader(""), &bytes.Buffer{},
			MCPOptions{PublicURL: site, Tools: bad}); err == nil {
			t.Errorf("tools %v were accepted", bad)
		}
	}
}

// mcpRunWith is mcpRun with more options.
func mcpRunWith(t *testing.T, e *env, opt MCPOptions, msgs ...string) []map[string]any {
	t.Helper()
	var out bytes.Buffer
	opt.Home, opt.AOEConfig, opt.StateDir, opt.PublicURL, opt.Cwd = e.home, e.aoe, e.state, site, e.base
	must(t, ServeMCP(context.Background(), strings.NewReader(strings.Join(msgs, "\n")+"\n"), &out, opt))
	var replies []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var m map[string]any
		must(t, json.Unmarshal([]byte(line), &m))
		replies = append(replies, m)
	}
	return replies
}
