package codeview

// Filename search. In a Git working tree the candidate files come from git (tracked plus
// untracked-but-not-ignored), so Git's own ignore rules apply and nothing under .git is
// listed. In a plain directory the files come from a bounded walk through os.Root, which
// cannot leave the root or follow a symlinked directory out of it. Matching and ranking are
// done here; the set of files is always bounded.

import (
	"context"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
)

const maxFindResults = 200

// findResult is one matched path.
type findResult struct {
	Path string `json:"path"`
	Name string `json:"name"`
	Dir  string `json:"dir,omitempty"`
}

type findView struct {
	Query     string       `json:"query"`
	Scope     string       `json:"scope"` // "all" or "changes"
	Results   []findResult `json:"results"`
	Total     int          `json:"total"`               // matches before the result cap
	Truncated bool         `json:"truncated,omitempty"` // more candidate files than were scanned
	Git       bool         `json:"git"`
}

// gitFiles lists a working tree's files for search: tracked plus untracked that are not
// ignored, as a single read-only git call. The list is bounded.
func (g *gitTree) gitFiles(ctx context.Context) ([]string, bool, error) {
	out, err := g.run(ctx, false, "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--deduplicate")
	if err != nil {
		return nil, false, err
	}
	files := splitNUL(out)
	truncated := false
	if len(files) > maxFindFiles {
		files, truncated = files[:maxFindFiles], true
	}
	return files, truncated, nil
}

// walkFiles lists the files of a plain directory root through os.Root. Directories are entered
// only when they are real (not symlinks), so the walk cannot leave the root or loop; Git data
// and special files are left out. It is bounded by the number of files collected, by the total
// entries visited (directories included), and by depth, and it stops when the request is
// cancelled, surfacing truncation in either case.
func walkFiles(ctx context.Context, root *os.Root, limit int) ([]string, bool, error) {
	var files []string
	truncated := false
	visited := 0
	const maxDepth = 40
	const maxVisited = 200000
	const batch = 1024
	var walk func(rel string, depth int) error
	walk = func(rel string, depth int) error {
		if truncated || depth > maxDepth {
			return nil
		}
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		f, err := root.OpenFile(rel, openDirFlags, 0)
		if err != nil {
			return nil // unreadable directory: skip
		}
		defer f.Close()
		for {
			des, err := f.ReadDir(batch)
			for _, de := range des {
				visited++
				if visited > maxVisited {
					truncated = true
					return nil
				}
				name := de.Name()
				if isGitName(name) {
					continue
				}
				child := name
				if rel != "." {
					child = rel + "/" + name
				}
				switch t := de.Type(); {
				case t.IsDir():
					if werr := walk(child, depth+1); werr != nil {
						return werr
					}
					if truncated {
						return nil
					}
				case t.IsRegular():
					if len(files) >= limit {
						truncated = true
						return nil
					}
					files = append(files, child)
				case t&fs.ModeSymlink != 0:
					// A symlink to a regular file inside the root is a findable file; a symlink to
					// a directory is not entered, so the walk cannot leave the root or loop.
					if st, serr := root.Stat(child); serr == nil && st.Mode().IsRegular() {
						if len(files) >= limit {
							truncated = true
							return nil
						}
						files = append(files, child)
					}
				}
			}
			if err != nil {
				break // io.EOF or a read error ends this directory
			}
		}
		return nil
	}
	if err := walk(".", 0); err != nil {
		if ctx != nil && ctx.Err() != nil {
			return files, true, nil // cancelled: return what we have, marked truncated
		}
		return nil, false, err
	}
	return files, truncated, nil
}

// matchFiles ranks files against a query: a case-insensitive substring match ranks above a
// subsequence match, a match in the file name above one only in the directory, and shorter
// paths above longer. An empty query lists the files in path order.
func matchFiles(files []string, query string, scope string, gitRoot bool, truncated bool) *findView {
	v := &findView{Query: query, Scope: scope, Results: []findResult{}, Git: gitRoot, Truncated: truncated}
	q := strings.ToLower(strings.TrimSpace(query))
	type scored struct {
		path  string
		score int
	}
	var hits []scored
	for _, p := range files {
		lp := strings.ToLower(p)
		base := lp[strings.LastIndexByte(lp, '/')+1:]
		score, ok := scorePath(lp, base, q)
		if !ok {
			continue
		}
		hits = append(hits, scored{p, score})
	}
	v.Total = len(hits)
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		if len(hits[i].path) != len(hits[j].path) {
			return len(hits[i].path) < len(hits[j].path)
		}
		return hits[i].path < hits[j].path
	})
	for i, h := range hits {
		if i >= maxFindResults {
			break
		}
		v.Results = append(v.Results, findResult{Path: h.path, Name: path.Base(h.path), Dir: path.Dir(h.path)})
	}
	for i := range v.Results {
		if v.Results[i].Dir == "." {
			v.Results[i].Dir = ""
		}
	}
	return v
}

// scorePath scores a path against a lowercased query; ok is false when it does not match.
func scorePath(lp, base, q string) (int, bool) {
	if q == "" {
		return 0, true
	}
	if i := strings.Index(base, q); i >= 0 {
		return 1000 - i*2 - (len(base) - len(q)), true // substring in the name: best
	}
	if i := strings.Index(lp, q); i >= 0 {
		return 500 - i, true // substring in the path
	}
	if subsequence(base, q) {
		return 200, true // fuzzy in the name
	}
	if subsequence(lp, q) {
		return 100, true // fuzzy in the path
	}
	return 0, false
}

// subsequence reports whether q's runes appear in s in order (rune-aware, for Unicode names).
func subsequence(s, q string) bool {
	if q == "" {
		return true
	}
	qr := []rune(q)
	i := 0
	for _, c := range s {
		if c == qr[i] {
			i++
			if i == len(qr) {
				return true
			}
		}
	}
	return false
}
