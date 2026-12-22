package demos

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/wu-sheng/remote-dev-desktop/internal/codeview"
)

const site = "https://remotedev.ws"

// agent runs the demo tools as an agent of an AoE session does: through desktop-server's MCP
// server, beside code_view_link, with the session aoe gave it.
type agent struct {
	t       *testing.T
	w       *world
	g       *fakeGateway
	session string
	cwd     string
	tools   []codeview.MCPTool
}

func newAgent(t *testing.T, w *world, g *fakeGateway, session string) *agent {
	return &agent{t: t, w: w, g: g, session: session, cwd: w.main,
		tools: Tools(ToolOptions{Client: NewClient(g.sock), Reserved: PlatformPorts("127.0.0.1:8090")})}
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

// app is a port an app listens on. The tools must never connect to it: it counts every
// connection made.
type appPort struct {
	port int
	mu   sync.Mutex
	hits int
}

func app(t *testing.T) *appPort {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	a := &appPort{port: l.Addr().(*net.TCPAddr).Port}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			a.mu.Lock()
			a.hits++
			a.mu.Unlock()
			c.Close()
		}
	}()
	t.Cleanup(func() { l.Close() })
	return a
}

func (a *appPort) connections() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.hits
}

func (g *fakeGateway) posts() []gwCall {
	var out []gwCall
	for _, c := range g.seen() {
		if c.Method == "POST" {
			out = append(out, c)
		}
	}
	return out
}

func (g *fakeGateway) deletes() []gwCall {
	var out []gwCall
	for _, c := range g.seen() {
		if c.Method == "DELETE" {
			out = append(out, c)
		}
	}
	return out
}

func TestToolsAreListed(t *testing.T) {
	w := newWorld(t)
	a := newAgent(t, w, newGateway(t), sessLive)
	r := a.rpc(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}},
		map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
	if !strings.Contains(r[0]["result"].(map[string]any)["instructions"].(string), "keeps its own login") {
		t.Errorf("instructions = %v", r[0])
	}
	tools := r[1]["result"].(map[string]any)["tools"].([]any)
	names := map[string]map[string]any{}
	for _, x := range tools {
		names[x.(map[string]any)["name"].(string)] = x.(map[string]any)
	}
	for _, n := range []string{"code_view_link", "demo_publish", "demo_list", "demo_unpublish"} {
		if names[n] == nil {
			t.Errorf("%s is not listed", n)
		}
	}
	pub := names["demo_publish"]
	schema := pub["inputSchema"].(map[string]any)
	props := schema["properties"].(map[string]any)
	if strings.Join(toStrings(schema["required"]), ",") != "name,port,root" || props["session"] != nil || schema["additionalProperties"] != false {
		t.Errorf("demo_publish schema = %v", schema)
	}
	if desc := pub["description"].(string); !strings.Contains(desc, "own login") || !strings.Contains(desc, "127.0.0.1:<port>") ||
		!strings.Contains(desc, "Sites stay listed until explicitly unpublished") || !strings.Contains(desc, "in the same session to reconnect its link") {
		t.Errorf("demo_publish description = %s", desc)
	}
	if desc := names["demo_unpublish"]["description"].(string); !strings.Contains(desc, "The app is not stopped") {
		t.Errorf("demo_unpublish description = %s", desc)
	}
}

func toStrings(v any) []string {
	var out []string
	for _, x := range v.([]any) {
		out = append(out, x.(string))
	}
	return out
}

func TestPublishGivesAWorkingLink(t *testing.T) {
	w, g := newWorld(t), newGateway(t)
	a := newAgent(t, w, g, sessLive)
	srv := app(t)
	port := srv.port
	text, isErr := a.call("demo_publish", map[string]any{"name": "ai-agent-monitoring", "port": port, "root": "."})
	if isErr {
		t.Fatal(text)
	}
	ds := g.published()
	if len(ds) != 1 {
		t.Fatalf("published = %v", ds)
	}
	d := ds[0]
	// The link posted is the demo's own origin; the gateway's /demo/ link stays its signed-in entry.
	wantURL := "https://" + d.ID + ".demo.remotedev.ws/"
	if d.URL != site+"/demo/ai-agent-monitoring/"+d.ID || strings.Contains(text, "/demo/") {
		t.Errorf("gateway link %q, text = %s", d.URL, text)
	}
	if !strings.HasPrefix(text, "Published ai-agent-monitoring: "+wantURL+"\n") || !strings.Contains(text, "id "+d.ID) ||
		!strings.Contains(text, "desktop sign-in first") || !strings.Contains(text, "its own login") ||
		!strings.Contains(text, "branch main") {
		t.Errorf("text = %s", text)
	}
	p := g.posts()[0].Body
	if p.Name != "ai-agent-monitoring" || p.Port != port || p.Session != sessLive || p.SessionName != "AI agent monitoring" ||
		p.Root != w.main || p.Branch != "main" {
		t.Errorf("gateway got %+v", p)
	}
	// The same publication again is the same demo, said so; nothing is taken down.
	text, isErr = a.call("demo_publish", map[string]any{"name": "ai-agent-monitoring", "port": port, "root": w.main})
	if isErr || !strings.HasPrefix(text, "Already published ai-agent-monitoring: "+wantURL+"\n") {
		t.Errorf("again = %q", text)
	}
	if len(g.published()) != 1 || len(g.deletes()) != 0 {
		t.Errorf("publishing again changed the demos: %+v, deletes %+v", g.published(), g.deletes())
	}
	// Another worktree of the session's repository, named from a directory inside it, with the
	// port as a string: its own root and branch.
	other := app(t)
	text, isErr = a.call("demo_publish", map[string]any{"name": "install-demo", "port": strconv.Itoa(other.port),
		"root": filepath.Join(w.second, ".")})
	if isErr {
		t.Fatal(text)
	}
	if p := g.posts()[2].Body; p.Root != w.second || p.Branch != "installation" || p.Session != sessLive {
		t.Errorf("second worktree = %+v", p)
	}
	writeFile(t, filepath.Join(w.second, "web", "x.html"), "x")
	a.cwd = filepath.Join(w.second, "web")
	third := app(t)
	if text, isErr = a.call("demo_publish", map[string]any{"name": "from-inside", "port": third.port, "root": "."}); isErr {
		t.Fatal(text)
	}
	if p := g.posts()[3].Body; p.Root != w.second {
		t.Errorf("a directory inside the worktree: %+v", p)
	}
	// The tools never connect to the app: the gateway checks its listener.
	for _, s := range []*appPort{srv, other, third} {
		if n := s.connections(); n != 0 {
			t.Errorf("the app on port %d got %d connections from the tools", s.port, n)
		}
	}
}

func TestPublishRefusesBadRequests(t *testing.T) {
	w, g := newWorld(t), newGateway(t)
	srv := app(t)
	a := newAgent(t, w, g, sessLive)
	ok := func(o map[string]any) map[string]any {
		args := map[string]any{"name": "demo", "port": srv.port, "root": w.main}
		for k, v := range o {
			if v == nil {
				delete(args, k)
			} else {
				args[k] = v
			}
		}
		return args
	}
	for _, c := range []struct {
		args any
		want string
	}{
		{ok(map[string]any{"session": sessOther}), "the AoE session is always this agent's own"},
		{ok(map[string]any{"session_name": "x"}), "unknown field"},
		{"not an object", "arguments must be {name, port, root[, environment]}"},
		{ok(map[string]any{"name": "Bad_Name"}), "not a slug"},
		{ok(map[string]any{"name": "-demo"}), "not a slug"},
		{ok(map[string]any{"name": "demo-"}), "not a slug"},
		{ok(map[string]any{"name": "dé"}), "not a slug"},
		{ok(map[string]any{"name": strings.Repeat("a", 64)}), "not a slug"},
		{ok(map[string]any{"name": nil}), "not a slug"},
		{ok(map[string]any{"port": nil}), "port is required"},
		{ok(map[string]any{"port": 80}), "1024 to 65535"},
		{ok(map[string]any{"port": 0}), "1024 to 65535"},
		{ok(map[string]any{"port": 70000}), "1024 to 65535"},
		{ok(map[string]any{"port": 1.5}), "not a port number"},
		{ok(map[string]any{"port": "abc"}), "not a port number"},
		{ok(map[string]any{"port": 8080}), "the AoE dashboard, part of the desktop itself"},
		{ok(map[string]any{"port": 8090}), "desktop-server"},
		{ok(map[string]any{"port": 8091}), "the demo gateway"},
		{ok(map[string]any{"port": 18443}), "HAProxy test instance"},
		{ok(map[string]any{"root": nil}), "root is required"},
		{ok(map[string]any{"root": w.other}), "not a checkout of this AoE session"},
		{ok(map[string]any{"root": w.note}), "not a checkout of this AoE session"},
		{ok(map[string]any{"root": w.home}), "home directory"},
		{ok(map[string]any{"root": "/"}), "file system root"},
		{ok(map[string]any{"root": filepath.Join(w.main, ".git")}), "Git's own data"},
		{ok(map[string]any{"root": filepath.Join(w.main, "index.html")}), "not a directory"},
		{ok(map[string]any{"root": filepath.Join(w.base, "missing")}), "no such directory"},
	} {
		text, isErr := a.call("demo_publish", c.args)
		if !isErr || !strings.HasPrefix(text, "demo_publish: ") || !strings.Contains(text, c.want) {
			t.Errorf("%v = %q (error %v), want %q", c.args, text, isErr, c.want)
		}
	}
	// Sessions that may not publish: archived, trashed, unknown.
	for _, s := range []string{sessArchived, "cccccccccccccccc", "ffffffffffffffff"} {
		if text, isErr := newAgent(t, w, g, s).call("demo_publish", ok(nil)); !isErr || !strings.Contains(text, "AoE session") {
			t.Errorf("session %s = %q", s, text)
		}
	}
	if n := len(g.seen()); n != 0 {
		t.Errorf("refused publications reached the gateway: %d calls", n)
	}
	// The port's listener is the gateway's to check; its refusal comes back as it said it.
	g.set(func(g *fakeGateway) {
		g.listener = func(port int) error { return fmt.Errorf("nothing listens on 127.0.0.1:%d: start the app first", port) }
	})
	text, isErr := a.call("demo_publish", ok(nil))
	if !isErr || !strings.Contains(text, fmt.Sprintf("HTTP 400: nothing listens on 127.0.0.1:%d: start the app first; nothing was published", srv.port)) {
		t.Errorf("no listener = %q", text)
	}
	if len(g.published()) != 0 || srv.connections() != 0 {
		t.Errorf("published %v; app connections %d", g.published(), srv.connections())
	}
}

func TestPublishReportsGatewayFailures(t *testing.T) {
	w, g := newWorld(t), newGateway(t)
	port := app(t).port
	a := newAgent(t, w, g, sessLive)
	args := func(name string, port int) map[string]any {
		return map[string]any{"name": name, "port": port, "root": w.main}
	}

	// The same name for this session and worktree on another port, or a port already published.
	g.add(Demo{ID: "taken1", Name: "demo", Port: port + 1, Session: sessLive, Root: w.main, URL: site + "/demo/demo/taken1", Status: "running"})
	if text, isErr := a.call("demo_publish", args("demo", port)); !isErr ||
		!strings.Contains(text, "HTTP 409: demo taken1 already publishes demo for this session and worktree; nothing was published") {
		t.Errorf("conflict = %q", text)
	}
	if text, isErr := a.call("demo_publish", args("other-name", port+1)); !isErr || !strings.Contains(text, "port is already published as demo taken1") {
		t.Errorf("port conflict = %q", text)
	}

	// A new demo whose link is not the site's https demo link: unpublished again.
	for i, bad := range []string{"http://remotedev.ws/demo/NAME/ID", "https://evil.example/demo/NAME/ID", "https://remotedev.ws/elsewhere",
		"https://remotedev.ws:8443/demo/NAME/ID", "https://127.0.0.1/demo/NAME/ID", "https://remotedev.ws/demo/other/ID",
		"https://ID.demo.remotedev.ws/", "https://remotedev.ws/demo/NAME/ID?next=/x"} {
		name := fmt.Sprintf("bad-link-%d", i)
		g.set(func(g *fakeGateway) {
			g.publish = func(_ PublishRequest, d Demo) Demo {
				d.URL = strings.NewReplacer("NAME", d.Name, "ID", d.ID).Replace(bad)
				return d
			}
		})
		text, isErr := a.call("demo_publish", args(name, port))
		if !isErr || !strings.Contains(text, "unpublished again and nothing stays published") {
			t.Errorf("link %s = %q", bad, text)
		}
		dels := g.deletes()
		if len(dels) != i+1 || dels[i].Session != sessLive {
			t.Errorf("the rollback did not name the session: %+v", dels)
		}
		for _, d := range g.published() {
			if d.Name == name {
				t.Errorf("a demo with a bad link stayed published: %+v", d)
			}
		}
	}

	// A demo published before, answered again with a bad link: it stays as it was.
	g.set(func(g *fakeGateway) { g.publish = nil })
	text, isErr := a.call("demo_publish", args("kept", port))
	if isErr {
		t.Fatal(text)
	}
	kept := g.published()[1]
	deletes := len(g.deletes())
	g.set(func(g *fakeGateway) {
		g.publish = func(_ PublishRequest, d Demo) Demo { d.URL = "http://localhost:8091/demo/kept/" + d.ID; return d }
	})
	text, isErr = a.call("demo_publish", args("kept", port))
	if !isErr || !strings.Contains(text, "demo "+kept.ID+", which was published before") || !strings.Contains(text, "left as it was") {
		t.Errorf("an earlier publication answered with a bad link = %q", text)
	}
	if len(g.deletes()) != deletes {
		t.Errorf("an earlier publication was deleted: %+v", g.deletes()[deletes:])
	}
	if ds := g.published(); len(ds) != 2 || ds[1].ID != kept.ID {
		t.Errorf("published = %+v", ds)
	}

	// The gateway reports the app offline: the link and the id, and the way to end it.
	g.set(func(g *fakeGateway) {
		g.publish = func(_ PublishRequest, d Demo) Demo { d.Status = "offline"; return d }
	})
	text, isErr = a.call("demo_publish", args("sleepy", port+2))
	sleepy := g.published()[len(g.published())-1]
	if !isErr || !strings.Contains(text, "Published sleepy: https://"+sleepy.ID+".demo.remotedev.ws/\n") || !strings.Contains(text, "reports the app offline") ||
		!strings.Contains(text, "demo_unpublish(id") {
		t.Errorf("offline app = %q", text)
	}
	g.set(func(g *fakeGateway) { g.publish = nil })

	// The gateway is down.
	os.Remove(g.sock)
	if text, isErr := a.call("demo_publish", args("down", port+3)); !isErr || !strings.Contains(text, "the demo gateway is not running (no answer on "+g.sock+")") ||
		!strings.Contains(text, "nothing was published") {
		t.Errorf("gateway down = %q", text)
	}
	if text, isErr := a.call("demo_list", nil); !isErr || !strings.Contains(text, "not running") {
		t.Errorf("list, gateway down = %q", text)
	}
}

func TestListAndUnpublishOwnDemos(t *testing.T) {
	w, g := newWorld(t), newGateway(t)
	a := newAgent(t, w, g, sessLive)
	g.add(
		Demo{ID: "mine2", Name: "zeta", Port: 3002, Session: sessLive, Root: w.second, Branch: "installation", URL: site + "/demo/zeta/mine2", Status: "running"},
		Demo{ID: "mine1", Name: "alpha", Port: 3001, Session: sessLive, Root: w.main, Branch: "main", URL: site + "/demo/alpha/mine1", Status: "offline"},
		Demo{ID: "theirs", Name: "other", Port: 4000, Session: sessOther, SessionName: "Other repo", Root: w.other, URL: site + "/demo/other/theirs"},
	)
	text, isErr := a.call("demo_list", map[string]any{})
	if isErr {
		t.Fatal(text)
	}
	var v struct {
		Session string   `json:"session"`
		Demos   []listed `json:"demos"`
		Others  int      `json:"other_sessions_demos"`
	}
	must(t, json.Unmarshal([]byte(text), &v))
	if v.Session != "AI agent monitoring" || v.Others != 1 || len(v.Demos) != 2 || v.Demos[0].ID != "mine1" || v.Demos[1].ID != "mine2" ||
		v.Demos[0].Status != "offline" || v.Demos[1].Branch != "installation" || v.Demos[1].Port != 3002 {
		t.Errorf("list = %s", text)
	}
	if strings.Contains(text, "theirs") || strings.Contains(text, w.other) {
		t.Errorf("another session's demo is shown: %s", text)
	}
	// Each link is the demo's own origin; one the gateway gave for another site is none.
	if v.Demos[0].URL != "https://mine1.demo.remotedev.ws/" || v.Demos[1].URL != "https://mine2.demo.remotedev.ws/" || strings.Contains(text, "/demo/") {
		t.Errorf("links = %s", text)
	}
	g.set(func(g *fakeGateway) { g.demos[1].URL = "https://evil.example/demo/alpha/mine1" })
	text, _ = a.call("demo_list", map[string]any{})
	must(t, json.Unmarshal([]byte(text), &v))
	if v.Demos[0].ID != "mine1" || v.Demos[0].URL != "" || v.Demos[1].URL != "https://mine2.demo.remotedev.ws/" || strings.Contains(text, "evil") {
		t.Errorf("a bad link listed = %s", text)
	}
	if text, isErr := a.call("demo_list", map[string]any{"session": sessOther}); !isErr || !strings.Contains(text, "always this agent's own") {
		t.Errorf("list for another session = %q", text)
	}

	// Another session's demo is refused before the gateway is asked to delete anything.
	text, isErr = a.call("demo_unpublish", map[string]any{"id": "theirs"})
	if !isErr || !strings.Contains(text, "published by another AoE session (Other repo)") || !strings.Contains(text, "Published Sites menu") {
		t.Errorf("theirs = %q", text)
	}
	for _, c := range []struct{ args any }{{map[string]any{"id": "nope"}}, {map[string]any{"id": "../mine1"}}, {map[string]any{}},
		{map[string]any{"id": "mine1", "session": sessOther}}} {
		if text, isErr := a.call("demo_unpublish", c.args); !isErr {
			t.Errorf("%v = %q", c.args, text)
		}
	}
	if len(g.deletes()) != 0 {
		t.Fatalf("refused unpublishing reached the gateway: %+v", g.deletes())
	}
	text, isErr = a.call("demo_unpublish", map[string]any{"id": "mine1"})
	if isErr || !strings.Contains(text, "Unpublished alpha (id mine1)") || !strings.Contains(text, "keeps running on 127.0.0.1:3001") {
		t.Errorf("unpublish = %q", text)
	}
	if dels := g.deletes(); len(dels) != 1 || dels[0].Path != "/demos/mine1" || dels[0].Session != sessLive {
		t.Errorf("gateway DELETE = %+v", dels)
	}
	if len(g.published()) != 2 {
		t.Errorf("left = %+v", g.published())
	}
	// An archived session cannot act any more; its demos are unpublished from the desktop.
	if text, isErr := newAgent(t, w, g, sessArchived).call("demo_unpublish", map[string]any{"id": "mine2"}); !isErr || !strings.Contains(text, "archived") {
		t.Errorf("archived = %q", text)
	}
}

func TestPlatformPorts(t *testing.T) {
	p := PlatformPorts("127.0.0.1:18090")
	for _, n := range []int{8080, 8091, 18443, 18090} {
		if p[n] == "" {
			t.Errorf("port %d is not reserved: %v", n, p)
		}
	}
	if len(PlatformPorts("bad")) != 3 {
		t.Error("a bad listen address added a port")
	}
}
