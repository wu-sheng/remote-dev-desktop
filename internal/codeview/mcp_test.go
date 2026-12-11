package codeview

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const site = "https://remotedev.ws"

// mcpRun sends messages to a fresh MCP server and returns its replies, one per line.
func mcpRun(t *testing.T, e *env, session, cwd string, msgs ...string) []map[string]any {
	t.Helper()
	var out bytes.Buffer
	err := ServeMCP(context.Background(), strings.NewReader(strings.Join(msgs, "\n")+"\n"), &out, MCPOptions{
		Home: e.home, AOEConfig: e.aoe, StateDir: e.state, PublicURL: site, Session: session, Cwd: cwd, Version: "test"})
	must(t, err)
	var replies []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("reply %q: %v", line, err)
		}
		replies = append(replies, m)
	}
	return replies
}

func callMsg(id int, args map[string]any) string {
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": "tools/call",
		"params": map[string]any{"name": "code_view_link", "arguments": args}})
	return string(b)
}

// link calls code_view_link once and returns its text and whether it is an error.
func link(t *testing.T, e *env, session, cwd string, args map[string]any) (string, bool) {
	t.Helper()
	r := mcpRun(t, e, session, cwd, callMsg(1, args))
	if len(r) != 1 {
		t.Fatalf("replies = %v", r)
	}
	res, ok := r[0]["result"].(map[string]any)
	if !ok {
		t.Fatalf("no result: %v", r[0])
	}
	text := res["content"].([]any)[0].(map[string]any)["text"].(string)
	return text, res["isError"] == true
}

func TestMCPProtocol(t *testing.T) {
	e := newEnv(t)
	r := mcpRun(t, e, "", e.base,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":"two","method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":4,"method":"resources/list"}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"other","arguments":{}}}`,
		`not json`,
		`{"jsonrpc":"2.0","id":7,"method":"initialize","params":{"protocolVersion":"1999-01-01"}}`,
	)
	if len(r) != 7 {
		t.Fatalf("%d replies: %v", len(r), r)
	}
	init := r[0]["result"].(map[string]any)
	if init["protocolVersion"] != "2025-03-26" || init["capabilities"].(map[string]any)["tools"] == nil {
		t.Errorf("initialize = %v", init)
	}
	tools := r[1]["result"].(map[string]any)["tools"].([]any)
	// The desktop finds a structured-view session's worktrees without the agent: the text says
	// so, and no longer tells the agent to link every checkout it works in.
	desc, _ := tools[0].(map[string]any)["description"].(string)
	for _, text := range []string{init["instructions"].(string), desc} {
		if strings.Contains(text, "only the launch directory") || strings.Contains(text, "without waiting to be asked") ||
			!strings.Contains(text, "structured view") {
			t.Errorf("outdated MCP text: %s", text)
		}
	}
	tool := tools[0].(map[string]any)
	schema := tool["inputSchema"].(map[string]any)
	if r[1]["id"] != "two" || len(tools) != 1 || tool["name"] != "code_view_link" ||
		fmt.Sprint(schema["required"]) != "[root]" || schema["properties"].(map[string]any)["line"] == nil {
		t.Errorf("tools/list = %v", r[1])
	}
	if res, ok := r[2]["result"].(map[string]any); !ok || len(res) != 0 {
		t.Errorf("ping = %v", r[2])
	}
	for i, code := range map[int]float64{3: -32601, 4: -32602, 5: -32700} {
		if got := r[i]["error"].(map[string]any)["code"]; got != code {
			t.Errorf("reply %d = %v, want error %v", i, r[i], code)
		}
	}
	if v := r[6]["result"].(map[string]any)["protocolVersion"]; v != mcpLatest {
		t.Errorf("unknown version answered with %v", v)
	}
	var out bytes.Buffer
	must(t, ServeMCP(context.Background(), strings.NewReader(`[{"jsonrpc":"2.0","id":6,"method":"ping"},{"jsonrpc":"2.0","method":"notifications/cancelled"}]`+"\n"), &out,
		MCPOptions{Home: e.home, AOEConfig: e.aoe, StateDir: e.state, PublicURL: site, Cwd: e.base}))
	if strings.TrimSpace(out.String()) != `[{"jsonrpc":"2.0","id":6,"result":{}}]` {
		t.Errorf("batch = %s", out.String())
	}
	if err := ServeMCP(context.Background(), strings.NewReader(""), &out, MCPOptions{PublicURL: "http://remotedev.ws"}); err == nil {
		t.Error("a plain-http site address was accepted")
	}
}

func TestMCPLinks(t *testing.T) {
	e := newEnv(t)
	repo := gitRepo(t, filepath.Join(e.home, "work", "repo"), "main")
	write(t, repo, "src/demo.js", "export const a = 1;\nexport const b = 2;\n")
	write(t, repo, "docs/a b&c#d.md", "# x\n")
	wt := worktree(t, repo, filepath.Join(e.home, "work", "repo-wt"), "repo-wt", "wt")
	write(t, wt, "src/demo.js", "export const a = 1;\n")
	plain := filepath.Join(e.base, "non-git")
	write(t, plain, "read.txt", "one\ntwo\nthree\n")

	u1, isErr := link(t, e, "", e.base, map[string]any{"root": repo, "file": "src/demo.js", "line": 1})
	if isErr {
		t.Fatal(u1)
	}
	r, _, _ := e.svc.reg.live(repo)
	if u1 != site+"/code-view/"+r.ID+"?file=src/demo.js&line=1" {
		t.Fatalf("link = %s", u1)
	}
	if strings.Contains(u1, "work") || strings.Contains(u1, "home") {
		t.Errorf("the link shows the local path: %s", u1)
	}
	u2, _ := link(t, e, "", e.base, map[string]any{"root": wt, "file": "src/demo.js", "line": 1})
	u3, _ := link(t, e, "", e.base, map[string]any{"root": repo, "file": "src/demo.js", "line": 1})
	if u1 != u3 || u1 == u2 {
		t.Fatalf("same root, same link; other worktree, other link: %s %s %s", u1, u2, u3)
	}

	same := []map[string]any{
		{"root": filepath.Join(repo, "src"), "file": "demo.js", "line": "1"}, // a directory inside the worktree
		{"root": filepath.Join(repo, "src", "demo.js"), "line": 1},           // a file as the root
		{"root": "work/repo", "file": filepath.Join(repo, "src/demo.js"), "line": 1.0},
		{"root": r.ID, "file": "src/demo.js", "line": 1}, // the id from an earlier link
	}
	for _, args := range same {
		cwd := e.base
		if args["root"] == "work/repo" {
			cwd = e.home
		}
		if got, isErr := link(t, e, "", cwd, args); isErr || got != u1 {
			t.Errorf("%v = %s (error %v), want %s", args, got, isErr, u1)
		}
	}

	if got, isErr := link(t, e, "", e.base, map[string]any{"root": plain}); isErr || !strings.HasPrefix(got, site+"/code-view/") || strings.Contains(got, "?") {
		t.Errorf("non-Git root = %s %v", got, isErr)
	}
	got, isErr := link(t, e, "", e.base, map[string]any{"root": repo, "file": "docs/a b&c#d.md"})
	if isErr {
		t.Fatal(got)
	}
	pu, err := url.Parse(got)
	if err != nil || pu.Query().Get("file") != "docs/a b&c#d.md" || pu.Fragment != "" {
		t.Errorf("escaped link = %s (%v)", got, err)
	}

	for _, args := range []map[string]any{
		{},
		{"root": e.home},
		{"root": "/"},
		{"root": filepath.Join(e.base, "missing")},
		{"root": repo, "file": "nope.js"},
		{"root": repo, "file": "../repo-wt/src/demo.js"},
		{"root": repo, "file": filepath.Join(wt, "src/demo.js")},
		{"root": repo, "file": ".git/config"},
		{"root": repo, "file": "src/demo.js", "line": 3},
		{"root": repo, "file": "src/demo.js", "line": 0},
		{"root": repo, "file": "src/demo.js", "line": 1.5},
		{"root": repo, "file": "src", "line": 1},
		{"root": repo, "line": 2},
	} {
		if got, isErr := link(t, e, "", e.base, args); !isErr {
			t.Errorf("%v = %s, want an error", args, got)
		}
	}
}

func TestMCPRegistersSecondaryWorktreesForTheSession(t *testing.T) {
	e := newEnv(t)
	main := gitRepo(t, filepath.Join(e.home, "work", "app"), "main")
	wt1 := worktree(t, main, filepath.Join(e.home, "work", "app-one"), "app-one", "one")
	wt2 := worktree(t, main, filepath.Join(e.home, "work", "app-two"), "app-two", "two")
	e.sessions("main", fakeSession{ID: "0123456789abcdef", Title: "App", Path: main})
	for _, d := range []string{main, wt1, wt2, wt1} {
		if got, isErr := link(t, e, "0123456789abcdef", main, map[string]any{"root": d}); isErr {
			t.Fatal(got)
		}
	}
	v, err := e.svc.sessionRoots(context.Background(), "0123456789abcdef")
	must(t, err)
	var got []string
	for _, r := range v.Roots {
		got = append(got, fmt.Sprintf("%s:%v", r.Name, r.Primary))
	}
	if strings.Join(got, " ") != "app:true app-one:false app-two:false" {
		t.Fatalf("session roots = %v", got)
	}
	// A session aoe does not know registers nothing for it.
	if _, isErr := link(t, e, "ffffffffffffffff", main, map[string]any{"root": wt1}); isErr {
		t.Fatal("unknown session")
	}
	d, _ := e.svc.reg.read()
	if _, ok := d.Sessions["ffffffffffffffff"]; ok {
		t.Error("an unknown session got secondary roots")
	}
}

func TestSessionFromEnv(t *testing.T) {
	for env, want := range map[string]string{
		"AOE_INSTANCE_ID=0123456789abcdef":                                        "0123456789abcdef",
		"AOE_ARTIFACT_DIR=/h/.config/agent-of-empires/artifacts/e07171f159e54926": "e07171f159e54926",
		"AOE_ARTIFACT_DIR=/h/artifacts/e07171f159e54926/":                         "e07171f159e54926",
		"AOE_INSTANCE_ID=../../etc":                                               "",
		"AOE_ARTIFACT_DIR=":                                                       "",
		"OTHER=x":                                                                 "",
	} {
		k, v, _ := strings.Cut(env, "=")
		if got := sessionFromEnv(func(n string) string {
			if n == k {
				return v
			}
			return ""
		}); got != want {
			t.Errorf("%s: %q, want %q", env, got, want)
		}
	}
}

// An agent may start the MCP server with a trimmed environment; the session is then found in
// an ancestor's environment.
func TestCallerSessionFromAncestors(t *testing.T) {
	if os.Getenv("CODEVIEW_HELPER") == "1" {
		fmt.Print("session=" + callerSession(os.Getenv))
		os.Exit(0)
	}
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc")
	}
	if parentOf(os.Getpid()) != os.Getppid() {
		t.Fatalf("parentOf = %d, want %d", parentOf(os.Getpid()), os.Getppid())
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	// sh, with the session in its environment, starts this test binary with a clean one and
	// stays its parent ("; true" keeps sh from handing its process over).
	cmd := exec.Command(sh, "-c", `env -i CODEVIEW_HELPER=1 "$0" -test.run=TestCallerSessionFromAncestors; true`, os.Args[0])
	cmd.Env = append(os.Environ(), "AOE_ARTIFACT_DIR=/x/artifacts/feedc0ffee123456")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if !strings.Contains(string(out), "session=feedc0ffee123456") {
		t.Fatalf("helper said %q", out)
	}
}
