package codeview

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// What the desktop's other features (Published Sites) need from the code view: AoE sessions as
// aoe's records name them, and the checkouts they work in, described the way File Workspaces
// shows them. Nothing here registers a root.

// Session is an AoE session found in aoe's records (trashed sessions never are).
type Session struct {
	ID       string
	Title    string
	Group    string // AoE's group path, "" when ungrouped
	Archived bool
}

// Checkout describes a directory a session works in: its Git working tree, the repository it
// belongs to and the branch checked out there.
type Checkout struct {
	Path     string // absolute, symlinks resolved
	Name     string // the directory's name
	Project  string // the repository's name (its main working tree's directory); without Git, Name
	Branch   string // the checked-out branch, or with Detached the short commit id
	Detached bool
	Git      bool
}

func sessionOf(s aoeSession) Session {
	return Session{ID: s.ID, Title: s.Title, Group: s.Group, Archived: s.Archived}
}

// Sessions looks up AoE sessions and describes checkouts, read-only.
type Sessions struct{ svc *service }

// NewSessions reads aoe's session records next to aoeConfig; home and stateDir keep the same
// directories out of reach as the code view does.
func NewSessions(home, aoeConfig, stateDir string) *Sessions {
	return &Sessions{svc: newService(home, aoeConfig, stateDir, nil)}
}

// Find looks up a session by id.
func (s *Sessions) Find(id string) (Session, bool) {
	sess, ok := s.svc.aoe.find(id)
	if !ok {
		return Session{}, false
	}
	return sessionOf(sess), true
}

// Describe describes the directory at dir; false when it is gone or not a directory.
func (s *Sessions) Describe(dir string) (Checkout, bool) {
	real, err := canonical(dir, "")
	if err != nil {
		return Checkout{}, false
	}
	return s.svc.describe(real)
}

// describe describes an absolute directory with no symlinks.
func (s *service) describe(dir string) (Checkout, bool) {
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return Checkout{}, false
	}
	c := Checkout{Path: dir, Name: filepath.Base(dir), Project: filepath.Base(dir)}
	if co, ok := s.checkoutOf(dir); ok {
		c.Git = true
		c.Project = projectName(co.common)
		c.Branch, c.Detached = gitHead(co.top)
	}
	return c, true
}

// projectName names a repository by its common Git directory: the directory holding .git, or
// a bare repository's own name without ".git".
func projectName(common string) string {
	if filepath.Base(common) == ".git" {
		return filepath.Base(filepath.Dir(common))
	}
	return strings.TrimSuffix(filepath.Base(common), ".git")
}

// sessionCheckout resolves root (absolute, or relative to cwd) to a checkout of the session:
// the Git working tree holding it, which must be one of the session's repositories (from its
// launch directory, workspace worktrees and linked roots, see sessionRepos), or, without Git,
// a directory inside the session's own directories or linked roots. So any worktree of the
// session's repositories counts, and nothing outside them.
func (s *service) sessionCheckout(sess aoeSession, root, cwd string) (Checkout, error) {
	root = strings.TrimSpace(root)
	if root == "" {
		return Checkout{}, errors.New("root is required: the worktree or project directory the app is served from")
	}
	dir, err := canonical(root, cwd)
	if err != nil {
		return Checkout{}, fmt.Errorf("root %q: no such directory", root)
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return Checkout{}, fmt.Errorf("root %q is not a directory", root)
	}
	if hasGitElement(dir) {
		return Checkout{}, fmt.Errorf("root %q is inside Git's own data, not a checkout", root)
	}
	if err := s.pol.allow(dir); err != nil {
		return Checkout{}, fmt.Errorf("root %q: %v", root, err)
	}
	more, err := s.reg.secondary(sess.ID)
	if err != nil {
		return Checkout{}, err
	}
	top := dir
	co, isGit := s.checkoutOf(dir)
	if isGit {
		top = co.top
	}
	ok := isGit && s.sessionRepos(sess, more)[co.common]
	if !ok {
		var own []string
		for _, p := range append([]string{sess.Path}, sess.Worktrees...) {
			if d, err := canonical(p, ""); err == nil {
				own = append(own, d)
			}
		}
		for _, e := range more {
			if r, err := openRoot(e); err == nil { // still the directory registered
				r.Close()
				own = append(own, e.Path)
			}
		}
		for _, d := range own {
			if s.pol.allow(d) == nil && within(top, d) {
				ok = true
				break
			}
		}
	}
	if !ok {
		return Checkout{}, fmt.Errorf("root %q is not a checkout of this AoE session: it must be a worktree of the "+
			"session's repositories or a directory inside its own (if it is the session's, link it with code_view_link first)", root)
	}
	c, found := s.describe(top)
	if !found {
		return Checkout{}, fmt.Errorf("root %q: no such directory", root)
	}
	return c, nil
}
