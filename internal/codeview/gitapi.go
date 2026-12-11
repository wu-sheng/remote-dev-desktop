package codeview

// The HTTP handlers for Changes and filename search. Each opens the root (validated and
// identity-checked like every other call), runs the read-only git helpers under the request's
// context, and reports expected conditions (not a Git tree, a clean tree, no main branch, a
// binary or absent side, a rename) as a state the page shows, not as an error.

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
)

// GET /desk-api/code-view/roots/{id}/find?q=&scope=all|changes&changes=worktree|main
func (m *Module) find(r *http.Request) (any, error) {
	q := r.URL.Query()
	query := q.Get("q")
	if len(query) > 200 {
		query = query[:200]
	}
	scope := q.Get("scope")
	if scope != "changes" {
		scope = "all"
	}
	e, root, err := m.openByID(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	defer root.Close()

	if scope == "changes" {
		files, gitRoot, truncated, err := m.changeFiles(r, e, q.Get("changes"))
		if err != nil {
			return nil, err
		}
		return matchFiles(files, query, "changes", gitRoot, truncated), nil
	}
	if e.Git != nil {
		if g, err := openGitTree(e.Path); err == nil {
			defer g.Close()
			files, truncated, err := g.gitFiles(r.Context())
			if err == nil {
				return matchFiles(files, query, "all", true, truncated), nil
			}
		} else if !errors.Is(err, errGitMissing) && !errors.Is(err, errNotGitRoot) && !errors.Is(err, errGitSetup) {
			return nil, err
		}
	}
	files, truncated, err := walkFiles(r.Context(), root, maxFindFiles)
	if err != nil {
		return nil, err
	}
	return matchFiles(files, query, "all", false, truncated), nil
}

func (m *Module) changeFiles(r *http.Request, e rootEntry, changeScope string) ([]string, bool, bool, error) {
	if e.Git == nil {
		return nil, false, false, nil
	}
	g, err := openGitTree(e.Path)
	if err != nil {
		if errors.Is(err, errGitMissing) || errors.Is(err, errNotGitRoot) || errors.Is(err, errGitSetup) {
			return nil, false, false, nil
		}
		return nil, false, false, err
	}
	defer g.Close()
	var cv *changesView
	if changeScope == "main" {
		cv, err = g.mainChanges(r.Context())
	} else {
		cv, err = g.worktreeChanges(r.Context())
	}
	if err != nil {
		return nil, true, false, err
	}
	seen := map[string]bool{}
	var files []string
	for _, c := range cv.Changes {
		for _, p := range []string{c.Path, c.Orig} {
			if p != "" && !seen[p] {
				seen[p] = true
				files = append(files, p)
			}
		}
	}
	return files, true, cv.Truncated, nil
}

// GET /desk-api/code-view/roots/{id}/changes?scope=worktree|main
func (m *Module) changes(r *http.Request) (any, error) {
	scope := r.URL.Query().Get("scope")
	if scope != "main" {
		scope = "worktree"
	}
	e, root, err := m.openByID(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	root.Close()
	g, state := m.openGit(e)
	if state != "" {
		return &changesView{Scope: scope, Changes: []change{}, State: state}, nil
	}
	defer g.Close()
	if scope == "main" {
		return g.mainChanges(r.Context())
	}
	return g.worktreeChanges(r.Context())
}

// openGit opens the sterile Git view for a root, or returns the "no-git" state when the root is
// not a Git working tree or git is unavailable.
func (m *Module) openGit(e rootEntry) (*gitTree, string) {
	if e.Git == nil {
		return nil, "no-git"
	}
	g, err := openGitTree(e.Path)
	if err != nil {
		if errors.Is(err, errGitMissing) || errors.Is(err, errNotGitRoot) || errors.Is(err, errGitSetup) {
			return nil, "no-git"
		}
		return nil, "no-git"
	}
	return g, ""
}

type diffSideInfo struct {
	Label     string `json:"label"`
	Path      string `json:"path,omitempty"`
	Size      int64  `json:"size,omitempty"`
	Binary    bool   `json:"binary,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	Empty     bool   `json:"empty,omitempty"`
}

type diffView struct {
	Scope  string        `json:"scope"`
	Path   string        `json:"path"`
	Orig   string        `json:"orig,omitempty"`
	Side   string        `json:"side,omitempty"`
	Status string        `json:"status,omitempty"`
	State  string        `json:"state,omitempty"` // "", no-git, binary, identical, renamed, added, deleted, no-base, no-main, unborn
	Lang   string        `json:"lang,omitempty"`
	Left   *diffSideInfo `json:"left"`
	Right  *diffSideInfo `json:"right"`
	Diff   *diffResult   `json:"diff,omitempty"`
}

// GET /desk-api/code-view/roots/{id}/diff?scope=worktree|main&path=&side=staged|unstaged
func (m *Module) diff(r *http.Request) (any, error) {
	q := r.URL.Query()
	scope := q.Get("scope")
	if scope != "main" {
		scope = "worktree"
	}
	rel, err := cleanRel(q.Get("path"))
	if err != nil {
		return nil, err
	}
	if rel == "." {
		return nil, errBadPath
	}
	side := q.Get("side")
	e, root, err := m.openByID(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	g, state := m.openGit(e)
	if state != "" {
		return &diffView{Scope: scope, Path: rel, State: state, Left: &diffSideInfo{}, Right: &diffSideInfo{}}, nil
	}
	defer g.Close()
	if scope == "main" {
		return m.diffMain(r.Context(), g, rel)
	}
	return m.diffWorktree(r.Context(), g, root, e.Path, rel, side)
}

// diffWorktree builds the staged (HEAD vs index) or unstaged (index vs working tree) diff of
// one path, rename-aware: a staged rename reads the original and the new blob, so it is never
// reported as a whole-file add. With no side given it shows the unstaged change, or the staged
// one when there is no unstaged change.
func (m *Module) diffWorktree(ctx context.Context, g *gitTree, root *os.Root, rootPath, rel, side string) (any, error) {
	staged := parseRawRecords(splitNUL(mustRun(g.stagedRaw(ctx))))
	unstaged := parseRawRecords(splitNUL(mustRun(g.unstagedRaw(ctx))))
	srec, hasStaged := findRec(staged, rel)
	urec, hasUnstaged := findRec(unstaged, rel)

	tracked := g.indexOID(ctx, rel) != ""
	untracked := !tracked && !hasStaged
	wantStaged := side == "staged"
	if side != "staged" && side != "unstaged" {
		wantStaged = !hasUnstaged && !untracked && hasStaged
	}

	v := &diffView{Scope: "worktree", Path: rel}
	if wantStaged {
		v.Side = "staged"
		src, dst, origPath, status := srec.Src, srec.Dst, rel, srec.Status
		if !hasStaged {
			src, dst, status = g.headBlobOID(ctx, rel), g.indexOID(ctx, rel), "M"
		}
		if srec.Orig != "" {
			origPath = srec.Orig
		}
		left, err := g.catBlob(ctx, src, origPath)
		if err != nil {
			return nil, err
		}
		right, err := g.catBlob(ctx, dst, rel)
		if err != nil {
			return nil, err
		}
		v.Left = sideInfo("HEAD", left)
		v.Right = sideInfo("index (staged)", right)
		setRename(v, status, srec.Orig)
		return v, g.fillDiff(ctx, v, left, right, src != "", dst != "")
	}

	v.Side = "unstaged"
	var left *fileView
	var err error
	leftPresent, rightPresent := true, true
	if hasUnstaged {
		left, err = g.catBlob(ctx, urec.Src, rel)
		v.Status = statusWord(urec.Status)
		leftPresent = urec.Src != ""
		rightPresent = urec.Status == "" || urec.Status[0] != 'D'
	} else if untracked {
		left, err = g.catBlob(ctx, "", rel)
		v.Status = "untracked"
		leftPresent = false
	} else {
		idx := g.indexOID(ctx, rel)
		left, err = g.catBlob(ctx, idx, rel)
		leftPresent = idx != ""
	}
	if err != nil {
		return nil, err
	}
	right, err := workingBlob(root, rootPath, rel)
	if err != nil {
		return nil, err
	}
	v.Left = sideInfo("index", left)
	v.Right = sideInfo("working tree", right)
	return v, g.fillDiff(ctx, v, left, right, leftPresent, rightPresent)
}

// diffMain builds the diff of one path between HEAD and its merge base with main, rename-aware.
func (m *Module) diffMain(ctx context.Context, g *gitTree, rel string) (any, error) {
	base, ref, state := g.mainBase(ctx)
	v := &diffView{Scope: "main", Path: rel}
	if state != "" {
		v.State = state
		v.Left, v.Right = &diffSideInfo{}, &diffSideInfo{}
		return v, nil
	}
	recs := parseRawRecords(splitNUL(mustRun(g.compareRaw(ctx, base))))
	rec, ok := findRec(recs, rel)
	src, dst, origPath := "", "", rel
	status := "M"
	if ok {
		src, dst, status = rec.Src, rec.Dst, rec.Status
		if rec.Orig != "" {
			origPath = rec.Orig
		}
	} else {
		src, dst = g.treeBlobOID(ctx, base, rel), g.treeBlobOID(ctx, "HEAD", rel)
	}
	left, err := g.catBlob(ctx, src, origPath)
	if err != nil {
		return nil, err
	}
	right, err := g.catBlob(ctx, dst, rel)
	if err != nil {
		return nil, err
	}
	v.Left = sideInfo(ref, left)
	v.Right = sideInfo("this branch", right)
	setRename(v, status, rec.Orig)
	return v, g.fillDiff(ctx, v, left, right, src != "", dst != "")
}

// fillDiff sets the diff state and, for two text sides, the hunks from git's own diff. Presence
// (whether each side has a blob or file) decides added/deleted, never the preview text, so a
// file truncated to zero bytes stays modified rather than looking deleted. A truncated preview
// is never called identical on the strength of an equal prefix.
func (g *gitTree) fillDiff(ctx context.Context, v *diffView, left, right *fileView, leftPresent, rightPresent bool) error {
	v.Lang = left.Lang
	if v.Lang == "" {
		v.Lang = right.Lang
	}
	if left.Binary || right.Binary {
		v.State = "binary"
		return nil
	}
	isRename := v.Status == "renamed" || v.Status == "copied"
	if !leftPresent && !rightPresent {
		if v.State == "" {
			v.State = "empty"
		}
		return nil
	}
	truncated := left.Truncated || right.Truncated
	if !truncated && left.Text == right.Text {
		// The full contents match: a pure rename, or no change at all.
		switch {
		case isRename:
			v.State = v.Status // "renamed" or "copied": no content change
		case leftPresent && rightPresent:
			if v.State == "" {
				v.State = "identical"
			}
		case !leftPresent:
			v.State = "added" // an added empty file
		default:
			v.State = "deleted"
		}
		return nil
	}
	if !isRename {
		if !leftPresent {
			v.State = "added"
		} else if !rightPresent {
			v.State = "deleted"
		}
	}
	res, err := g.textDiff(ctx, []byte(left.Text), []byte(right.Text))
	if err != nil {
		return err
	}
	if truncated {
		res.Truncated = true
	}
	v.Diff = res
	return nil
}

// setRename records a rename or copy as the change's status (the badge), without forcing the
// view state: an edited rename still shows its hunks, only a pure rename is "no content change".
func setRename(v *diffView, status, orig string) {
	if status == "" {
		return
	}
	switch status[0] {
	case 'R':
		v.Status, v.Orig = "renamed", orig
	case 'C':
		v.Status, v.Orig = "copied", orig
	default:
		if v.Status == "" {
			v.Status = statusWord(status)
		}
	}
}

func sideInfo(label string, v *fileView) *diffSideInfo {
	return &diffSideInfo{
		Label:     label,
		Path:      v.Path,
		Size:      v.Size,
		Binary:    v.Binary,
		Truncated: v.Truncated,
		Empty:     v.Text == "" && v.Size == 0,
	}
}

// statusWord names a single raw status letter.
func statusWord(s string) string {
	if s == "" {
		return "modified"
	}
	switch s[0] {
	case 'A':
		return "added"
	case 'D':
		return "deleted"
	case 'R':
		return "renamed"
	case 'C':
		return "copied"
	case 'T':
		return "type change"
	case 'U':
		return "conflict"
	}
	return "modified"
}

// rawRec is one record of a -z raw diff: the two blob ids, the status letter, and the path (and
// the original path for a rename or copy).
type rawRec struct {
	Src, Dst, Status, Path, Orig string
}

func parseRawRecords(fields []string) []rawRec {
	var recs []rawRec
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if f == "" || f[0] != ':' {
			continue
		}
		cols := strings.Fields(f)
		if len(cols) < 5 {
			continue
		}
		rec := rawRec{Src: cols[2], Dst: cols[3], Status: cols[4]}
		switch rec.Status[0] {
		case 'R', 'C':
			if i+2 < len(fields) {
				rec.Orig, rec.Path = fields[i+1], fields[i+2]
				i += 2
			}
		default:
			if i+1 < len(fields) {
				rec.Path = fields[i+1]
				i++
			}
		}
		if zeroOID(rec.Src) {
			rec.Src = ""
		}
		if zeroOID(rec.Dst) {
			rec.Dst = ""
		}
		if rec.Path != "" {
			recs = append(recs, rec)
		}
		if len(recs) >= maxChangeEntries {
			break
		}
	}
	return recs
}

func findRec(recs []rawRec, rel string) (rawRec, bool) {
	for _, r := range recs {
		if r.Path == rel {
			return r, true
		}
	}
	return rawRec{}, false
}

// stagedRaw is the HEAD-vs-index raw diff with rename detection (no pathspec, so renames are
// detected across the tree). On an unborn branch it reports the whole index as additions.
func (g *gitTree) stagedRaw(ctx context.Context) ([]byte, error) {
	if g.headOID == "" {
		return g.run(ctx, true, "diff-index", "--cached", "--raw", "-z", "-M", "--ignore-submodules=all",
			emptyTree(g), "--")
	}
	return g.run(ctx, true, "diff-index", "--cached", "--raw", "-z", "-M", "--ignore-submodules=all", "HEAD", "--")
}

func (g *gitTree) unstagedRaw(ctx context.Context) ([]byte, error) {
	return g.run(ctx, true, "diff-files", "--raw", "-z", "-M", "--ignore-submodules=all", "--")
}

func (g *gitTree) compareRaw(ctx context.Context, base string) ([]byte, error) {
	return g.run(ctx, true, "diff-tree", "-r", "--raw", "-z", "-M", "--no-commit-id", "--ignore-submodules=all", base, "HEAD", "--")
}

// emptyTree is the empty tree object id, the base for an unborn branch's staged additions.
func emptyTree(g *gitTree) string {
	if g.objectFormat == "sha256" {
		return "6ef19b41225c5369f1c104d45d8d85efa9b057b53b14b4b9b939dd74decc5321"
	}
	return "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
}

// indexOID is the index blob id for a path, "" when the path is not tracked.
func (g *gitTree) indexOID(ctx context.Context, rel string) string {
	out, err := g.run(ctx, true, "ls-files", "-s", "-z", "--", litPath(rel))
	if err != nil {
		return ""
	}
	for _, f := range splitNUL(out) {
		tab := strings.IndexByte(f, '\t')
		if tab < 0 {
			continue
		}
		cols := strings.Fields(f[:tab])
		if len(cols) >= 2 && hexOID(cols[1]) {
			return cols[1]
		}
	}
	return ""
}

// headBlobOID is the blob id of a path in HEAD, "" when absent or unborn.
func (g *gitTree) headBlobOID(ctx context.Context, rel string) string {
	if g.headOID == "" {
		return ""
	}
	return g.treeBlobOID(ctx, "HEAD", rel)
}

// treeBlobOID is the blob id of a path in a tree-ish, "" when absent.
func (g *gitTree) treeBlobOID(ctx context.Context, tree, rel string) string {
	out, err := g.run(ctx, true, "ls-tree", "-z", tree, "--", litPath(rel))
	if err != nil {
		return ""
	}
	for _, f := range splitNUL(out) {
		tab := strings.IndexByte(f, '\t')
		if tab < 0 {
			continue
		}
		cols := strings.Fields(f[:tab])
		if len(cols) >= 3 && cols[1] == "blob" && hexOID(cols[2]) {
			return cols[2]
		}
	}
	return ""
}

// mustRun turns a (bytes, error) pair into bytes, dropping the error (the callers treat a
// failed enumeration as "no record", then fall back to explicit blob ids).
func mustRun(b []byte, err error) []byte {
	if err != nil {
		return nil
	}
	return b
}
