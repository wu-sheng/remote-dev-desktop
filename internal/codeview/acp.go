package codeview

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The checkouts a session works in, found without the agent's help: AoE keeps every structured-
// view session's events in acp_events.db next to its config, and the tool calls among them name
// the files they read and edit (file_path, filePath, path, operations[].path, diffs[].path, the
// filePath of tool metadata) and the directory they run in (cwd, working_dir, working_directory,
// workdir). desktop-server reads those fields, and only those,
// through acpPathsScript: Go's standard library has no SQLite, and python3's sqlite3 reads the
// store read-only without a new service. Each session's history is read once, in windows of
// seqs, and after that only the events added since; what was read is kept in memory, bounded.

//go:embed acp_paths.py
var acpPathsScript string

const (
	acpWindow       = 100_000         // seqs read per helper run
	acpBudget       = 8 * time.Second // reading per request; the rest is read on the next one
	acpRunTimeout   = 20 * time.Second
	acpMaxOutput    = 32 << 20
	acpMaxSessions  = 256  // sessions whose history is kept
	acpMaxPaths     = 512  // distinct observed paths kept per session, the latest
	acpMaxPending   = 4096 // tool calls started and not yet completed, per session
	acpMaxCallPaths = 64
	acpConcurrent   = 2 // helper runs at once
)

// acpKinds are the ACP tool kinds whose paths show where a session works. Other kinds (think,
// fetch, other: MCP tools and the like) are not looked at.
var acpKinds = map[string]bool{"read": true, "edit": true, "delete": true, "move": true, "search": true, "execute": true}

// acpHistory reads the tool call paths of AoE sessions from acp_events.db.
type acpHistory struct {
	db     string
	python func() (string, error)
	window int64
	warn   func(msg string, args ...any)
	sem    chan struct{}

	mu       sync.Mutex
	sessions map[string]*acpState
}

func newACPHistory(aoeConfig string) *acpHistory {
	if aoeConfig == "" {
		return nil
	}
	return &acpHistory{
		db:       filepath.Join(filepath.Dir(aoeConfig), "acp_events.db"),
		python:   findPython,
		window:   acpWindow,
		sem:      make(chan struct{}, acpConcurrent),
		sessions: map[string]*acpState{},
	}
}

func findPython() (string, error) {
	if p, err := exec.LookPath("python3"); err == nil {
		return p, nil
	}
	for _, p := range []string{"/usr/bin/python3", "/usr/local/bin/python3"} {
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() && st.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", errors.New("python3 is not installed")
}

// acpState is what was read of one session's history.
type acpState struct {
	mu          sync.Mutex
	incarnation string
	cursor      int64 // the last seq read
	anchorSeq   int64 // the last event at or before cursor, to tell an appended history from a rewritten one
	anchorAt    int64
	complete    bool   // the last read succeeded and reached the history's end
	stamp       string // the store's files when it did
	pending     map[string]*acpCall
	paths       map[string]int64 // observed path: the seq of the last successful call that named it
	err         string
	used        time.Time
}

type acpCall struct {
	seq   int64
	paths []string
}

// acpUse is a path the session's tool calls named, with the seq of the last successful one.
type acpUse struct {
	path string
	seq  int64
}

type acpRow struct {
	Seq  int64  `json:"s"`
	Type int    `json:"t"`
	ID   string `json:"i"`
	Val  string `json:"v"`
}

type acpBatch struct {
	Incarnation string   `json:"incarnation"`
	Reset       bool     `json:"reset"`
	Hi          int64    `json:"hi"`
	Upto        int64    `json:"upto"`
	AnchorSeq   int64    `json:"anchor_seq"`
	AnchorAt    int64    `json:"anchor_at"`
	Rows        []acpRow `json:"rows"`
}

// uses reads what was added to a session's history since the last call and returns the paths
// its successful tool calls named, the latest first. complete reports that the whole history
// was read just now; it is false when the store is missing or cannot be read (then the paths
// known from earlier reads are returned) or when reading it all takes longer than one request
// may (the next call goes on from there).
func (h *acpHistory) uses(ctx context.Context, session string) (uses []acpUse, complete bool) {
	if h == nil {
		return nil, false
	}
	st := h.state(session)
	st.mu.Lock()
	defer st.mu.Unlock()
	h.update(ctx, session, st)
	for p, seq := range st.paths {
		uses = append(uses, acpUse{p, seq})
	}
	sort.Slice(uses, func(i, j int) bool {
		if uses[i].seq != uses[j].seq {
			return uses[i].seq > uses[j].seq
		}
		return uses[i].path < uses[j].path
	})
	return uses, st.complete
}

// state finds or makes a session's state, dropping the least recently used beyond the bound.
func (h *acpHistory) state(session string) *acpState {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.sessions[session]
	if st == nil {
		st = &acpState{}
		h.sessions[session] = st
		if len(h.sessions) > acpMaxSessions {
			oldest, at := "", time.Time{}
			for k, s := range h.sessions {
				if s != st && (oldest == "" || s.used.Before(at)) {
					oldest, at = k, s.used
				}
			}
			delete(h.sessions, oldest)
		}
	}
	st.used = time.Now()
	return st
}

// storeStamp names the state of the store's files: the database and its write-ahead log. An
// empty log, as a reader may create, holds nothing.
func (h *acpHistory) storeStamp() (string, error) {
	fi, err := os.Stat(h.db)
	if err != nil {
		return "", err
	}
	stamp := fileStamp(fi)
	if wal, err := os.Stat(h.db + "-wal"); err == nil && wal.Size() > 0 {
		stamp += "+" + fileStamp(wal)
	}
	return stamp, nil
}

// update reads the session's history from the cursor on, a window at a time, with the caller
// holding st.mu.
func (h *acpHistory) update(ctx context.Context, session string, st *acpState) {
	stamp, err := h.storeStamp()
	if err != nil {
		h.failed(session, st, "no AoE event store")
		return
	}
	if st.complete && stamp == st.stamp {
		return // nothing was written since the last read
	}
	deadline := time.Now().Add(acpBudget)
	for {
		b, err := h.run(ctx, session, st)
		if err != nil {
			h.failed(session, st, err.Error())
			return
		}
		h.apply(st, b)
		if b.Upto >= b.Hi {
			st.complete, st.stamp, st.err = true, "", ""
			if after, err := h.storeStamp(); err == nil && after == stamp {
				st.stamp = stamp // nothing was written while it was read
			}
			return
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			st.complete = false // the rest is read on the next request
			return
		}
	}
}

func (h *acpHistory) failed(session string, st *acpState, why string) {
	st.complete = false
	if why != st.err && h.warn != nil && why != "no AoE event store" {
		h.warn("code view: AoE session history not read", "session", session, "error", why)
	}
	st.err = why
}

// run reads one window of the session's history with the helper.
func (h *acpHistory) run(ctx context.Context, session string, st *acpState) (*acpBatch, error) {
	python, err := h.python()
	if err != nil {
		return nil, err
	}
	select {
	case h.sem <- struct{}{}:
		defer func() { <-h.sem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	cctx, cancel := context.WithTimeout(ctx, acpRunTimeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, python, "-I", "-S", "-c", acpPathsScript, h.db, session,
		strconv.FormatInt(st.cursor, 10), strconv.FormatInt(st.anchorSeq, 10), strconv.FormatInt(st.anchorAt, 10),
		st.incarnation, strconv.FormatInt(h.window, 10))
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C.UTF-8"}
	cmd.Dir = "/"
	var out, errOut boundedBuffer
	out.limit, errOut.limit = acpMaxOutput, 256
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		why := strings.TrimSpace(errOut.buf.String())
		if why == "" {
			why = err.Error()
		}
		return nil, errors.New("history helper: " + why)
	}
	if out.over {
		return nil, errors.New("history helper: too much output")
	}
	var b acpBatch
	if err := json.Unmarshal(out.buf.Bytes(), &b); err != nil {
		return nil, errors.New("history helper: unreadable output")
	}
	if b.Upto < 0 || b.Hi < 0 || (!b.Reset && b.Upto < st.cursor) {
		return nil, errors.New("history helper: inconsistent output")
	}
	return &b, nil
}

// apply takes a window's rows into the session's state. A path counts once the tool call that
// named it completed without an error, at the completion's seq.
func (h *acpHistory) apply(st *acpState, b *acpBatch) {
	if b.Reset || st.paths == nil || b.Incarnation != st.incarnation {
		st.pending, st.paths = map[string]*acpCall{}, map[string]int64{}
	}
	for _, r := range b.Rows {
		switch r.Type {
		case 0: // started
			if acpKinds[r.Val] {
				if len(st.pending) >= acpMaxPending {
					dropOldestCall(st.pending)
				}
				st.pending[r.ID] = &acpCall{seq: r.Seq}
			}
		case 1: // a path it names
			c := st.pending[r.ID]
			if c == nil || len(c.paths) >= acpMaxCallPaths || len(r.Val) < 2 {
				continue
			}
			p := filepath.Clean(r.Val[1:])
			if r.Val[0] == 'f' {
				p = filepath.Dir(p) // a file's directory: files in one directory are one path
			}
			if !contains(c.paths, p) {
				c.paths = append(c.paths, p)
			}
		case 2: // completed
			c := st.pending[r.ID]
			delete(st.pending, r.ID)
			if c == nil || r.Val != "0" {
				continue
			}
			for _, p := range c.paths {
				st.paths[p] = r.Seq
			}
			for len(st.paths) > acpMaxPaths {
				dropOldestPath(st.paths)
			}
		}
	}
	st.incarnation, st.cursor, st.anchorSeq, st.anchorAt = b.Incarnation, b.Upto, b.AnchorSeq, b.AnchorAt
}

func dropOldestCall(m map[string]*acpCall) {
	oldest, at := "", int64(0)
	for k, c := range m {
		if oldest == "" || c.seq < at {
			oldest, at = k, c.seq
		}
	}
	delete(m, oldest)
}

func dropOldestPath(m map[string]int64) {
	oldest, at := "", int64(0)
	for k, seq := range m {
		if oldest == "" || seq < at || seq == at && k < oldest {
			oldest, at = k, seq
		}
	}
	delete(m, oldest)
}

// checkout is a Git working tree an observed path is in.
type checkout struct {
	top    string // the working tree's top, absolute, symlinks resolved
	common string // its repository's common Git directory, likewise
}

// checkoutOf finds the working tree that holds dir: the nearest directory, dir itself or above,
// with a ".git" entry, inside what may be a root. A linked worktree counts only if its
// repository points back at it, so a ".git" file copied or forged elsewhere names nothing.
func (s *service) checkoutOf(dir string) (checkout, bool) {
	for d := dir; s.pol.allow(d) == nil; {
		if hasGit(d) {
			common, ok := verifiedCommonDir(d)
			return checkout{d, common}, ok
		}
		up := filepath.Dir(d)
		if up == d {
			break
		}
		d = up
	}
	return checkout{}, false
}

// verifiedCommonDir returns the common Git directory of the working tree at top, for two kinds
// of working tree only: a repository's main working tree, whose .git is a directory of its own,
// and a linked worktree, whose .git file names worktrees/<name> in the repository, which names
// top's .git back (worktrees/<name>/gitdir). Any other .git, such as a file pointing straight at
// a repository's Git directory or a submodule's, names no checkout.
func verifiedCommonDir(top string) (string, bool) {
	dotgit := filepath.Join(top, ".git")
	fi, err := os.Lstat(dotgit)
	if err != nil {
		return "", false
	}
	if fi.IsDir() {
		if _, err := os.Lstat(filepath.Join(dotgit, "commondir")); err == nil {
			return "", false // a worktree's own Git directory moved into place
		}
		real, err := filepath.EvalSymlinks(dotgit)
		return real, err == nil
	}
	gd, ok := gitDir(top)
	if !ok {
		return "", false
	}
	real, err := filepath.EvalSymlinks(gd)
	if err != nil {
		return "", false
	}
	cd := readTrimmedFile(filepath.Join(gd, "commondir"), 4096)
	if cd == "" {
		return "", false
	}
	if !filepath.IsAbs(cd) {
		cd = filepath.Join(gd, cd)
	}
	common, err := filepath.EvalSymlinks(cd)
	if err != nil || filepath.Dir(real) != filepath.Join(common, "worktrees") {
		return "", false
	}
	back := readTrimmedFile(filepath.Join(gd, "gitdir"), 4096)
	if back == "" {
		return "", false
	}
	if !filepath.IsAbs(back) {
		back = filepath.Join(gd, back)
	}
	b, err1 := filepath.EvalSymlinks(back)
	t, err2 := filepath.EvalSymlinks(filepath.Join(top, ".git"))
	if err1 != nil || err2 != nil || b != t {
		return "", false
	}
	return common, true
}

// usedCheckouts turns the paths a session's tool calls named into the Git working trees they
// are in, the most recently used first. Only working trees of the given repositories (common
// Git directories) count; a path in Git's own data, or one that no longer exists, counts for
// nothing.
func (s *service) usedCheckouts(uses []acpUse, repos map[string]bool) []string {
	var tops []string
	seen, byDir := map[string]bool{}, map[string]string{}
	for _, u := range uses {
		if len(tops) >= maxPerSession {
			break
		}
		if !filepath.IsAbs(u.path) || strings.IndexByte(u.path, 0) >= 0 || hasGitElement(u.path) {
			continue
		}
		dir := u.path
		fi, err := os.Stat(dir)
		if err != nil {
			continue // gone since, perhaps with its worktree: the checkout around it did not do the work
		}
		if !fi.IsDir() {
			dir = filepath.Dir(dir) // a file named by path
		}
		top, ok := byDir[dir]
		if !ok {
			if real, err := filepath.EvalSymlinks(dir); err == nil && !hasGitElement(real) {
				if c, ok := s.checkoutOf(real); ok && repos[c.common] {
					top = c.top
				}
			}
			byDir[dir] = top
		}
		if top != "" && !seen[top] {
			seen[top] = true
			tops = append(tops, top)
		}
	}
	return tops
}

func hasGitElement(p string) bool {
	for _, e := range strings.Split(p, string(filepath.Separator)) {
		if isGitName(e) {
			return true
		}
	}
	return false
}
