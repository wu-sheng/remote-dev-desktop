package codeview

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// openTest registers dir and opens it as the view does.
func openTest(t *testing.T, e *env, dir string) (rootEntry, *os.Root) {
	t.Helper()
	r := e.register(dir, "")
	root, err := openRoot(r)
	must(t, err)
	t.Cleanup(func() { root.Close() })
	return r, root
}

func names(v *dirView) []string {
	var out []string
	for _, e := range v.Entries {
		out = append(out, e.Name+":"+e.Type+e.Target)
	}
	return out
}

func TestListDirSortsAndHidesGit(t *testing.T) {
	e := newEnv(t)
	dir := gitRepo(t, filepath.Join(e.base, "repo"), "main")
	write(t, dir, "b.go", "package b\n")
	write(t, dir, "A.md", "# A\n")
	write(t, dir, "src/x.go", "package x\n")
	write(t, dir, ".github/workflows/ci.yml", "on: push\n")
	write(t, dir, "untracked-new.txt", "new\n")
	r, root := openTest(t, e, dir)
	v, err := listDir(root, r.Path, ".")
	must(t, err)
	if got := strings.Join(names(v), " "); got != ".github:dir src:dir A.md:file b.go:file untracked-new.txt:file" {
		t.Fatalf("entries = %s", got)
	}
	if v.Entries[3].Size != int64(len("package b\n")) {
		t.Errorf("size = %d", v.Entries[3].Size)
	}
	for _, p := range []string{".git", ".git/config", "src/../.git/config", ".GIT/config", "src/.git"} {
		c, err := cleanRel(p)
		if err == nil {
			_, err = readFile(root, r.Path, c)
		}
		if err == nil {
			t.Errorf("%s readable", p)
		}
	}
}

func TestPathsCannotLeaveTheRoot(t *testing.T) {
	e := newEnv(t)
	outside := filepath.Join(e.base, "outside")
	write(t, outside, "secret.txt", "secret\n")
	dir := filepath.Join(e.base, "proj")
	write(t, dir, "in.txt", "inside\n")
	write(t, dir, "sub/deep.txt", "deep\n")
	must(t, os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(dir, "abs-link")))
	must(t, os.Symlink("../outside/secret.txt", filepath.Join(dir, "rel-link")))
	must(t, os.Symlink("../outside", filepath.Join(dir, "dir-link")))
	must(t, os.Symlink("sub/deep.txt", filepath.Join(dir, "ok-link")))
	must(t, os.Symlink("sub", filepath.Join(dir, "ok-dir")))
	must(t, os.Symlink("nowhere", filepath.Join(dir, "broken")))
	r, root := openTest(t, e, dir)

	for _, p := range []string{"../outside/secret.txt", "/etc/passwd", "abs-link", "rel-link", "dir-link/secret.txt", "sub/../../outside/secret.txt"} {
		c, err := cleanRel(p)
		if err == nil {
			var v *fileView
			v, err = readFile(root, r.Path, c)
			if err == nil {
				t.Errorf("%s read outside the root: %q", p, v.Text)
			}
		}
	}
	if _, err := listDir(root, r.Path, "dir-link"); err == nil {
		t.Error("listed a directory outside the root")
	}
	v, err := readFile(root, r.Path, "ok-link")
	if err != nil || v.Text != "deep\n" {
		t.Errorf("a link inside the root: %+v, %v", v, err)
	}
	if d, err := listDir(root, r.Path, "ok-dir"); err != nil || len(d.Entries) != 1 {
		t.Errorf("a directory link inside the root: %+v, %v", d, err)
	}
	d, err := listDir(root, r.Path, ".")
	must(t, err)
	got := strings.Join(names(d), " ")
	for _, want := range []string{"abs-link:linkoutside", "rel-link:linkoutside", "dir-link:linkoutside", "ok-link:linkfile",
		"ok-dir:linkdir", "broken:linkbroken"} {
		if !strings.Contains(got, want) {
			t.Errorf("listing %s lacks %s", got, want)
		}
	}
}

// A symlink that stays inside the root but leads into .git is refused too.
func TestLinksIntoGitAreRefused(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the opened-path check is Linux only")
	}
	e := newEnv(t)
	dir := gitRepo(t, filepath.Join(e.base, "repo"), "main")
	must(t, os.Symlink(".git", filepath.Join(dir, "g")))
	must(t, os.Symlink(".git/config", filepath.Join(dir, "cfg")))
	r, root := openTest(t, e, dir)
	if v, err := readFile(root, r.Path, "cfg"); err == nil {
		t.Errorf("read .git/config through a link: %q", v.Text)
	}
	if _, err := readFile(root, r.Path, "g/config"); err == nil {
		t.Error("read through a link to .git")
	}
	if _, err := listDir(root, r.Path, "g"); err == nil {
		t.Error("listed .git through a link")
	}
}

func TestSpecialFilesAreNotOpened(t *testing.T) {
	e := newEnv(t)
	dir := filepath.Join(e.base, "proj")
	write(t, dir, "a.txt", "a\n")
	fifo := filepath.Join(dir, "pipe")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skip("no FIFOs here:", err)
	}
	must(t, os.Symlink("pipe", filepath.Join(dir, "pipe-link")))
	r, root := openTest(t, e, dir)
	done := make(chan error, 3)
	go func() {
		_, err := readFile(root, r.Path, "pipe")
		done <- err
		_, err = readFile(root, r.Path, "pipe-link")
		done <- err
		_, err = listDir(root, r.Path, "pipe")
		done <- err
	}()
	for i := 0; i < 3; i++ {
		select {
		case err := <-done:
			if err == nil {
				t.Error("a FIFO was read")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("reading a FIFO blocked")
		}
	}
	d, err := listDir(root, r.Path, ".")
	must(t, err)
	if got := strings.Join(names(d), " "); !strings.Contains(got, "pipe:other") || !strings.Contains(got, "pipe-link:linkother") {
		t.Errorf("listing = %s", got)
	}
	// The open itself never waits: O_NONBLOCK even if a swap slips past the Stat.
	f, err := root.OpenFile("pipe", openFileFlags, 0)
	if err != nil {
		t.Fatalf("non-blocking open: %v", err)
	}
	f.Close()
}

func TestReadsAreBounded(t *testing.T) {
	e := newEnv(t)
	dir := filepath.Join(e.base, "proj")
	line := strings.Repeat("x", 99) + "\n"
	write(t, dir, "big.txt", strings.Repeat(line, maxFileBytes/100+50))
	write(t, dir, "bin.dat", "PK\x03\x04\x00\x00binary")
	write(t, dir, "mid.go", "package main\n"+strings.Repeat("// "+strings.Repeat("y", 1000)+"\n", maxHighlightBytes/1000+1))
	for i := 0; i < maxDirEntries+5; i++ {
		write(t, dir, fmt.Sprintf("many/f%05d", i), "")
	}
	r, root := openTest(t, e, dir)
	v, err := readFile(root, r.Path, "big.txt")
	must(t, err)
	if !v.Truncated || len(v.Text) > maxFileBytes || !strings.HasSuffix(v.Text, "\n") || v.Size <= maxFileBytes {
		t.Errorf("big file: truncated=%v len=%d size=%d", v.Truncated, len(v.Text), v.Size)
	}
	if v.Lines != len(v.Text)/100 {
		t.Errorf("lines = %d", v.Lines)
	}
	b, err := readFile(root, r.Path, "bin.dat")
	if err != nil || !b.Binary || b.Text != "" {
		t.Errorf("binary: %+v %v", b, err)
	}
	m, err := readFile(root, r.Path, "mid.go")
	if err != nil || m.Plain == "" || len(m.Tokens) != 0 || m.Lang != "Go" {
		t.Errorf("large source: plain=%q tokens=%d lang=%q %v", m.Plain, len(m.Tokens), m.Lang, err)
	}
	d, err := listDir(root, r.Path, "many")
	if err != nil || !d.Truncated || len(d.Entries) != maxDirEntries {
		t.Errorf("big directory: %d entries, truncated=%v, %v", len(d.Entries), d.Truncated, err)
	}
	if _, err := readFile(root, r.Path, "many"); !errors.Is(err, errIsDir) {
		t.Errorf("a directory as a file: %v", err)
	}
	if _, err := listDir(root, r.Path, "big.txt"); !errors.Is(err, errNotDir) {
		t.Errorf("a file as a directory: %v", err)
	}
}

func TestCleanRel(t *testing.T) {
	for in, want := range map[string]string{"": ".", ".": ".", "a/b/": "a/b", "a//b": "a/b", "a/./b": "a/b", "a/b/../c": "a/c"} {
		if got, err := cleanRel(in); err != nil || got != want {
			t.Errorf("cleanRel(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"/a", "..", "../a", "a/../../b", "a\x00b", strings.Repeat("a/", 3000)} {
		if got, err := cleanRel(in); err == nil {
			t.Errorf("cleanRel(%q) = %q, want an error", in, got)
		}
	}
}

func TestFileHandlesAreReleased(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("counts /proc/self/fd")
	}
	e := newEnv(t)
	dir := filepath.Join(e.base, "proj")
	write(t, dir, "a.go", "package a\n")
	write(t, dir, "sub/b.go", "package b\n")
	r := e.register(dir, "")
	count := func() int { fds, _ := os.ReadDir("/proc/self/fd"); return len(fds) }
	before := count()
	for i := 0; i < 50; i++ {
		root, err := openRoot(r)
		must(t, err)
		if _, err := listDir(root, r.Path, "sub"); err != nil {
			t.Fatal(err)
		}
		if _, err := readFile(root, r.Path, "a.go"); err != nil {
			t.Fatal(err)
		}
		root.Close()
	}
	if after := count(); after > before+2 {
		t.Fatalf("open files grew from %d to %d", before, after)
	}
}
