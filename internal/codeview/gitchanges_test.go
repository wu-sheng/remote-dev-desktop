package codeview

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// gitRunner runs the real git in a hermetic environment to build a fixture repository. It is
// only the test scaffolding; the code under test drives git itself through gitTree.
type gitRunner struct {
	t   *testing.T
	bin string
	dir string
}

func newGitRunner(t *testing.T, dir string) *gitRunner {
	t.Helper()
	bin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	must(t, os.MkdirAll(dir, 0o755))
	g := &gitRunner{t: t, bin: bin, dir: dir}
	g.run("init", "-q", "-b", "main")
	g.run("config", "user.name", "Test")
	g.run("config", "user.email", "test@example.invalid")
	g.run("config", "commit.gpgsign", "false")
	return g
}

func (g *gitRunner) run(args ...string) string {
	g.t.Helper()
	cmd := exec.Command(g.bin, args...)
	cmd.Dir = g.dir
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_DATE=2026-01-01T00:00:00Z", "GIT_COMMITTER_DATE=2026-01-01T00:00:00Z",
		"HOME="+g.dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		g.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

func writeFile(t *testing.T, dir, rel, body string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	must(t, os.MkdirAll(filepath.Dir(p), 0o755))
	must(t, os.WriteFile(p, []byte(body), 0o644))
}

// changeByPath finds a change in a view, by its current path.
func changeByPath(cs []change, p string) (change, bool) {
	for _, c := range cs {
		if c.Path == p {
			return c, true
		}
	}
	return change{}, false
}

func TestChangesWorkingTreeStagedUnstagedUntracked(t *testing.T) {
	s := newServer(t)
	dir := filepath.Join(s.base, "proj")
	gr := newGitRunner(t, dir)
	writeFile(t, dir, "a.txt", "one\ntwo\nthree\n")
	writeFile(t, dir, "keep.txt", "keep\n")
	gr.run("add", "-A")
	gr.run("commit", "-qm", "base")

	// A staged add, a staged+then-worktree-modified file, an unstaged modify, an untracked file,
	// and a staged deletion.
	writeFile(t, dir, "staged-new.txt", "added and staged\n")
	writeFile(t, dir, "a.txt", "one\nTWO\nthree\nfour\n")
	gr.run("add", "staged-new.txt", "a.txt")
	writeFile(t, dir, "a.txt", "one\nTWO\nthree\nfour\nfive\n") // now also an unstaged change
	writeFile(t, dir, "untracked.txt", "fresh\n")
	gr.run("rm", "-q", "keep.txt")

	r := s.register(dir, "")
	var v changesView
	s.get(t, "/desk-api/code-view/roots/"+r.ID+"/changes?scope=worktree", &v)
	if v.Scope != "worktree" || v.State != "" || v.Branch != "main" {
		t.Fatalf("view = %+v", v)
	}
	a, ok := changeByPath(v.Changes, "a.txt")
	if !ok || !a.Staged || !a.Unstaged || a.Status != "modified" {
		t.Errorf("a.txt = %+v", a)
	}
	if c, ok := changeByPath(v.Changes, "staged-new.txt"); !ok || !c.Staged || c.Status != "added" {
		t.Errorf("staged-new = %+v", c)
	}
	if c, ok := changeByPath(v.Changes, "untracked.txt"); !ok || !c.Untracked || c.Status != "untracked" {
		t.Errorf("untracked = %+v", c)
	}
	if c, ok := changeByPath(v.Changes, "keep.txt"); !ok || !c.Staged || c.Status != "deleted" {
		t.Errorf("deleted = %+v", c)
	}
	// A path must never escape the root.
	if strings.Contains(mustJSON(t, v), s.base) {
		t.Error("a change exposes an absolute path")
	}
}

func TestChangesCleanTreeSaysSo(t *testing.T) {
	s := newServer(t)
	dir := filepath.Join(s.base, "clean")
	gr := newGitRunner(t, dir)
	writeFile(t, dir, "x.go", "package x\n")
	gr.run("add", "-A")
	gr.run("commit", "-qm", "only")
	r := s.register(dir, "")
	var v changesView
	s.get(t, "/desk-api/code-view/roots/"+r.ID+"/changes?scope=worktree", &v)
	if v.State != "clean" || len(v.Changes) != 0 {
		t.Fatalf("clean tree = %+v", v)
	}
}

func TestChangesComparedWithMain(t *testing.T) {
	s := newServer(t)
	dir := filepath.Join(s.base, "branchy")
	gr := newGitRunner(t, dir)
	writeFile(t, dir, "a.txt", "alpha\n")
	writeFile(t, dir, "old.txt", "remove me\n")
	gr.run("add", "-A")
	gr.run("commit", "-qm", "base")
	// A branch one commit ahead of main: a new file, a modified file, a deleted file.
	gr.run("checkout", "-q", "-b", "feature")
	writeFile(t, dir, "a.txt", "alpha\nbeta\n")
	writeFile(t, dir, "new.txt", "brand new\n")
	gr.run("rm", "-q", "old.txt")
	gr.run("add", "-A")
	gr.run("commit", "-qm", "work")

	r := s.register(dir, "")
	var v changesView
	s.get(t, "/desk-api/code-view/roots/"+r.ID+"/changes?scope=main", &v)
	if v.State != "" || v.Base != "main" || v.Ahead != 1 {
		t.Fatalf("compare view = %+v", v)
	}
	for _, want := range []struct{ path, status string }{{"a.txt", "modified"}, {"new.txt", "added"}, {"old.txt", "deleted"}} {
		if c, ok := changeByPath(v.Changes, want.path); !ok || c.Status != want.status {
			t.Errorf("%s = %+v, want %s", want.path, c, want.status)
		}
	}
}

func TestChangesComparedWithMainStates(t *testing.T) {
	s := newServer(t)

	// No main branch at all.
	nomain := filepath.Join(s.base, "nomain")
	gr := newGitRunner(t, nomain)
	gr.run("branch", "-m", "trunk") // rename the unborn branch away from main
	writeFile(t, nomain, "f.txt", "x\n")
	gr.run("add", "-A")
	gr.run("commit", "-qm", "c")
	r := s.register(nomain, "")
	var v changesView
	s.get(t, "/desk-api/code-view/roots/"+r.ID+"/changes?scope=main", &v)
	if v.State != "no-main" {
		t.Errorf("no main = %+v", v)
	}

	// An unborn HEAD (no commit yet).
	unborn := filepath.Join(s.base, "unborn")
	newGitRunner(t, unborn)
	ur := s.register(unborn, "")
	s.get(t, "/desk-api/code-view/roots/"+ur.ID+"/changes?scope=main", &v)
	if v.State != "unborn" {
		t.Errorf("unborn = %+v", v)
	}
	// The working-tree scope still works on an unborn branch.
	writeFile(t, unborn, "draft.txt", "hi\n")
	s.get(t, "/desk-api/code-view/roots/"+ur.ID+"/changes?scope=worktree", &v)
	if c, ok := changeByPath(v.Changes, "draft.txt"); !ok || !c.Untracked {
		t.Errorf("unborn worktree = %+v", v)
	}
}

func TestDiffWorktreeAndMain(t *testing.T) {
	s := newServer(t)
	dir := filepath.Join(s.base, "diffs")
	gr := newGitRunner(t, dir)
	writeFile(t, dir, "a.txt", "one\ntwo\nthree\n")
	gr.run("add", "-A")
	gr.run("commit", "-qm", "base")
	gr.run("checkout", "-q", "-b", "feature")
	writeFile(t, dir, "a.txt", "one\ntwo changed\nthree\nfour\n")
	gr.run("commit", "-aqm", "work")
	writeFile(t, dir, "a.txt", "one\ntwo changed\nthree\nfour\nfive\n") // unstaged

	r := s.register(dir, "")

	var d diffView
	s.get(t, "/desk-api/code-view/roots/"+r.ID+"/diff?scope=main&path=a.txt", &d)
	if d.State != "" || d.Diff == nil || d.Diff.Added == 0 {
		t.Fatalf("main diff = %+v", d)
	}
	if d.Left.Label != "main" || d.Right.Label != "this branch" {
		t.Errorf("main diff sides = %+v %+v", d.Left, d.Right)
	}

	d = diffView{}
	s.get(t, "/desk-api/code-view/roots/"+r.ID+"/diff?scope=worktree&side=unstaged&path=a.txt", &d)
	if d.State != "" || d.Side != "unstaged" || d.Diff == nil {
		t.Fatalf("unstaged diff = %+v", d)
	}
	last := d.Diff.Hunks[len(d.Diff.Hunks)-1]
	if last.Lines[len(last.Lines)-1].Op != "+" {
		t.Errorf("unstaged diff should add a line: %+v", last)
	}
}

// The checkout's shared excludes (.git/info/exclude) are honored by the sterile view: an
// excluded untracked file is left out of both status and filename search, as native git does.
func TestInfoExcludeHonored(t *testing.T) {
	s := newServer(t)
	dir := filepath.Join(s.base, "excl")
	gr := newGitRunner(t, dir)
	writeFile(t, dir, "a.txt", "a\n")
	gr.run("add", "-A")
	gr.run("commit", "-qm", "base")
	writeFile(t, dir, ".git/info/exclude", "local-notes/\n")
	writeFile(t, dir, "local-notes/private-note.txt", "secret\n")
	writeFile(t, dir, "shown.txt", "visible\n")

	r := s.register(dir, "")
	var v changesView
	s.get(t, "/desk-api/code-view/roots/"+r.ID+"/changes?scope=worktree", &v)
	if _, ok := changeByPath(v.Changes, "local-notes/private-note.txt"); ok {
		t.Error("an info/exclude'd file was listed as a change")
	}
	if _, ok := changeByPath(v.Changes, "shown.txt"); !ok {
		t.Error("a normal untracked file should still show")
	}
	var f findView
	s.get(t, "/desk-api/code-view/roots/"+r.ID+"/find?q=note&scope=all", &f)
	for _, x := range f.Results {
		if strings.Contains(x.Path, "local-notes/") {
			t.Errorf("an info/exclude'd file was found by search: %s", x.Path)
		}
	}
}

// Commits ahead of main whose tree equals main's (a change and its revert) are reported as
// "same-tree", not "clean".
func TestComparedWithMainSameTree(t *testing.T) {
	s := newServer(t)
	dir := filepath.Join(s.base, "sametree")
	gr := newGitRunner(t, dir)
	writeFile(t, dir, "a.txt", "one\n")
	gr.run("add", "-A")
	gr.run("commit", "-qm", "base")
	gr.run("checkout", "-q", "-b", "feature")
	writeFile(t, dir, "a.txt", "one\ntwo\n")
	gr.run("commit", "-aqm", "change")
	writeFile(t, dir, "a.txt", "one\n")
	gr.run("commit", "-aqm", "revert")

	r := s.register(dir, "")
	var v changesView
	s.get(t, "/desk-api/code-view/roots/"+r.ID+"/changes?scope=main", &v)
	if v.State != "same-tree" || v.Ahead != 2 || len(v.Changes) != 0 {
		t.Fatalf("same-tree = %+v", v)
	}
}

func TestFindFilesGitAndPlain(t *testing.T) {
	s := newServer(t)
	dir := filepath.Join(s.base, "searchable")
	gr := newGitRunner(t, dir)
	writeFile(t, dir, "src/main.go", "package main\n")
	writeFile(t, dir, "src/util/helper.go", "package util\n")
	writeFile(t, dir, "README.md", "# hi\n")
	writeFile(t, dir, "ignored.log", "noise\n")
	writeFile(t, dir, ".gitignore", "*.log\n")
	gr.run("add", "src", "README.md", ".gitignore")
	gr.run("commit", "-qm", "base")
	writeFile(t, dir, "untracked.go", "package x\n")

	r := s.register(dir, "")
	var f findView
	s.get(t, "/desk-api/code-view/roots/"+r.ID+"/find?q=helper&scope=all", &f)
	if !f.Git || len(f.Results) == 0 || f.Results[0].Path != "src/util/helper.go" {
		t.Fatalf("find helper = %+v", f)
	}
	s.get(t, "/desk-api/code-view/roots/"+r.ID+"/find?q=.go&scope=all", &f)
	paths := map[string]bool{}
	for _, x := range f.Results {
		paths[x.Path] = true
	}
	if !paths["src/main.go"] || !paths["untracked.go"] {
		t.Errorf("tracked and untracked .go should be found: %+v", f.Results)
	}
	if paths["ignored.log"] {
		t.Error("an ignored file was listed")
	}

	// A plain directory root (no Git) still supports filename search.
	plain := filepath.Join(s.base, "plain")
	writeFile(t, plain, "notes/todo.md", "x\n")
	writeFile(t, plain, "readme.txt", "y\n")
	pr := s.register(plain, "")
	s.get(t, "/desk-api/code-view/roots/"+pr.ID+"/find?q=todo&scope=all", &f)
	if f.Git || len(f.Results) != 1 || f.Results[0].Path != "notes/todo.md" {
		t.Fatalf("plain find = %+v", f)
	}
}
