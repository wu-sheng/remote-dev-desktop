package codeview

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// These tests run the real thing: Git checkouts made by git, AoE's event store written with
// python3's sqlite3 in AoE's schema, the embedded helper reading it, and the session call
// answered through the HTTP handler. No agent and no code_view_link call is involved.

func needPython(t *testing.T) {
	t.Helper()
	if _, err := findPython(); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("python3 is needed to test the AoE history reader")
		}
		t.Skip("python3 not found")
	}
}

func runGit(t *testing.T, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

// acpStoreScript writes events into a store laid out as AoE's acp_events.db, in WAL mode.
const acpStoreScript = `
import json, sqlite3, sys
req = json.load(sys.stdin)
con = sqlite3.connect(req["db"])
con.execute("PRAGMA journal_mode=WAL")
con.executescript("""
CREATE TABLE IF NOT EXISTS acp_events (session_id TEXT NOT NULL, seq INTEGER NOT NULL, event_json TEXT NOT NULL,
  created_at INTEGER NOT NULL, discriminant TEXT, PRIMARY KEY (session_id, seq));
CREATE INDEX IF NOT EXISTS idx_acp_events_session_discriminant_seq ON acp_events(session_id, discriminant, seq);
CREATE TABLE IF NOT EXISTS acp_history_store (id INTEGER PRIMARY KEY CHECK (id = 1), incarnation TEXT NOT NULL);
""")
con.execute("INSERT OR IGNORE INTO acp_history_store VALUES (1, ?)", (req["incarnation"],))
con.executemany("INSERT INTO acp_events VALUES (?, ?, ?, ?, ?)", req["rows"])
con.commit()
con.close()
`

// acpStore is a test AoE event store with per-session seqs.
type acpStore struct {
	t           *testing.T
	db          string
	incarnation string
	seqs        map[string]int64
}

func newACPStore(t *testing.T, aoeConfig string) *acpStore {
	return &acpStore{t: t, db: filepath.Join(filepath.Dir(aoeConfig), "acp_events.db"), incarnation: "inc-1", seqs: map[string]int64{}}
}

// ev is one AoE event: {discriminant: body}.
type ev map[string]any

func (s *acpStore) add(session string, events ...ev) {
	s.t.Helper()
	var rows [][]any
	for _, e := range events {
		for disc := range e {
			s.seqs[session]++
			b, _ := json.Marshal(e)
			rows = append(rows, []any{session, s.seqs[session], string(b), 1_700_000_000_000 + s.seqs[session], disc})
		}
	}
	req, _ := json.Marshal(map[string]any{"db": s.db, "incarnation": s.incarnation, "rows": rows})
	cmd := exec.Command("python3", "-c", acpStoreScript)
	cmd.Stdin = strings.NewReader(string(req))
	if out, err := cmd.CombinedOutput(); err != nil {
		s.t.Fatalf("writing the event store: %v: %s", err, out)
	}
}

func jsonText(v any) string { b, _ := json.Marshal(v); return string(b) }

// A tool call as AoE records it: started, its arguments (and diffs), completed.
func toolCall(id, kind string, args any, diffs []string, failed bool) []ev {
	var ds any
	if diffs != nil {
		var list []map[string]any
		for _, p := range diffs {
			list = append(list, map[string]any{"path": p, "old_text": nil, "new_text": "SECRET-DIFF-TEXT", "created_at": "t"})
		}
		ds = list
	}
	preview, ok := args.(string) // a preview cut short is a string that is not JSON
	if !ok {
		preview = jsonText(args)
	}
	return []ev{
		{"ToolCallStarted": map[string]any{"tool_call": map[string]any{"id": id, "kind": kind, "name": "SECRET-NAME " + id,
			"args_preview": "{}", "started_at": "t"}}},
		{"ToolCallUpdated": map[string]any{"tool_call_id": id, "args_preview": preview, "title": "SECRET-TITLE", "diffs": ds, "prompt": nil}},
		{"ToolCallContent": map[string]any{"tool_call_id": id, "content": "SECRET-OUTPUT"}},
		{"ToolCallCompleted": map[string]any{"tool_call_id": id, "is_error": failed, "content": "SECRET-RESULT", "async_subagent": false}},
	}
}

func calls(cs ...[]ev) []ev {
	var out []ev
	for _, c := range cs {
		out = append(out, c...)
	}
	return out
}

// world is a repository with a worktree inside it and one outside, an unrelated repository,
// aoe sessions over them, the event store and the HTTP API.
type world struct {
	*env
	main, inside, outside, other, forged, pointer, scratch string
	store                                                  *acpStore
	mod                                                    *Module
	mux                                                    *http.ServeMux
}

func newWorld(t *testing.T) *world {
	needPython(t)
	w := &world{env: newEnv(t)}
	w.main = filepath.Join(w.base, "src", "obs")
	w.inside = filepath.Join(w.main, ".worktree", "eval-pages")
	w.outside = filepath.Join(w.base, "elsewhere", "obs-outside")
	w.other = filepath.Join(w.base, "src", "other")
	w.forged = filepath.Join(w.base, "src", "forged")
	w.pointer = filepath.Join(w.base, "src", "pointer")
	w.scratch = filepath.Join(w.base, "scratch")
	for _, r := range []string{w.main, w.other} {
		runGit(t, "init", "-q", "-b", "main", r)
		write(t, r, "README.md", "# "+filepath.Base(r)+"\n")
		write(t, r, "docs/guide.md", "guide\n")
		runGit(t, "-C", r, "add", ".")
		runGit(t, "-C", r, "-c", "user.name=T", "-c", "user.email=t@example.invalid", "commit", "-qm", "base")
	}
	runGit(t, "-C", w.main, "worktree", "add", "-q", "-b", "eval-pages", w.inside)
	runGit(t, "-C", w.main, "worktree", "add", "-q", "-b", "outside", w.outside)
	write(t, w.inside, "ui/Page.vue", "<template/>\n")
	write(t, w.outside, "pkg/a.go", "package pkg\n")
	// A directory claiming, by a copied .git file, to be the eval-pages worktree.
	write(t, w.forged, "x.go", "package x\n")
	b, err := os.ReadFile(filepath.Join(w.inside, ".git"))
	must(t, err)
	must(t, os.WriteFile(filepath.Join(w.forged, ".git"), b, 0o644))
	// A directory whose .git file points straight at the repository's Git directory.
	write(t, w.pointer, "x.go", "package x\n")
	write(t, w.pointer, ".git", "gitdir: "+filepath.Join(w.main, ".git")+"\n")
	write(t, w.scratch, "notes.md", "notes\n") // a plain directory, no Git

	w.records([]map[string]any{
		{"id": "f1c7f1c7f1c7f1c7", "title": "obs", "project_path": w.main},
		{"id": "b000000000000002", "title": "obs two", "project_path": w.main},
		{"id": "c000000000000003", "title": "obs idle", "project_path": w.main},
		{"id": "d000000000000004", "title": "multi", "project_path": filepath.Join(w.base, "ws"), "workspace_info": map[string]any{
			"repos": []map[string]string{{"worktree_path": w.main}, {"worktree_path": w.other}}}},
		{"id": "e000000000000005", "title": "scratch", "project_path": w.scratch},
	})
	w.store = newACPStore(t, w.aoe)
	w.mod = New(Options{Home: w.home, AOEConfig: w.aoe, StateDir: w.state})
	w.mux = http.NewServeMux()
	w.mod.Register(w.mux)
	return w
}

func (w *world) records(recs []map[string]any) {
	b, _ := json.Marshal(recs)
	p := filepath.Join(filepath.Dir(w.aoe), "profiles", "default", "sessions.json")
	must(w.t, os.MkdirAll(filepath.Dir(p), 0o700))
	must(w.t, os.WriteFile(p+".tmp", b, 0o600))
	must(w.t, os.Rename(p+".tmp", p))
}

// roots asks the API for a session's roots, as File Workspaces does.
func (w *world) roots(session string) []rootInfo {
	w.t.Helper()
	rec := httptest.NewRecorder()
	w.mux.ServeHTTP(rec, httptest.NewRequest("GET", "/desk-api/code-view/sessions/"+session, nil))
	if rec.Code != http.StatusOK {
		w.t.Fatalf("GET session %s: %d %s", session, rec.Code, rec.Body)
	}
	var v sessionView
	must(w.t, json.Unmarshal(rec.Body.Bytes(), &v))
	return v.Roots
}

func paths(roots []rootInfo) []string {
	var out []string
	for _, r := range roots {
		out = append(out, r.Path)
	}
	return out
}

func samePaths(t *testing.T, what string, roots []rootInfo, want ...string) {
	t.Helper()
	got := paths(roots)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("%s:\n got  %q\n want %q", what, got, want)
	}
	for i, r := range roots {
		if r.Primary != (i == 0) {
			t.Errorf("%s: only the first root is primary: %+v", what, roots)
		}
	}
}

// The live case: a session launched in the main checkout works in a linked worktree. Its tool
// calls alone put that worktree first, and the launch directory, which it did not use, is left
// out; everything that is not a successful tool call's path field counts for nothing.
func TestSessionWorktreesFromToolCalls(t *testing.T) {
	w := newWorld(t)
	const sA, sB, sC, sM = "f1c7f1c7f1c7f1c7", "b000000000000002", "c000000000000003", "d000000000000004"
	w.store.add(sA, calls(
		toolCall("t1", "edit", map[string]any{"file_path": filepath.Join(w.inside, "ui/Page.vue"), "content": "SECRET-CONTENT"},
			[]string{filepath.Join(w.inside, "ui/Page.vue")}, false),
		[]ev{{"AgentMessageChunk": map[string]any{"text": "I will now edit " + filepath.Join(w.main, "README.md")}}},
		[]ev{{"UserPromptSent": map[string]any{"text": "look at " + filepath.Join(w.main, "docs")}}},
		toolCall("t2", "execute", map[string]any{"command": "cd " + w.main + " && git status", "description": "status"}, nil, false),
		toolCall("t3", "edit", map[string]any{"file_path": filepath.Join(w.main, "README.md")}, nil, true), // failed
		toolCall("t4", "read", map[string]any{"file_path": filepath.Join(w.main, ".git", "config")}, nil, false),
		toolCall("t5", "read", map[string]any{"file_path": filepath.Join(w.other, "README.md")}, nil, false),
		toolCall("t6", "other", map[string]any{"path": w.main}, nil, false),
		toolCall("t7", "edit", map[string]any{"file_path": filepath.Join(w.forged, "x.go")}, nil, false),
		toolCall("t7a", "edit", map[string]any{"file_path": filepath.Join(w.pointer, "x.go")}, nil, false),
		// A worktree removed since: its files say nothing about the main checkout around it.
		toolCall("t7b", "search", map[string]any{"pattern": "SECRET", "path": filepath.Join(w.main, ".worktree", "gone")}, nil, false),
		// The latest: a Write whose preview was cut short, so it is no longer JSON.
		toolCall("t8", "edit", `{"file_path":"`+filepath.Join(w.outside, "pkg/a.go")+`","content":"SECRET-TRUNCATED`, nil, false),
	)...)
	// Another session in the same repository works in the main checkout.
	w.store.add(sB, toolCall("t1", "read", map[string]any{"file_path": filepath.Join(w.main, "README.md")}, nil, false)...)
	// The multi-repo session edits eval-pages.
	w.store.add(sM, toolCall("m1", "edit", map[string]any{"path": filepath.Join(w.inside, "ui/Page.vue")}, nil, false)...)

	a := w.roots(sA)
	samePaths(t, "session A", a, w.outside, w.inside)
	if a[0].Branch != "outside" || a[1].Branch != "eval-pages" || !a[0].Git {
		t.Errorf("session A heads: %+v", a)
	}
	samePaths(t, "session B, same repository", w.roots(sB), w.main)
	samePaths(t, "session C, no history: the launch directory", w.roots(sC), w.main)
	m := w.roots(sM)
	samePaths(t, "multi-repo session: AoE's worktrees first", m, w.main, w.other, w.inside)

	// Reopening reads only what was added: a Kiro read with operations in the main checkout,
	// then a command run in eval-pages. The ids stay as they were.
	cursor := w.mod.svc.acp.sessions[sA].cursor
	w.store.add(sA, calls(
		toolCall("t9", "read", map[string]any{"operations": []map[string]any{{"mode": "Directory", "path": filepath.Join(w.main, "docs")}}}, nil, false),
		toolCall("t10", "execute", map[string]any{"command": "SECRET-COMMAND", "working_dir": filepath.Join(w.inside, "ui")}, nil, false),
	)...)
	again := w.roots(sA)
	samePaths(t, "session A after more work", again, w.inside, w.main, w.outside)
	if again[0].ID != a[1].ID || again[2].ID != a[0].ID {
		t.Errorf("ids changed: %+v then %+v", a, again)
	}
	if st := w.mod.svc.acp.sessions[sA]; st.cursor != w.store.seqs[sA] || cursor >= st.cursor {
		t.Errorf("cursor %d then %d, want %d", cursor, st.cursor, w.store.seqs[sA])
	}

	// A root linked with code_view_link stays listed, after the ones in use.
	notes := filepath.Join(w.base, "notes")
	write(t, notes, "n.md", "n\n")
	if _, err := w.mod.svc.resolveLink(notes, "", 0, "", sA); err != nil {
		t.Fatal(err)
	}
	samePaths(t, "session A with a link", w.roots(sA), w.inside, w.main, w.outside, cleanAbs(notes))
}

// The store is read a window at a time, and the same answer comes out however it is cut; an
// unchanged store is not read again, a replaced one is read from the start, and a store that
// cannot be read leaves what was known, with the launch directory back as the fallback.
func TestSessionHistoryWindowsAndFallbacks(t *testing.T) {
	w := newWorld(t)
	const sA, sC = "f1c7f1c7f1c7f1c7", "c000000000000003"
	var events []ev
	for i := 0; i < 3000; i++ { // chatter between the tool calls
		events = append(events, ev{"AgentThoughtChunk": map[string]any{"text": "SECRET-THOUGHT"}})
	}
	events = append(events, toolCall("t1", "edit", map[string]any{"file_path": filepath.Join(w.inside, "ui/Page.vue")}, nil, false)...)
	for i := 0; i < 3000; i++ {
		events = append(events, ev{"AgentMessageChunk": map[string]any{"text": "SECRET-MESSAGE"}})
	}
	// A call whose completion is in a later window than its start.
	events = append(events, toolCall("t2", "read", map[string]any{"file_path": filepath.Join(w.outside, "pkg/a.go")}, nil, false)...)
	w.store.add(sA, events...)

	runs := 0
	w.mod.svc.acp.python = func() (string, error) { runs++; return findPython() }
	w.mod.svc.acp.window = 1001
	samePaths(t, "read in windows", w.roots(sA), w.outside, w.inside)
	if runs < 6 {
		t.Errorf("%d helper runs for %d events in windows of 1001", runs, w.store.seqs[sA])
	}
	runs = 0
	samePaths(t, "read again", w.roots(sA), w.outside, w.inside)
	if runs != 0 {
		t.Errorf("an unchanged store was read again (%d runs)", runs)
	}

	// AoE's store made anew: its history is read from the start.
	must(t, os.Remove(w.store.db))
	_ = os.Remove(w.store.db + "-wal")
	_ = os.Remove(w.store.db + "-shm")
	w.store = newACPStore(t, w.aoe)
	w.store.incarnation = "inc-2"
	w.store.add(sA, toolCall("n1", "edit", map[string]any{"file_path": filepath.Join(w.inside, "ui/Page.vue")}, nil, false)...)
	samePaths(t, "a new store", w.roots(sA), w.inside)

	// A store that cannot be read: what was read before stays, and the launch directory is the
	// fallback after it, since the session may have worked there since.
	w.store.add(sA, toolCall("n2", "read", map[string]any{"file_path": filepath.Join(w.main, "README.md")}, nil, false)...)
	w.mod.svc.acp.python = func() (string, error) { return "", errors.New("python3 is not installed") }
	samePaths(t, "the store unreadable", w.roots(sA), w.inside, w.main)
	w.store.add(sA, toolCall("n3", "read", map[string]any{"file_path": filepath.Join(w.outside, "pkg/a.go")}, nil, false)...)
	w.mod.svc.acp.python = findPython
	samePaths(t, "readable again: the main checkout used", w.roots(sA), w.outside, w.main, w.inside)

	// Cold start on a corrupt store, and without one: the launch directory.
	must(t, os.WriteFile(w.store.db+"-wal", nil, 0o600))
	must(t, os.WriteFile(w.store.db, []byte("not a database"), 0o600))
	w.mod.svc.acp.sessions = map[string]*acpState{}
	samePaths(t, "a corrupt store", w.roots(sA), w.main)
	must(t, os.Remove(w.store.db))
	samePaths(t, "no store", w.roots(sC), w.main)
}

// The helper hands over ids, kinds, error flags and paths, nothing else: no message, prompt,
// command, title, tool output, diff text or file content.
func TestSessionHistoryHelperSelectsPathsOnly(t *testing.T) {
	w := newWorld(t)
	const sA = "f1c7f1c7f1c7f1c7"
	w.store.add(sA, calls(
		[]ev{{"UserPromptSent": map[string]any{"text": "SECRET-PROMPT /etc/passwd"}}},
		toolCall("t1", "edit", map[string]any{"file_path": filepath.Join(w.inside, "ui/Page.vue"), "content": "SECRET-CONTENT",
			"old_string": "SECRET-OLD", "new_string": "SECRET-NEW"}, []string{filepath.Join(w.inside, "ui/Page.vue")}, false),
		toolCall("t2", "execute", map[string]any{"command": "SECRET-COMMAND /srv/x", "description": "SECRET-DESCRIPTION"}, nil, false),
		toolCall("t3", "edit", `{"file_path":"`+filepath.Join(w.outside, "pkg/a.go")+`","content":"SECRET-TRUNCATED`, nil, false),
		toolCall("t4", "edit", `{"command":"create","path":"/srv/SECRET-IN-BROKEN-PREVIEW`, nil, false),
	)...)
	python, _ := findPython()
	out, err := exec.Command(python, "-I", "-S", "-c", acpPathsScript, w.store.db, sA, "0", "0", "0", "", "100000").Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "SECRET") || strings.Contains(string(out), "/srv") || strings.Contains(string(out), "/etc") {
		t.Fatalf("the helper passed on more than paths: %s", out)
	}
	var b acpBatch
	must(t, json.Unmarshal(out, &b))
	var got []string
	for _, r := range b.Rows {
		if r.Type == 1 {
			got = append(got, r.Val)
		} else if !acpKinds[r.Val] && r.Val != "0" && r.Val != "1" {
			t.Errorf("row %+v", r)
		}
	}
	want := []string{"f" + filepath.Join(w.inside, "ui/Page.vue"), "f" + filepath.Join(w.inside, "ui/Page.vue"), "f" + filepath.Join(w.outside, "pkg/a.go")}
	if strings.Join(got, "\n") != strings.Join(want, "\n") || b.Hi != w.store.seqs[sA] || b.Upto != b.Hi || b.Incarnation != "inc-1" {
		t.Errorf("paths %q, batch %+v", got, b)
	}
	if v, err := w.mod.svc.sessionRoots(context.Background(), sA); err != nil || len(v.Roots) != 2 {
		t.Errorf("roots %+v, %v", v, err)
	}
}

// The primary and the launch fallback. A session launched in the main checkout whose tool calls
// all worked in eval-pages lists eval-pages alone, as its primary: the unused launch folder is
// left out. Once it uses the main checkout too, both are listed, the latest first. An AoE
// multi-repo session keeps its own worktrees first, and a linked root stays listed.
func TestSessionPrimaryIsTheCheckoutInUse(t *testing.T) {
	w := newWorld(t)
	const sA, sM = "f1c7f1c7f1c7f1c7", "d000000000000004"
	w.store.add(sA, calls(
		toolCall("t1", "read", map[string]any{"file_path": filepath.Join(w.inside, "ui/Page.vue")}, nil, false),
		toolCall("t2", "edit", map[string]any{"file_path": filepath.Join(w.inside, "ui/Page.vue")},
			[]string{filepath.Join(w.inside, "ui/Page.vue")}, false),
	)...)
	only := w.roots(sA)
	samePaths(t, "only eval-pages used", only, w.inside)
	if !only[0].Primary || only[0].Branch != "eval-pages" {
		t.Errorf("eval-pages is not the primary: %+v", only)
	}

	w.store.add(sA, toolCall("t3", "execute", map[string]any{"command": "SECRET", "cwd": w.main}, nil, false)...)
	samePaths(t, "main used too", w.roots(sA), w.main, w.inside)

	w.store.add(sM, toolCall("m1", "edit", map[string]any{"file_path": filepath.Join(w.outside, "pkg/a.go")}, nil, false)...)
	notes := filepath.Join(w.base, "notes")
	write(t, notes, "n.md", "n\n")
	if _, err := w.mod.svc.resolveLink(notes, "", 0, "", sM); err != nil {
		t.Fatal(err)
	}
	samePaths(t, "multi-repo session", w.roots(sM), w.main, w.other, w.outside, cleanAbs(notes))
}

// The names agents give a tool call's file and directory: Codex's workdir, working_directory,
// cwd and working_dir, filePath, and the filePath of the file a tool's metadata names (Claude
// Code's toolResponse.file and the files a shell command edited, bashEditDiff.files[]).
func TestSessionHistoryFieldNames(t *testing.T) {
	w := newWorld(t)
	const sA = "f1c7f1c7f1c7f1c7"
	meta := func(id string, response map[string]any) ev {
		return ev{"RawAgentUpdate": map[string]any{"payload": map[string]any{"toolCallId": id,
			"_meta": map[string]any{"claudeCode": map[string]any{"toolName": "Bash", "toolResponse": response}}}}}
	}
	shell := toolCall("t6", "execute", map[string]any{"command": "SECRET-COMMAND"}, nil, false)
	shell = append(shell[:3:3], meta("t6", map[string]any{"stdout": "SECRET-STDOUT", "bashEditDiff": map[string]any{
		"files": []map[string]any{{"filePath": filepath.Join(w.inside, "ui/Page.vue"), "hunks": []any{map[string]any{"lines": []string{"SECRET-LINE"}}}}}}}), shell[3])
	read := toolCall("t7", "read", map[string]any{"command": "SECRET"}, nil, false)
	read = append(read[:3:3], meta("t7", map[string]any{"file": map[string]any{"filePath": filepath.Join(w.main, "README.md"), "content": "SECRET-CONTENT"}}), read[3])
	w.store.add(sA, calls(
		toolCall("t1", "execute", map[string]any{"command": "SECRET", "workdir": w.outside}, nil, false),
		toolCall("t2", "execute", map[string]any{"command": "SECRET", "working_directory": filepath.Join(w.inside, "ui")}, nil, false),
		toolCall("t3", "execute", map[string]any{"command": "SECRET", "cwd": w.main}, nil, false),
		toolCall("t4", "edit", map[string]any{"filePath": filepath.Join(w.outside, "pkg/a.go")}, nil, false),
		toolCall("t5", "edit", `{"filePath":"`+filepath.Join(w.main, "docs/guide.md")+`","content":"SECRET-TRUNCATED`, nil, false),
		shell, read,
	)...)
	python, _ := findPython()
	out, err := exec.Command(python, "-I", "-S", "-c", acpPathsScript, w.store.db, sA, "0", "0", "0", "", "100000").Output()
	must(t, err)
	if strings.Contains(string(out), "SECRET") {
		t.Fatalf("the helper passed on more than paths: %s", out)
	}
	var b acpBatch
	must(t, json.Unmarshal(out, &b))
	var got []string
	for _, r := range b.Rows {
		if r.Type == 1 {
			got = append(got, r.ID+" "+r.Val)
		}
	}
	want := []string{"t1 p" + w.outside, "t2 p" + filepath.Join(w.inside, "ui"), "t3 p" + w.main,
		"t4 f" + filepath.Join(w.outside, "pkg/a.go"), "t5 f" + filepath.Join(w.main, "docs/guide.md"),
		"t6 f" + filepath.Join(w.inside, "ui/Page.vue"), "t7 f" + filepath.Join(w.main, "README.md")}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("paths:\n got  %q\n want %q", got, want)
	}
	samePaths(t, "by every name", w.roots(sA), w.main, w.inside, w.outside)
}

// Only two kinds of working tree count for what tool calls touch: a repository's main working
// tree, with a .git directory of its own, and a linked worktree its repository names back. A
// root linked for a session gives it a repository only while it is the directory registered; a
// session with no repository at all has its history left unread.
func TestSessionCheckoutsAndRepositoryScope(t *testing.T) {
	w := newWorld(t)
	for dir, ok := range map[string]bool{w.main: true, w.inside: true, w.outside: true, w.other: true,
		w.forged: false, w.pointer: false, w.scratch: false} {
		if _, got := verifiedCommonDir(dir); got != ok {
			t.Errorf("verifiedCommonDir(%s) = %v", dir, got)
		}
	}
	const sP = "e000000000000005" // launched in a plain directory
	runs := 0
	w.mod.svc.acp.python = func() (string, error) { runs++; return findPython() }
	w.store.add(sP, toolCall("p1", "edit", map[string]any{"file_path": filepath.Join(w.inside, "ui/Page.vue")}, nil, false)...)
	samePaths(t, "no repository", w.roots(sP), w.scratch)
	if runs != 0 {
		t.Errorf("the history of a session with no repository was read (%d runs)", runs)
	}

	// Linking a worktree of obs gives the session obs: its tool calls in eval-pages count.
	if _, err := w.mod.svc.resolveLink(w.outside, "", 0, "", sP); err != nil {
		t.Fatal(err)
	}
	samePaths(t, "with a linked worktree of obs", w.roots(sP), w.inside, w.outside)
	if runs == 0 {
		t.Error("the history was not read")
	}

	// The linked directory replaced by a worktree of another repository at the same path: it
	// no longer gives the session a repository, so neither obs nor the other repository counts.
	must(t, os.Rename(w.outside, w.outside+".old"))
	runGit(t, "-C", w.other, "worktree", "add", "-q", "-b", "swap", w.outside)
	w.store.add(sP, toolCall("p2", "read", map[string]any{"file_path": filepath.Join(w.other, "README.md")}, nil, false)...)
	runs = 0
	samePaths(t, "the linked root replaced", w.roots(sP), w.scratch)
	if runs != 0 {
		t.Errorf("the history was read with no repository left (%d runs)", runs)
	}
}
