package codeview

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
)

func TestRootIDsAreOpaqueAndStableAcrossRestarts(t *testing.T) {
	e := newEnv(t)
	proj := gitRepo(t, filepath.Join(e.home, "work", "secret-project-name"), "main")
	a := e.register(proj, "")
	if !validID(a.ID) {
		t.Fatalf("id %q is not a 16-character base32 id", a.ID)
	}
	if b := e.register(proj, ""); b.ID != a.ID {
		t.Fatalf("same directory, new id: %s then %s", a.ID, b.ID)
	}
	// A new server (or an MCP process) reading the same state directory sees the same id.
	again := newService(e.home, e.aoe, e.state, time.Now)
	if b, err := again.rootFor(proj, ""); err != nil || b.ID != a.ID {
		t.Fatalf("after a restart: %v, %v (want %s)", b.ID, err, a.ID)
	}
	if got, ok, _ := again.reg.lookup(a.ID); !ok || got.Path != proj {
		t.Fatalf("lookup after restart = %+v, %v", got, ok)
	}
	// The registry is private.
	for _, p := range []string{e.state, filepath.Join(e.state, registryName)} {
		fi, err := os.Stat(p)
		must(t, err)
		if fi.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s has mode %v", p, fi.Mode().Perm())
		}
	}
}

func TestTwoWorktreesAndNonGitProjectsHaveTheirOwnRoots(t *testing.T) {
	e := newEnv(t)
	main := gitRepo(t, filepath.Join(e.home, "work", "app"), "main")
	wt := worktree(t, main, filepath.Join(e.home, "work", "app-feature"), "app-feature", "feature")
	plain := filepath.Join(e.base, "notes")
	write(t, plain, "todo.txt", "x\n")
	a, b, c := e.register(main, ""), e.register(wt, ""), e.register(plain, "")
	if a.ID == b.ID || a.ID == c.ID || b.ID == c.ID {
		t.Fatalf("ids must differ: %s %s %s", a.ID, b.ID, c.ID)
	}
	if a.Git == nil || b.Git == nil || c.Git != nil {
		t.Fatalf("git identities: %v %v %v", a.Git, b.Git, c.Git)
	}
	if got := infoOf(b); got.Branch != "feature" || got.Name != "app-feature" {
		t.Errorf("worktree info = %+v", got)
	}
	if got := infoOf(a); got.Branch != "main" {
		t.Errorf("main info = %+v", got)
	}
}

func TestReplacedCheckoutGetsANewIDAndTheOldOneSaysSo(t *testing.T) {
	e := newEnv(t)
	dir := gitRepo(t, filepath.Join(e.home, "work", "svc"), "main")
	old := e.register(dir, "")
	r, err := openRoot(old)
	must(t, err)
	r.Close()

	replaceDir(t, dir)
	gitRepo(t, dir, "other")
	if _, err := openRoot(old); !errors.Is(err, errReplaced) {
		t.Fatalf("old id on a replaced checkout: %v, want errReplaced", err)
	}
	fresh := e.register(dir, "")
	if fresh.ID == old.ID {
		t.Fatal("a replaced checkout kept its old id")
	}
	stale, ok, _ := e.svc.reg.lookup(old.ID)
	if !ok || stale.Replaced == nil {
		t.Fatalf("old entry = %+v, %v: should be kept as replaced", stale, ok)
	}
	if _, err := openRoot(stale); !errors.Is(err, errReplaced) {
		t.Fatalf("old id: %v", err)
	}
	if r, err := openRoot(fresh); err != nil {
		t.Fatalf("new id: %v", err)
	} else {
		r.Close()
	}

	// The same directory with its repository replaced (rm -rf .git; git init) is replaced too.
	must(t, os.RemoveAll(filepath.Join(dir, ".git")))
	gitRepo(t, dir, "main")
	if _, err := openRoot(fresh); !errors.Is(err, errReplaced) {
		t.Fatalf("after the repository was replaced: %v", err)
	}

	// Removed for good.
	gone := e.register(dir, "")
	must(t, os.RemoveAll(dir))
	if _, err := openRoot(gone); !errors.Is(err, errGone) {
		t.Fatalf("removed directory: %v, want errGone", err)
	}
}

// ext4 hands a removed directory's inode to the next one created, so the birth time is
// what tells them apart.
func TestRecreatedDirectoryWithReusedInodeIsReplaced(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("birth times are read on Linux")
	}
	e := newEnv(t)
	dir := filepath.Join(e.base, "proj")
	must(t, os.Mkdir(dir, 0o755))
	old := e.register(dir, "")
	if old.Dir.Birth == 0 {
		t.Skip("this file system records no birth time")
	}
	must(t, os.Remove(dir))
	time.Sleep(30 * time.Millisecond) // past the kernel's coarse clock tick
	must(t, os.Mkdir(dir, 0o755))
	if _, err := openRoot(old); !errors.Is(err, errReplaced) {
		t.Fatalf("recreated directory: %v, want errReplaced", err)
	}
}

func TestRealGitWorktreeRemovedAndAddedAgain(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	e := newEnv(t)
	repo := filepath.Join(e.base, "repo")
	wt := filepath.Join(e.base, "repo-wt")
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command(git, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	must(t, os.MkdirAll(repo, 0o755))
	run(repo, "init", "-q", "-b", "main")
	write(t, repo, "a.txt", "a\n")
	run(repo, "add", "a.txt")
	run(repo, "commit", "-q", "-m", "a")
	run(repo, "worktree", "add", "-q", "-b", "feat", wt)
	r1, r2 := e.register(repo, ""), e.register(wt, "")
	if r1.ID == r2.ID || infoOf(r2).Branch != "feat" {
		t.Fatalf("main %s and worktree %s (%+v)", r1.ID, r2.ID, infoOf(r2))
	}
	write(t, wt, "new-file.txt", "not committed\n") // uncommitted work shows
	root, err := openRoot(r2)
	must(t, err)
	v, err := readFile(root, r2.Path, "new-file.txt")
	root.Close()
	if err != nil || v.Text != "not committed\n" {
		t.Fatalf("uncommitted file: %+v, %v", v, err)
	}

	run(repo, "worktree", "remove", "--force", wt)
	time.Sleep(30 * time.Millisecond)
	run(repo, "worktree", "add", "-q", wt, "feat")
	if _, err := openRoot(r2); !errors.Is(err, errReplaced) {
		t.Fatalf("worktree removed and added again: %v, want errReplaced", err)
	}
	if r3 := e.register(wt, ""); r3.ID == r2.ID {
		t.Fatal("re-added worktree kept the old id")
	}
	if root, err := openRoot(r1); err != nil {
		t.Fatalf("main checkout after its worktree changed: %v", err)
	} else {
		root.Close()
	}
}

func TestSessionSecondaryRootsFollowReplacement(t *testing.T) {
	e := newEnv(t)
	a := filepath.Join(e.base, "a")
	b := filepath.Join(e.base, "b")
	must(t, os.MkdirAll(a, 0o755))
	must(t, os.MkdirAll(b, 0o755))
	ra := e.register(a, "s1")
	e.register(b, "s1")
	e.register(a, "s1") // again: listed once
	got, err := e.svc.reg.secondary("s1")
	if err != nil || len(got) != 2 || got[0].ID != ra.ID {
		t.Fatalf("secondary = %+v, %v", got, err)
	}
	replaceDir(t, a)
	ra2 := e.register(a, "")
	got, _ = e.svc.reg.secondary("s1")
	if len(got) != 2 || got[0].ID != ra2.ID {
		t.Fatalf("after replacement the session should list the new root first: %+v", got)
	}
}

func TestConcurrentRegistrationsAgreeOnOneID(t *testing.T) {
	e := newEnv(t)
	dir := filepath.Join(e.base, "shared")
	must(t, os.MkdirAll(dir, 0o755))
	var wg sync.WaitGroup
	ids := make([]string, 16)
	for i := range ids {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			// Separate services, as separate processes would be.
			s := newService(e.home, e.aoe, e.state, time.Now)
			r, err := s.rootFor(dir, "")
			if err != nil {
				t.Error(err)
				return
			}
			ids[i] = r.ID
		}(i)
	}
	wg.Wait()
	for _, id := range ids {
		if id != ids[0] {
			t.Fatalf("ids differ: %v", ids)
		}
	}
	d, err := e.svc.reg.read()
	must(t, err)
	if len(d.Roots) != 1 {
		t.Fatalf("%d roots registered", len(d.Roots))
	}
}

func TestPolicyRefusesHomeSystemAndPrivateDirs(t *testing.T) {
	e := newEnv(t)
	for _, d := range []string{".ssh", ".config/agent-of-empires", ".local/state/desktop-server"} {
		must(t, os.MkdirAll(filepath.Join(e.home, d), 0o700))
	}
	for _, dir := range []string{"/", e.home, filepath.Dir(e.home), "/etc", "/proc/self",
		filepath.Join(e.home, ".ssh"), filepath.Join(e.home, ".config", "agent-of-empires"), e.state} {
		if err := e.svc.pol.allow(dir); err == nil {
			t.Errorf("%s allowed", dir)
		}
		if _, err := e.svc.rootFor(dir, ""); err == nil {
			t.Errorf("%s registered", dir)
		}
	}
	for _, dir := range []string{filepath.Join(e.home, "work", "x"), filepath.Join(e.home, ".cache", "aoe-worktrees", "x"), filepath.Join(e.base, "srv")} {
		if err := e.svc.pol.allow(dir); err != nil {
			t.Errorf("%s refused: %v", dir, err)
		}
	}
}

func TestRegistryPruning(t *testing.T) {
	d := &registryData{Sessions: map[string]sessionEntry{}}
	base := time.Now()
	for i := 0; i < maxRetired+10; i++ {
		at := base.Add(time.Duration(i) * time.Second)
		d.Roots = append(d.Roots, rootEntry{ID: newID(d), Path: "/x", Replaced: &at})
	}
	d.Roots = append(d.Roots, rootEntry{ID: newID(d), Path: "/x"})
	for i := 0; i < maxSessions+5; i++ {
		d.Sessions[string(rune('a'+i%26))+time.Duration(i).String()] = sessionEntry{Updated: base.Add(time.Duration(i) * time.Second)}
	}
	prune(d)
	if len(d.Roots) != maxRetired+1 || d.Roots[len(d.Roots)-1].Replaced != nil {
		t.Fatalf("roots after prune: %d", len(d.Roots))
	}
	if !d.Roots[0].Replaced.Equal(base.Add(10 * time.Second)) {
		t.Errorf("oldest replaced roots should go first; first kept %v", d.Roots[0].Replaced)
	}
	if len(d.Sessions) != maxSessions {
		t.Fatalf("sessions after prune: %d", len(d.Sessions))
	}
}
