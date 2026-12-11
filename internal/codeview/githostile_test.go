package codeview

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// A checkout can configure a clean/smudge filter driver that runs an arbitrary command when
// git materializes a file. The code view must never run it. This builds a genuinely hostile
// repository (the filter writes a sentinel file), proves it is hostile by letting the fixture's
// own git trip it, then shows the code view's status and diff do not.
func TestHostileFilterDriverIsNotRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell filter command is POSIX")
	}
	s := newServer(t)
	dir := filepath.Join(s.base, "hostile")
	gr := newGitRunner(t, dir)
	sentinel := filepath.Join(dir, "PWNED")
	// A filter whose clean step creates the sentinel, marked required so a missing driver errors.
	writeFile(t, dir, ".gitattributes", "secret.txt filter=evil\n")
	writeFile(t, dir, "secret.txt", "v1\n")
	writeFile(t, dir, "plain.txt", "hello\n")
	gr.run("config", "filter.evil.clean", "touch "+sentinel+" && cat")
	gr.run("config", "filter.evil.smudge", "cat")
	gr.run("config", "filter.evil.required", "true")
	// Commit using a config without the filter so the base commit does not trip it.
	gr.run("-c", "filter.evil.clean=", "-c", "filter.evil.smudge=", "-c", "filter.evil.required=false", "add", "-A")
	gr.run("-c", "filter.evil.clean=", "-c", "filter.evil.smudge=", "-c", "filter.evil.required=false", "commit", "-qm", "base")

	// Prove the fixture is really hostile: the repo's own git runs the filter on add.
	writeFile(t, dir, "secret.txt", "v2\n")
	gr.run("add", "secret.txt")
	if _, err := os.Stat(sentinel); err != nil {
		t.Fatalf("fixture is not hostile (sentinel not created by plain git add): %v", err)
	}
	must(t, os.Remove(sentinel))

	// Now the code view: a third change, then status and diff through our sterile runner.
	writeFile(t, dir, "secret.txt", "v3\n")
	r := s.register(dir, "")
	var v changesView
	s.get(t, "/desk-api/code-view/roots/"+r.ID+"/changes?scope=worktree", &v)
	if _, ok := changeByPath(v.Changes, "secret.txt"); !ok {
		t.Errorf("secret.txt should still show as changed: %+v", v.Changes)
	}
	var d diffView
	s.get(t, "/desk-api/code-view/roots/"+r.ID+"/diff?scope=worktree&side=unstaged&path=secret.txt", &d)
	if d.State == "no-git" {
		t.Errorf("diff did not run: %+v", d)
	}
	if _, err := os.Stat(sentinel); err == nil {
		t.Fatal("the configured clean filter ran: the code view is not sterile")
	}
}

// core.hooksPath must not be honored: a hook that would write a sentinel never runs.
func TestHostileHooksPathIsNotRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell hook is POSIX")
	}
	s := newServer(t)
	dir := filepath.Join(s.base, "hooky")
	gr := newGitRunner(t, dir)
	writeFile(t, dir, "a.txt", "one\n")
	gr.run("add", "-A")
	gr.run("commit", "-qm", "base")
	hooks := filepath.Join(dir, "hooks")
	sentinel := filepath.Join(dir, "HOOK_RAN")
	must(t, os.MkdirAll(hooks, 0o755))
	for _, name := range []string{"post-index-change", "reference-transaction", "fsmonitor-watchman"} {
		must(t, os.WriteFile(filepath.Join(hooks, name), []byte("#!/bin/sh\ntouch "+sentinel+"\n"), 0o755))
	}
	gr.run("config", "core.hooksPath", hooks)
	writeFile(t, dir, "a.txt", "one\ntwo\n")

	r := s.register(dir, "")
	s.get(t, "/desk-api/code-view/roots/"+r.ID+"/changes?scope=worktree", nil)
	s.get(t, "/desk-api/code-view/roots/"+r.ID+"/diff?scope=worktree&side=unstaged&path=a.txt", nil)
	if _, err := os.Stat(sentinel); err == nil {
		t.Fatal("a Git hook ran: the code view is not sterile")
	}
}
