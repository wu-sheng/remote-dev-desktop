package codeview

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
)

// aoeSession is what the code view needs of an aoe session record: its directory is the
// session's primary root.
type aoeSession struct {
	ID        string
	Title     string
	Group     string   // group_path: AoE's group, "" when ungrouped
	Archived  bool     // archived in AoE (still listed: the code view shows its code)
	Path      string   // project_path: where the session's agent works
	Worktrees []string // physical checkouts, in AoE workspace order
}

// sessionIDPattern is the shape of an aoe session id (aoe's are 16 hex digits).
var sessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// aoeSessions reads aoe's session records (profiles/*/sessions.json next to its config),
// again only when a file changed. Trashed sessions are left out.
type aoeSessions struct {
	config string

	mu    sync.Mutex
	files map[string]aoeFile
}

type aoeFile struct {
	stamp    string
	sessions map[string]aoeSession
}

func (a *aoeSessions) find(id string) (aoeSession, bool) {
	if !sessionIDPattern.MatchString(id) || a.config == "" {
		return aoeSession{}, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.refresh()
	for _, f := range a.files {
		if s, ok := f.sessions[id]; ok {
			return s, true
		}
	}
	return aoeSession{}, false
}

// refresh updates the index with the caller holding mu.
func (a *aoeSessions) refresh() {
	if a.files == nil {
		a.files = map[string]aoeFile{}
	}
	paths, _ := filepath.Glob(filepath.Join(filepath.Dir(a.config), "profiles", "*", "sessions.json"))
	present := map[string]bool{}
	for _, p := range paths {
		present[p] = true
		fi, err := os.Stat(p)
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		st := fileStamp(fi)
		if f, ok := a.files[p]; ok && f.stamp == st {
			continue
		}
		if m, err := readAOEFile(p); err == nil {
			a.files[p] = aoeFile{stamp: st, sessions: m}
		} // a file being rewritten keeps its last good contents
	}
	for p := range a.files {
		if !present[p] {
			delete(a.files, p)
		}
	}
}

type sessionLabel struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// list only reads session metadata. Worktree discovery happens when a session is opened.
func (a *aoeSessions) list() []sessionLabel {
	a.mu.Lock()
	defer a.mu.Unlock()
	labels := []sessionLabel{}
	if a.config == "" {
		return labels
	}
	a.refresh()
	seen := make(map[string]bool)
	for _, profile := range a.files {
		for _, session := range profile.sessions {
			if seen[session.ID] || !sessionIDPattern.MatchString(session.ID) {
				continue
			}
			seen[session.ID] = true
			labels = append(labels, sessionLabel{ID: session.ID, Title: session.Title})
		}
	}
	sort.Slice(labels, func(i, j int) bool {
		if labels[i].Title == labels[j].Title {
			return labels[i].ID < labels[j].ID
		}
		return labels[i].Title < labels[j].Title
	})
	return labels
}

func readAOEFile(path string) (map[string]aoeSession, error) {
	b, err := readSmall(path, 256<<20)
	if err != nil {
		return nil, err
	}
	var recs []struct {
		ID          string `json:"id"`
		Title       string `json:"title"`
		ProjectPath string `json:"project_path"`
		GroupPath   string `json:"group_path"`
		ArchivedAt  string `json:"archived_at"`
		TrashedAt   string `json:"trashed_at"`
		Workspace   struct {
			Repos []struct {
				WorktreePath string `json:"worktree_path"`
			} `json:"repos"`
		} `json:"workspace_info"`
	}
	if err := json.Unmarshal(b, &recs); err != nil {
		return nil, err
	}
	m := make(map[string]aoeSession, len(recs))
	for _, r := range recs {
		if r.ID == "" || r.TrashedAt != "" {
			continue
		}
		s := aoeSession{ID: r.ID, Title: r.Title, Group: r.GroupPath, Archived: r.ArchivedAt != "", Path: r.ProjectPath}
		for _, repo := range r.Workspace.Repos {
			if filepath.IsAbs(repo.WorktreePath) {
				s.Worktrees = append(s.Worktrees, repo.WorktreePath)
			}
		}
		m[r.ID] = s
	}
	return m, nil
}
