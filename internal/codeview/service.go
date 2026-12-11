package codeview

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// service is the code view's core, shared by the HTTP module and the MCP server: it maps
// aoe sessions and directories to registered roots.
type service struct {
	reg *registry
	aoe *aoeSessions
	acp *acpHistory // nil without an aoe config
	pol policy
}

func newService(home, aoeConfig, stateDir string, now func() time.Time) *service {
	if now == nil {
		now = time.Now
	}
	return &service{
		reg: newRegistry(stateDir, now),
		aoe: &aoeSessions{config: aoeConfig},
		acp: newACPHistory(aoeConfig),
		pol: policy{home: cleanAbs(home), state: cleanAbs(stateDir)},
	}
}

func cleanAbs(p string) string {
	if p == "" {
		return ""
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = real
	}
	if a, err := filepath.Abs(p); err == nil {
		return a
	}
	return filepath.Clean(p)
}

// DefaultStateDir is where desktop-server keeps the code view's roots for a home directory.
// It does not follow XDG_STATE_HOME: the server (a systemd service) and the MCP processes
// (started by agents, some with a trimmed environment) must agree on it.
func DefaultStateDir(home string) string {
	return filepath.Join(home, ".local", "state", "desktop-server")
}

// rootFor registers (or finds) the root for an absolute directory.
func (s *service) rootFor(dir, session string) (rootEntry, error) {
	if err := s.pol.allow(dir); err != nil {
		return rootEntry{}, err
	}
	pr, err := probeDir(dir)
	if err != nil {
		return rootEntry{}, err
	}
	return s.reg.register(pr, session)
}

type rootInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Path is the root's absolute directory, for the desktop's File Workspaces menu to show.
	// Only a session's root list carries it; the root call the code view page makes, and every
	// link, name the root by id alone.
	Path     string `json:"path,omitempty"`
	Branch   string `json:"branch,omitempty"`
	Detached bool   `json:"detached,omitempty"` // Branch is the short commit id of a detached HEAD
	Git      bool   `json:"git,omitempty"`
	Primary  bool   `json:"primary,omitempty"`
	Href     string `json:"href"`
}

func infoOf(e rootEntry) rootInfo {
	head, detached := gitHead(e.Path)
	return rootInfo{ID: e.ID, Name: filepath.Base(e.Path), Branch: head, Detached: detached, Git: e.Git != nil, Href: "/code-view/" + e.ID}
}

// sessionInfoOf is a root as a session's root list shows it: with its directory.
func sessionInfoOf(e rootEntry) rootInfo {
	info := infoOf(e)
	info.Path = e.Path
	return info
}

type sessionView struct {
	Session string     `json:"session"`
	Title   string     `json:"title"`
	Roots   []rootInfo `json:"roots"`
	Note    string     `json:"note,omitempty"` // why the session's own directory is not among them
}

var errNoSession = errors.New("no such aoe session")

// unavailable says why a session directory has no root.
func unavailable(err error, several bool) string {
	which := "The session's directory"
	if several {
		which = "A session directory"
	}
	var na errNotAllowed
	switch {
	case errors.As(err, &na):
		return which + " is not shown: " + na.why + "."
	case errors.Is(err, os.ErrNotExist):
		return which + " no longer exists."
	}
	return which + " cannot be shown."
}

// sessionRoots lists the checkouts an aoe session works in, each with its directory, which the
// desktop's File Workspaces menu shows:
//
//  1. the worktrees of an AoE multi-repo workspace, in AoE's order, the first primary;
//  2. the Git working trees its tool calls read, edited or ran in (see acp.go), the most
//     recently used first, those of the session's repositories only;
//  3. its launch directory, unless the session has workspace worktrees, or the whole history
//     was read and shows it working elsewhere only: a launch directory the session used is
//     listed in 2, and one with no history to go by is the fallback;
//  4. the roots linked for it with code_view_link, those still in place.
//
// The first of 1 to 3 is primary. Every root is registered if new, so its id stays the same.
func (s *service) sessionRoots(ctx context.Context, id string) (*sessionView, error) {
	sess, ok := s.aoe.find(id)
	if !ok {
		return nil, errNoSession
	}
	more, err := s.reg.secondary(sess.ID)
	if err != nil {
		return nil, err
	}
	v := &sessionView{Session: sess.ID, Title: sess.Title, Roots: []rootInfo{}}
	seen := map[string]bool{}
	add := func(e rootEntry, own bool) {
		if seen[e.ID] {
			return
		}
		seen[e.ID] = true
		info := sessionInfoOf(e)
		info.Primary = own && len(v.Roots) == 0
		v.Roots = append(v.Roots, info)
	}
	// AoE puts a multi-repo agent in a parent workspace directory. Its repo records name the
	// actual checkouts, which can have different branches.
	for _, path := range sess.Worktrees {
		if e, err := s.sessionDir(path); err != nil {
			v.Note = unavailable(err, len(sess.Worktrees) > 1)
		} else {
			add(e, true)
		}
	}
	uses, complete := []acpUse(nil), false
	repos := s.sessionRepos(sess, more)
	if len(repos) > 0 { // otherwise no checkout could count: the history is not read
		uses, complete = s.acp.uses(ctx, sess.ID)
	}
	used := s.usedCheckouts(uses, repos)
	for _, top := range used {
		if e, err := s.rootFor(top, ""); err == nil {
			add(e, true)
		}
	}
	if len(sess.Worktrees) == 0 && (len(used) == 0 || !complete) {
		if e, err := s.sessionDir(sess.Path); err != nil {
			v.Note = unavailable(err, false)
		} else {
			add(e, true)
		}
	}
	for _, e := range more {
		if r, err := openRoot(e); err == nil { // not removed or replaced since
			r.Close()
			add(e, false)
		}
	}
	return v, nil
}

// sessionDir registers (or finds) the root for a directory from an aoe session record.
func (s *service) sessionDir(path string) (rootEntry, error) {
	dir, err := canonical(path, "")
	if err != nil {
		return rootEntry{}, err
	}
	return s.rootFor(dir, "")
}

// sessionRepos are the repositories (common Git directories) of an aoe session's directories
// and of the roots linked for it: the only ones whose working trees its tool calls can add. A
// linked root counts only while it is still the directory that was registered.
func (s *service) sessionRepos(sess aoeSession, more []rootEntry) map[string]bool {
	repos := map[string]bool{}
	var dirs []string
	for _, p := range append([]string{sess.Path}, sess.Worktrees...) {
		if dir, err := canonical(p, ""); err == nil {
			dirs = append(dirs, dir)
		}
	}
	for _, e := range more {
		if r, err := openRoot(e); err == nil {
			r.Close()
			dirs = append(dirs, e.Path)
		}
	}
	for _, dir := range dirs {
		if c, ok := s.checkoutOf(dir); ok {
			repos[c.common] = true
		}
	}
	return repos
}

// linkTarget is what code_view_link resolved: a root, and a file or directory in it.
type linkTarget struct {
	root rootEntry
	rel  string // slash-separated, "" for the root itself
	line int
}

// resolveLink turns an agent's (root, file, line) into a registered root and a checked path.
// root is a directory (absolute, or relative to cwd) or a root id; a directory inside a
// working tree resolves to the working tree, so each worktree keeps one id. file is relative
// to the directory given as root, or absolute. With an aoe session, a root other than the
// session's own directory is registered as one of the session's secondary roots.
func (s *service) resolveLink(rootArg, fileArg string, line int, cwd, session string) (*linkTarget, error) {
	rootArg = strings.TrimSpace(rootArg)
	if rootArg == "" {
		return nil, errors.New("root is required: the worktree or project directory")
	}
	if line < 0 || line > 10_000_000 {
		return nil, errors.New("line must be a positive line number")
	}
	own := map[string]bool{} // the session's own directories: listed with it already
	if session != "" {
		if sess, ok := s.aoe.find(session); ok {
			for _, p := range append([]string{sess.Path}, sess.Worktrees...) {
				if d, err := canonical(p, ""); err == nil {
					own[d] = true
				}
			}
		} else {
			session = "" // not an aoe session this machine knows
		}
	}
	var t linkTarget
	base := "" // the directory file is relative to
	if validID(rootArg) {
		if e, ok, err := s.reg.lookup(rootArg); err != nil {
			return nil, err
		} else if ok {
			r, err := openRoot(e)
			if err != nil {
				return nil, err
			}
			r.Close()
			t.root, base = e, e.Path
		}
	}
	if t.root.ID == "" {
		dir, err := canonical(rootArg, cwd)
		if err != nil {
			return nil, fmt.Errorf("root %q: no such directory", rootArg)
		}
		fi, err := os.Stat(dir)
		if err != nil {
			return nil, err
		}
		if !fi.IsDir() { // a file given as root: its directory, and the file itself
			if fileArg == "" {
				fileArg = filepath.Base(dir)
			}
			dir = filepath.Dir(dir)
		}
		base = dir
		top := s.topOf(dir, own)
		owner := session
		if own[top] {
			owner = ""
		}
		if t.root, err = s.rootFor(top, owner); err != nil {
			return nil, err
		}
	}
	rel, err := relInRoot(t.root.Path, base, fileArg)
	if err != nil {
		return nil, err
	}
	r, err := openRoot(t.root)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	if rel != "." {
		fi, err := r.Stat(rel)
		if err != nil {
			return nil, fmt.Errorf("%s: no such file or directory in the root", rel)
		}
		if line > 0 && fi.IsDir() {
			return nil, fmt.Errorf("%s is a directory: a line needs a file", rel)
		}
		if !fi.IsDir() && !fi.Mode().IsRegular() {
			return nil, fmt.Errorf("%s: %v", rel, errNotRegular)
		}
		flags := openFileFlags
		if fi.IsDir() {
			flags = openDirFlags
		}
		f, err := r.OpenFile(rel, flags, 0)
		if err != nil {
			return nil, fmt.Errorf("%s: %v", rel, statErr(err))
		}
		err = checkInside(f, t.root.Path)
		f.Close()
		if err != nil {
			return nil, fmt.Errorf("%s: %v", rel, err)
		}
		t.rel = rel
	} else if line > 0 {
		return nil, errors.New("a line needs a file")
	}
	if line > 0 {
		v, err := readFile(r, t.root.Path, rel)
		if err != nil {
			return nil, fmt.Errorf("%s: %v", rel, err)
		}
		switch {
		case v.Binary:
			return nil, fmt.Errorf("%s is a binary file: it has no lines to link", rel)
		case line > v.Lines && v.Truncated:
			return nil, fmt.Errorf("line %d is past the part of %s the view shows (the first %d lines)", line, rel, v.Lines)
		case line > v.Lines:
			return nil, fmt.Errorf("%s has %d lines", rel, v.Lines)
		}
		t.line = line
	}
	return &t, nil
}

// topOf finds the root a directory belongs to: the nearest directory, itself or above, that
// is one of the session's own directories, an already registered root, or a working tree's
// top (it holds ".git"). Without one, the directory is its own root.
func (s *service) topOf(dir string, own map[string]bool) string {
	for d := dir; s.pol.allow(d) == nil; {
		if own[d] {
			return d
		}
		if _, ok, _ := s.reg.live(d); ok {
			return d
		}
		if hasGit(d) {
			return d
		}
		up := filepath.Dir(d)
		if up == d {
			break
		}
		d = up
	}
	return dir
}

// relInRoot makes file (relative to base, or absolute) a clean path inside root.
func relInRoot(root, base, file string) (string, error) {
	file = strings.TrimSpace(file)
	var abs string
	switch {
	case file == "":
		abs = base
	case filepath.IsAbs(file):
		abs = filepath.Clean(file)
		if !within(abs, root) {
			if real, err := filepath.EvalSymlinks(abs); err == nil {
				abs = real
			}
		}
	default:
		abs = filepath.Join(base, file)
	}
	rel, err := filepath.Rel(root, abs)
	if err != nil || !filepath.IsLocal(rel) && rel != "." {
		return "", fmt.Errorf("%s is outside the root", file)
	}
	return cleanRel(filepath.ToSlash(rel))
}

// viewURL is the link to a root, optionally at a file and line, under the site's address.
func viewURL(base, id, rel string, line int) string {
	u := strings.TrimRight(base, "/") + "/code-view/" + id
	var q []string
	if rel != "" && rel != "." {
		q = append(q, "file="+escapePath(rel))
	}
	if line > 0 {
		q = append(q, "line="+strconv.Itoa(line))
	}
	if len(q) > 0 {
		u += "?" + strings.Join(q, "&")
	}
	return u
}

// escapePath escapes a path for a query value, keeping its slashes readable.
func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
	}
	return strings.Join(parts, "/")
}

// checkPublicURL validates the site's address that links start with: https, a host, no
// query or fragment.
func checkPublicURL(s string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return "", fmt.Errorf("the public URL must be https://<host>, got %q", s)
	}
	return strings.TrimRight(u.Scheme+"://"+u.Host+path.Clean("/"+u.Path), "/"), nil
}
