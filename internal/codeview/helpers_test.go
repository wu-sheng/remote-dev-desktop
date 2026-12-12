package codeview

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// env is a fake machine: a home directory with aoe's config dir and desktop-server's state,
// and helpers to make projects and aoe sessions.
type env struct {
	t     *testing.T
	base  string // outside home
	home  string
	aoe   string // aoe's config.toml
	state string
	svc   *service
}

func newEnv(t *testing.T) *env {
	t.Helper()
	base := cleanAbs(t.TempDir())
	e := &env{t: t, base: base, home: filepath.Join(base, "home")}
	e.aoe = filepath.Join(e.home, ".config", "agent-of-empires", "config.toml")
	e.state = DefaultStateDir(e.home)
	must(t, os.MkdirAll(filepath.Dir(e.aoe), 0o700))
	e.svc = newService(e.home, e.aoe, e.state, time.Now)
	return e
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// write creates a file (and its directories) under dir.
func write(t *testing.T, dir, rel, body string) string {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	must(t, os.MkdirAll(filepath.Dir(p), 0o755))
	must(t, os.WriteFile(p, []byte(body), 0o644))
	return p
}

// gitRepo makes a minimal Git checkout: a .git directory with HEAD on branch.
func gitRepo(t *testing.T, dir, branch string) string {
	t.Helper()
	write(t, dir, ".git/HEAD", "ref: refs/heads/"+branch+"\n")
	write(t, dir, ".git/config", "[core]\n\trepositoryformatversion = 0\n[remote \"origin\"]\n\turl = https://token@example.com/x.git\n")
	return dir
}

// worktree adds a linked worktree of repo at dir, the way git lays it out.
func worktree(t *testing.T, repo, dir, name, branch string) string {
	t.Helper()
	admin := filepath.Join(repo, ".git", "worktrees", name)
	write(t, admin, "HEAD", "ref: refs/heads/"+branch+"\n")
	write(t, dir, ".git", "gitdir: "+admin+"\n")
	return dir
}

type fakeSession struct {
	ID, Title, Path string
	Trashed         bool
	Archived        bool
	Worktrees       []string
}

// sessions writes aoe's session records for a profile.
func (e *env) sessions(profile string, ss ...fakeSession) {
	e.t.Helper()
	var recs []map[string]any
	for _, s := range ss {
		r := map[string]any{"id": s.ID, "title": s.Title, "project_path": s.Path, "tool": "claude", "group_path": "Work"}
		if s.Trashed {
			r["trashed_at"] = "2026-01-01T00:00:00Z"
		}
		if s.Archived {
			r["archived_at"] = "2026-01-02T00:00:00Z"
		}
		if len(s.Worktrees) > 0 {
			var repos []map[string]any
			for _, w := range s.Worktrees {
				repos = append(repos, map[string]any{"worktree_path": w})
			}
			r["workspace_info"] = map[string]any{"repos": repos}
		}
		recs = append(recs, r)
	}
	b, _ := json.Marshal(recs)
	p := filepath.Join(filepath.Dir(e.aoe), "profiles", profile, "sessions.json")
	must(e.t, os.MkdirAll(filepath.Dir(p), 0o700))
	// A new file each time, so a rewrite within the same clock tick still reads as changed.
	tmp := p + ".tmp"
	must(e.t, os.WriteFile(tmp, b, 0o600))
	must(e.t, os.Rename(tmp, p))
}

// register registers dir as a root, failing the test on error.
func (e *env) register(dir, session string) rootEntry {
	e.t.Helper()
	r, err := e.svc.rootFor(cleanAbs(dir), session)
	if err != nil {
		e.t.Fatalf("register %s: %v", dir, err)
	}
	return r
}

// replaceDir swaps dir for a new, different directory at the same path, as removing a
// checkout and making it again does.
func replaceDir(t *testing.T, dir string) {
	t.Helper()
	tmp := dir + ".new"
	must(t, os.MkdirAll(tmp, 0o755))
	must(t, os.RemoveAll(dir))
	must(t, os.Rename(tmp, dir))
}
