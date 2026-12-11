package codeview

// The two Changes scopes. "Working tree" is what git status reports: staged (index vs HEAD),
// unstaged (worktree vs index) and untracked, with renames. "Compared with main" is the diff
// between HEAD and its merge base with the local main branch (origin/main as a fallback, never
// fetched), i.e. the files the branch changed. Both are read-only plumbing calls that do not
// write the index; their output is bounded.

import (
	"context"
	"sort"
	"strconv"
	"strings"
)

// change is one changed path in a scope.
type change struct {
	Path      string `json:"path"`
	Orig      string `json:"orig,omitempty"`     // the old path of a rename or copy
	Status    string `json:"status"`             // modified, added, deleted, renamed, copied, type change, untracked, conflict
	Short     string `json:"short"`              // a one or two letter code for the badge (M, A, D, R, ??, U)
	Staged    bool   `json:"staged,omitempty"`   // has an index-vs-HEAD diff (working-tree scope)
	Unstaged  bool   `json:"unstaged,omitempty"` // has a worktree-vs-index diff (working-tree scope)
	Untracked bool   `json:"untracked,omitempty"`
	Binary    bool   `json:"binary,omitempty"` // known binary (compare scope only, from --numstat)
}

type changesView struct {
	Scope     string   `json:"scope"` // "worktree" or "main"
	Changes   []change `json:"changes"`
	State     string   `json:"state,omitempty"` // clean, unborn, no-main, no-base; "" when there are changes
	Branch    string   `json:"branch,omitempty"`
	Base      string   `json:"base,omitempty"`  // the merge-base ref/name used (compare scope)
	Ahead     int      `json:"ahead,omitempty"` // commits HEAD is ahead of the base
	Truncated bool     `json:"truncated,omitempty"`
}

var hexOID = func() func(string) bool {
	return func(s string) bool {
		if n := len(s); n != 40 && n != 64 {
			return false
		}
		for i := 0; i < len(s); i++ {
			c := s[i]
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
				return false
			}
		}
		return true
	}
}()

func zeroOID(s string) bool {
	if !hexOID(s) {
		return false
	}
	return strings.Trim(s, "0") == ""
}

// headExists reports whether HEAD points at a commit (false for an unborn branch).
func (g *gitTree) headExists(ctx context.Context) bool {
	_, err := g.runRepo(ctx, false, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	return err == nil
}

// currentBranch is the checked-out branch name, or "" when HEAD is detached or unborn.
func (g *gitTree) currentBranch(ctx context.Context) string {
	out, err := g.runRepo(ctx, true, "symbolic-ref", "--short", "-q", "HEAD")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// worktreeChanges reports the working tree's staged, unstaged and untracked changes from one
// porcelain v2 call, which does not write the index. A clean tree gets state "clean".
func (g *gitTree) worktreeChanges(ctx context.Context) (*changesView, error) {
	v := &changesView{Scope: "worktree", Changes: []change{}, Branch: g.currentBranch(ctx)}
	out, err := g.run(ctx, false, "status", "--porcelain=v2", "-z", "--untracked-files=all", "--no-renames=false")
	if err != nil {
		// Older gits reject --no-renames=false; retry with rename detection left at its default.
		out, err = g.run(ctx, false, "status", "--porcelain=v2", "-z", "--untracked-files=all")
		if err != nil {
			return nil, err
		}
	}
	fields := splitNUL(out)
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if f == "" {
			continue
		}
		switch f[0] {
		case '1': // ordinary change: "1 XY sub mH mI mW hH hI path"
			c, ok := parseV2Ordinary(f)
			if ok {
				v.Changes = append(v.Changes, c)
			}
		case '2': // rename or copy: record, then one more field (the original path)
			orig := ""
			if i+1 < len(fields) {
				orig = fields[i+1]
				i++
			}
			c, ok := parseV2Rename(f, orig)
			if ok {
				v.Changes = append(v.Changes, c)
			}
		case 'u': // unmerged
			c, ok := parseV2Unmerged(f)
			if ok {
				v.Changes = append(v.Changes, c)
			}
		case '?':
			if p := strings.TrimSpace(f[1:]); p != "" {
				v.Changes = append(v.Changes, change{Path: p, Status: "untracked", Short: "??", Unstaged: true, Untracked: true})
			}
		}
		if len(v.Changes) >= maxChangeEntries {
			v.Truncated = true
			break
		}
	}
	sortChanges(v.Changes)
	if len(v.Changes) == 0 {
		v.State = "clean"
	}
	return v, nil
}

// parseV2Ordinary parses "1 XY sub mH mI mW hH hI path".
func parseV2Ordinary(f string) (change, bool) {
	parts := strings.SplitN(f, " ", 9)
	if len(parts) < 9 || len(parts[1]) != 2 {
		return change{}, false
	}
	return makeTrackedChange(parts[1], parts[8], ""), true
}

// parseV2Rename parses "2 XY sub mH mI mW hH hI Xscore path" with orig the original path.
func parseV2Rename(f, orig string) (change, bool) {
	parts := strings.SplitN(f, " ", 10)
	if len(parts) < 10 || len(parts[1]) != 2 {
		return change{}, false
	}
	return makeTrackedChange(parts[1], parts[9], orig), true
}

func parseV2Unmerged(f string) (change, bool) {
	parts := strings.SplitN(f, " ", 11)
	if len(parts) < 11 {
		return change{}, false
	}
	p := parts[10]
	if p == "" {
		return change{}, false
	}
	return change{Path: p, Status: "conflict", Short: "U", Staged: true, Unstaged: true}, true
}

// makeTrackedChange turns a porcelain v2 XY code into a change. X is the staged state (index
// vs HEAD), Y the unstaged state (worktree vs index); '.' means unchanged on that side.
func makeTrackedChange(xy, path, orig string) change {
	x, y := xy[0], xy[1]
	c := change{Path: path, Orig: orig, Staged: x != '.', Unstaged: y != '.'}
	c.Status, c.Short = statusWords(x, y)
	return c
}

// statusWords describes an XY pair: the staged letter leads, else the unstaged one.
func statusWords(x, y byte) (string, string) {
	letter := x
	if letter == '.' {
		letter = y
	}
	word := map[byte]string{
		'M': "modified", 'A': "added", 'D': "deleted", 'R': "renamed",
		'C': "copied", 'T': "type change", 'U': "conflict",
	}[letter]
	if word == "" {
		word = "modified"
	}
	short := strings.ReplaceAll(string([]byte{x, y}), ".", "")
	if short == "" {
		short = string(letter)
	}
	return word, short
}

func sortChanges(cs []change) {
	sort.SliceStable(cs, func(i, j int) bool { return cs[i].Path < cs[j].Path })
}

// mainBase resolves the merge base to compare HEAD against: the local main branch, else
// origin/main. It returns the base commit, the ref name used, and a state when the comparison
// cannot be made (unborn, no-main, no-base).
func (g *gitTree) mainBase(ctx context.Context) (base, ref, state string) {
	if !g.headExists(ctx) {
		return "", "", "unborn"
	}
	var mainRef string
	for _, r := range []string{"refs/heads/main", "refs/remotes/origin/main"} {
		if _, err := g.runRepo(ctx, false, "rev-parse", "--verify", "--quiet", r+"^{commit}"); err == nil {
			mainRef = r
			break
		}
	}
	if mainRef == "" {
		return "", "", "no-main"
	}
	out, err := g.runRepo(ctx, true, "merge-base", "HEAD", mainRef)
	mb := strings.TrimSpace(string(out))
	if err != nil || !hexOID(mb) {
		return "", shortRef(mainRef), "no-base"
	}
	return mb, shortRef(mainRef), ""
}

func shortRef(r string) string {
	r = strings.TrimPrefix(r, "refs/heads/")
	r = strings.TrimPrefix(r, "refs/remotes/")
	return r
}

// mainChanges lists the files HEAD changed since its merge base with main, a pure object diff
// (no index, no working tree). A branch level with main gets no changes and no error.
func (g *gitTree) mainChanges(ctx context.Context) (*changesView, error) {
	v := &changesView{Scope: "main", Changes: []change{}, Branch: g.currentBranch(ctx)}
	base, ref, state := g.mainBase(ctx)
	v.Base = ref
	if state != "" {
		v.State = state
		return v, nil
	}
	if n, err := g.runRepo(ctx, true, "rev-list", "--count", base+"..HEAD"); err == nil {
		v.Ahead, _ = strconv.Atoi(strings.TrimSpace(string(n)))
	}
	binary := g.binaryPaths(ctx, base)
	out, err := g.run(ctx, false, "diff-tree", "-r", "-z", "-M", "--no-commit-id", base, "HEAD")
	if err != nil {
		return nil, err
	}
	fields := splitNUL(out)
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if f == "" || f[0] != ':' {
			continue // a raw record starts with ":srcmode dstmode srcsha dstsha status"
		}
		meta := strings.Fields(f)
		if len(meta) < 5 {
			continue
		}
		status := meta[4]
		path := ""
		if i+1 < len(fields) {
			path = fields[i+1]
			i++
		}
		c := change{Path: path}
		switch status[0] {
		case 'A':
			c.Status, c.Short = "added", "A"
		case 'D':
			c.Status, c.Short = "deleted", "D"
		case 'M':
			c.Status, c.Short = "modified", "M"
		case 'T':
			c.Status, c.Short = "type change", "T"
		case 'R', 'C':
			if i+1 < len(fields) {
				c.Orig = path
				c.Path = fields[i+1]
				i++
			}
			if status[0] == 'R' {
				c.Status, c.Short = "renamed", "R"
			} else {
				c.Status, c.Short = "copied", "C"
			}
		default:
			c.Status, c.Short = "modified", "M"
		}
		c.Binary = binary[c.Path]
		if c.Path != "" {
			v.Changes = append(v.Changes, c)
		}
		if len(v.Changes) >= maxChangeEntries {
			v.Truncated = true
			break
		}
	}
	sortChanges(v.Changes)
	if len(v.Changes) == 0 && v.State == "" {
		if v.Ahead > 0 {
			v.State = "same-tree" // commits ahead of main, but their trees match (e.g. reverts)
		} else {
			v.State = "clean"
		}
	}
	return v, nil
}

// binaryPaths marks the destination paths that numstat reports as binary ("-" counts).
func (g *gitTree) binaryPaths(ctx context.Context, base string) map[string]bool {
	out, err := g.run(ctx, true, "diff-tree", "-r", "-z", "-M", "--numstat", "--no-commit-id", base, "HEAD")
	if err != nil {
		return nil
	}
	bin := map[string]bool{}
	fields := splitNUL(out)
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if f == "" {
			continue
		}
		// numstat -z: "added<TAB>deleted<TAB>" then the path(s) as separate NUL fields for renames.
		tab := strings.SplitN(f, "\t", 3)
		if len(tab) < 3 {
			continue
		}
		added, deleted, rest := tab[0], tab[1], tab[2]
		path := rest
		if rest == "" { // rename: old and new paths follow as two NUL fields
			if i+2 < len(fields) {
				path = fields[i+2]
				i += 2
			}
		}
		if added == "-" && deleted == "-" && path != "" {
			bin[path] = true
		}
	}
	return bin
}
