package filegateway

import (
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// CleanupResult is the answer of POST /control/cleanup: aggregate counts only, every field
// a nonnegative integer (the file-gateway CLI accepts nothing else and adds "dry_run" itself).
// A count is of entries removed, or with dry_run of entries that would be; an entry that could
// not be removed, and a storage directory that could not be listed safely, count as failed.
type CleanupResult struct {
	Expired       int `json:"expired"`        // expired transfers removed
	StaleStaging  int `json:"stale_staging"`  // download snapshots never published
	PartialFiles  int `json:"partial_files"`  // abandoned incomplete uploads
	Orphans       int `json:"orphans"`        // directories or metadata without a transfer
	SkippedActive int `json:"skipped_active"` // due, but a data transfer is in progress
	Failed        int `json:"failed"`         // due, but could not be removed or listed
}

func (g *gateway) cleanupHandler(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	dry := false
	if v, ok := q["dry_run"]; ok {
		if len(v) != 1 || v[0] != "1" || len(q) != 1 {
			writeErr(w, http.StatusBadRequest, "invalid query")
			return
		}
		dry = true
	} else if len(q) != 0 {
		writeErr(w, http.StatusBadRequest, "invalid query")
		return
	}
	writeJSON(w, http.StatusOK, g.cleanup(dry))
}

// cleanup removes expired transfers, stale staging snapshots, abandoned partial files and
// orphaned storage entries; with dry it only counts them. The storage directories are opened
// and listed without following symlinks, and every entry is removed through its parent's
// descriptor, so a storage directory replaced by a symlink is never listed or deleted through.
func (g *gateway) cleanup(dry bool) CleanupResult {
	g.mu.Lock()
	defer g.mu.Unlock()
	var res CleanupResult
	now := g.now()
	// drop removes the metadata by path; with meta replaced (a symlink, say) no record is
	// dropped, so nothing is deleted through it. drop itself refuses unsafe directories.
	metaSafe := realDir(filepath.Join(g.root, "meta")) == nil
	for _, r := range g.recs {
		expired := g.expired(r)
		stale := r.Status == statusStaging && now.Sub(time.UnixMilli(r.CreatedAt)) >= g.lim.stagingMaxAge
		if !expired && !stale {
			continue
		}
		if r.busy > 0 {
			res.SkippedActive++
			continue
		}
		if !dry && (!metaSafe || g.drop(r) != nil) {
			res.Failed++
			continue
		}
		if expired {
			res.Expired++
		} else {
			res.StaleStaging++
		}
	}

	root, err := os.OpenRoot(g.root)
	if err != nil {
		res.Failed++
		return res
	}
	defer root.Close()
	// gone removes name in dir and counts it in *n, or as failed if it cannot be removed.
	gone := func(dir *os.Root, name string, n *int) bool {
		if !dry {
			if err := removeIn(dir, name, 0); err != nil && !errors.Is(err, fs.ErrNotExist) {
				res.Failed++
				return false
			}
		}
		(*n)++
		return true
	}

	g.cleanDir(root, "partial", &res, func(d *os.Root, e fs.DirEntry) {
		if !g.partials[e.Name()] {
			gone(d, e.Name(), &res.PartialFiles)
		}
	})
	g.cleanDir(root, "meta", &res, func(d *os.Root, e fs.DirEntry) {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if r := g.recs[id]; !ok || r == nil || r.ID != id {
			gone(d, e.Name(), &res.Orphans)
		}
	})
	g.cleanDir(root, "inbox", &res, func(d *os.Root, e fs.DirEntry) {
		if r := g.recs[e.Name()]; r == nil || r.SessionID != "" || !e.IsDir() {
			gone(d, e.Name(), &res.Orphans)
		}
	})
	g.cleanDir(root, "sessions", &res, func(sessions *os.Root, s fs.DirEntry) {
		if !s.IsDir() { // a file, symlink or special file: removed itself, never followed
			gone(sessions, s.Name(), &res.Orphans)
			return
		}
		left, failedBefore := 0, res.Failed
		g.cleanDir(sessions, s.Name(), &res, func(d *os.Root, e fs.DirEntry) {
			if r := g.recs[e.Name()]; r == nil || r.SessionID != s.Name() || !e.IsDir() {
				if !gone(d, e.Name(), &res.Orphans) {
					left++
				}
			} else {
				left++
			}
		})
		if left == 0 && res.Failed == failedBefore && !dry {
			// Only when empty; Remove never follows a symlink put in its place.
			if err := sessions.Remove(s.Name()); err != nil && !errors.Is(err, fs.ErrNotExist) {
				res.Failed++
			}
		}
	})
	return res
}

// cleanDir opens name in parent as a real directory (not a symlink, and the directory
// examined is the one opened), lists it and calls fn for each entry with the directory's
// own handle. A directory that cannot be opened safely, or listed in full, counts as failed;
// the entries listed before a read error are still handled.
func (g *gateway) cleanDir(parent *os.Root, name string, res *CleanupResult, fn func(*os.Root, fs.DirEntry)) {
	dir, err := openSubdir(parent, name)
	if err != nil {
		res.Failed++
		return
	}
	defer dir.Close()
	f, err := dir.Open(".")
	if err != nil {
		res.Failed++
		return
	}
	ents, err := f.ReadDir(-1)
	f.Close()
	if err != nil {
		res.Failed++
	}
	for _, e := range ents {
		fn(dir, e)
	}
}
