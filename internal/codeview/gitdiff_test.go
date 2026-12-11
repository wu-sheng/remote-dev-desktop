package codeview

import (
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

func diffURL(id, scope, side, path string) string {
	u := "/desk-api/code-view/roots/" + id + "/diff?scope=" + scope + "&path=" + url.QueryEscape(path)
	if side != "" {
		u += "&side=" + side
	}
	return u
}

// A pure staged rename (a file moved, its content unchanged, with a space in the name) must be
// reported as a rename, not as a whole-file addition.
func TestDiffPureStagedRename(t *testing.T) {
	s := newServer(t)
	dir := filepath.Join(s.base, "rename")
	gr := newGitRunner(t, dir)
	writeFile(t, dir, "docs/old name.txt", "line one\nline two\nline three\n")
	gr.run("add", "-A")
	gr.run("commit", "-qm", "base")
	gr.run("mv", "docs/old name.txt", "docs/new name.txt")

	r := s.register(dir, "")
	var d diffView
	s.get(t, diffURL(r.ID, "worktree", "staged", "docs/new name.txt"), &d)
	if d.State != "renamed" {
		t.Fatalf("pure rename state = %q (%+v)", d.State, d)
	}
	if d.Orig != "docs/old name.txt" {
		t.Errorf("orig = %q", d.Orig)
	}
	if d.Diff != nil && (d.Diff.Added > 0 || d.Diff.Removed > 0) {
		t.Errorf("a pure rename must not add or remove lines: %+v", d.Diff)
	}
}

// A staged rename with one edited line shows a narrow hunk, still marked a rename.
func TestDiffStagedRenameWithEdit(t *testing.T) {
	s := newServer(t)
	dir := filepath.Join(s.base, "rename-edit")
	gr := newGitRunner(t, dir)
	writeFile(t, dir, "a.txt", "one\ntwo\nthree\nfour\nfive\n")
	gr.run("add", "-A")
	gr.run("commit", "-qm", "base")
	gr.run("mv", "a.txt", "b.txt")
	writeFile(t, dir, "b.txt", "one\nTWO\nthree\nfour\nfive\n")
	gr.run("add", "b.txt")

	r := s.register(dir, "")
	var d diffView
	s.get(t, diffURL(r.ID, "worktree", "staged", "b.txt"), &d)
	if d.Status != "renamed" || d.Orig != "a.txt" {
		t.Fatalf("rename+edit = %+v", d)
	}
	if d.State == "renamed" || d.State == "copied" {
		t.Errorf("an edited rename must not claim no content change: state=%q", d.State)
	}
	if d.Diff == nil || d.Diff.Added != 1 || d.Diff.Removed != 1 || len(d.Diff.Hunks) != 1 {
		t.Fatalf("rename+edit should be one narrow hunk: %+v", d.Diff)
	}
}

// A committed rename with one edit, compared with main, is a narrow rename diff.
func TestDiffComparedWithMainRenameWithEdit(t *testing.T) {
	s := newServer(t)
	dir := filepath.Join(s.base, "main-rename")
	gr := newGitRunner(t, dir)
	writeFile(t, dir, "a.txt", "one\ntwo\nthree\nfour\nfive\n")
	gr.run("add", "-A")
	gr.run("commit", "-qm", "base")
	gr.run("checkout", "-q", "-b", "feature")
	gr.run("mv", "a.txt", "b.txt")
	writeFile(t, dir, "b.txt", "one\ntwo\nTHREE\nfour\nfive\n")
	gr.run("add", "-A")
	gr.run("commit", "-qm", "rename+edit")

	r := s.register(dir, "")
	var cv changesView
	s.get(t, "/desk-api/code-view/roots/"+r.ID+"/changes?scope=main", &cv)
	if c, ok := changeByPath(cv.Changes, "b.txt"); !ok || c.Status != "renamed" || c.Orig != "a.txt" {
		t.Fatalf("compare rename = %+v", cv.Changes)
	}
	var d diffView
	s.get(t, diffURL(r.ID, "main", "", "b.txt"), &d)
	if d.Status != "renamed" || d.Orig != "a.txt" {
		t.Fatalf("compare rename diff = %+v", d)
	}
	if d.State == "renamed" || d.State == "copied" {
		t.Errorf("an edited rename must show its hunks, not a no-content state: %q", d.State)
	}
	if d.Diff == nil || d.Diff.Added != 1 || d.Diff.Removed != 1 {
		t.Fatalf("compare rename+edit should be narrow: %+v", d.Diff)
	}
}

// A one-line edit in a 3601-line file must be shown as a single small hunk, not a whole-file
// replacement.
func TestDiffNarrowHunkInLargeFile(t *testing.T) {
	s := newServer(t)
	dir := filepath.Join(s.base, "largefile")
	gr := newGitRunner(t, dir)
	var sb strings.Builder
	for i := 1; i <= 3601; i++ {
		sb.WriteString("line ")
		sb.WriteString(itoaSimple(i))
		sb.WriteByte('\n')
	}
	writeFile(t, dir, "big.txt", sb.String())
	gr.run("add", "-A")
	gr.run("commit", "-qm", "base")
	gr.run("checkout", "-q", "-b", "feature")
	// Change exactly one line in the middle.
	changed := strings.Replace(sb.String(), "line 1800\n", "line 1800 CHANGED\n", 1)
	writeFile(t, dir, "big.txt", changed)
	gr.run("commit", "-aqm", "one line")

	r := s.register(dir, "")
	var d diffView
	s.get(t, diffURL(r.ID, "main", "", "big.txt"), &d)
	if d.State != "" || d.Diff == nil {
		t.Fatalf("large diff = %+v", d)
	}
	if d.Diff.Added != 1 || d.Diff.Removed != 1 {
		t.Fatalf("one line changed, got +%d -%d", d.Diff.Added, d.Diff.Removed)
	}
	if len(d.Diff.Hunks) != 1 {
		t.Fatalf("expected one hunk, got %d", len(d.Diff.Hunks))
	}
	// The hunk is a handful of lines (context around one change), not the whole file.
	if n := len(d.Diff.Hunks[0].Lines); n > 2*diffContextLines+2 {
		t.Errorf("hunk is not narrow: %d lines", n)
	}
	if d.Diff.Hunks[0].Lines[0].Old < 1795 {
		t.Errorf("hunk should start near line 1800, got old=%d", d.Diff.Hunks[0].Lines[0].Old)
	}
}

// A changed file whose last line has no trailing newline is diffed accurately: the affected
// line is marked, and no phantom blank line appears.
func TestDiffMissingFinalNewline(t *testing.T) {
	s := newServer(t)
	dir := filepath.Join(s.base, "nonl")
	gr := newGitRunner(t, dir)
	writeFile(t, dir, "a.txt", "one\ntwo") // no trailing newline
	gr.run("add", "-A")
	gr.run("commit", "-qm", "base")
	writeFile(t, dir, "a.txt", "one\nTWO") // still no trailing newline

	r := s.register(dir, "")
	var d diffView
	s.get(t, diffURL(r.ID, "worktree", "unstaged", "a.txt"), &d)
	if d.Diff == nil || d.Diff.Added != 1 || d.Diff.Removed != 1 {
		t.Fatalf("no-newline diff = %+v", d.Diff)
	}
	var sawNoNL bool
	for _, h := range d.Diff.Hunks {
		for _, l := range h.Lines {
			if l.NoNL {
				sawNoNL = true
			}
			if l.Text == "" {
				t.Errorf("phantom blank line in hunk: %+v", h.Lines)
			}
		}
	}
	if !sawNoNL {
		t.Error("the missing final newline was not marked")
	}
}

func itoaSimple(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}
