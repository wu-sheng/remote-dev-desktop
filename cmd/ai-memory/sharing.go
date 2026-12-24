package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/wu-sheng/remote-dev-desktop/internal/memorychange"
)

// Scope is a single optional metadata line on approved Markdown. A restricted
// global record is shared once across the explicitly listed repos or jobs.
const scopePrefix = "<!-- memory "

type scope struct {
	Tasks []string `json:"tasks"`
	Repos []string `json:"repos"`
	Jobs  []string `json:"jobs"`
}

func parseScope(text string) (scope, error) {
	var s scope
	first, _, _ := strings.Cut(text, "\n")
	if !strings.HasPrefix(first, scopePrefix) {
		return s, nil
	}
	raw, ok := strings.CutSuffix(strings.TrimSpace(first), " -->")
	bad := errors.New("invalid memory scope")
	if !ok {
		return s, bad
	}
	raw = strings.TrimPrefix(raw, scopePrefix)
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if !json.Valid([]byte(raw)) || dec.Decode(&s) != nil || len(s.Tasks)+len(s.Repos)+len(s.Jobs) == 0 {
		return s, bad
	}
	for _, v := range s.Tasks {
		if !name.MatchString(v) {
			return s, bad
		}
	}
	for _, v := range s.Repos {
		if !repoName.MatchString(v) {
			return s, bad
		}
	}
	for _, v := range s.Jobs {
		if !jobFile.MatchString(v + "/RUNBOOK.md") {
			return s, bad
		}
	}
	return s, nil
}

func contains(values []string, v string) bool {
	for _, item := range values {
		if strings.EqualFold(item, v) {
			return true
		}
	}
	return false
}

func selected(docs map[string]string, a arguments) []string {
	paths := []string{}
	for path, body := range docs {
		if !knowledgePath(path) {
			if a.Job != "" {
				if path == "repositories.csv" || strings.HasPrefix(path, a.Job+"/") {
					paths = append(paths, path)
				}
			} else if a.Task == "" && (a.Repo == "" || path == "repositories.csv") {
				paths = append(paths, path)
			}
			continue
		}
		// Retire the record from discovery and search, keeping its history and version.
		if body == memorychange.Retired {
			continue
		}
		s, err := parseScope(body)
		if err != nil {
			continue
		}
		if a.Task != "" && len(s.Tasks) > 0 && !contains(s.Tasks, a.Task) {
			continue
		}
		if a.Repo != "" || a.Job != "" {
			if len(s.Repos)+len(s.Jobs) > 0 {
				if !contains(s.Repos, a.Repo) && !contains(s.Jobs, a.Job) {
					continue
				}
			} else if !strings.HasPrefix(path, "knowledge/global/") &&
				(a.Repo == "" || !strings.HasPrefix(strings.ToLower(path), "knowledge/"+strings.ToLower(a.Repo)+"/")) {
				continue
			}
		}
		paths = append(paths, path)
	}
	sort.Strings(paths)
	return paths
}

type handoff struct {
	Repo     string    `json:"repo"`
	Task     string    `json:"task"`
	Text     string    `json:"text"`
	Revision string    `json:"revision"`
	Expires  time.Time `json:"expires"`
}

const handoffDir = "state/handoffs"
const retention = 7 * 24 * time.Hour

// One entry per work item. The service is the sole writer. Agents must
// acknowledge the revision they read to prevent lost updates during handoffs.
func (s *service) transfer(a arguments, write bool, now time.Time) (handoff, error) {
	var h handoff
	if !repoName.MatchString(a.Repo) || !name.MatchString(a.Task) {
		return h, errors.New("repo and specific task ID required")
	}
	s.transfers.Lock()
	defer s.transfers.Unlock()
	key := strings.ToLower(a.Repo + "/" + a.Task)
	path := filepath.Join(handoffDir, pointID(key)+".json")
	data, err := os.ReadFile(path)
	if err == nil {
		if err = json.Unmarshal(data, &h); err != nil {
			return h, err
		}
		if !h.Expires.After(now) {
			h = handoff{}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return h, err
	}
	if h.Revision == "" {
		h = handoff{Repo: a.Repo, Task: a.Task, Revision: "new"}
	}
	if !write {
		return h, nil
	}
	if a.Base != h.Revision {
		return h, errors.New("handoff changed: use memory_resume before writing")
	}
	if strings.TrimSpace(a.Text) == "" || len(a.Text) > 8192 {
		return h, errors.New("expected a handoff of 1 to 8192 bytes")
	}
	h.Text = a.Text
	h.Expires = now.UTC().Add(retention)
	h.Revision = pointID(fmt.Sprintf("%s/%s/%d/%s", key, a.Base, now.UnixNano(), a.Text))
	if err = os.MkdirAll(handoffDir, 0700); err != nil {
		return h, err
	}
	data, err = json.Marshal(h)
	if err != nil {
		return h, err
	}
	f, err := os.CreateTemp(handoffDir, ".new-*")
	if err != nil {
		return h, err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	closeErr := f.Close()
	if err != nil {
		return h, err
	}
	if closeErr != nil {
		return h, closeErr
	}
	return h, os.Rename(f.Name(), path)
}

func (s *service) expire(now time.Time) {
	s.transfers.Lock()
	defer s.transfers.Unlock()
	entries, err := os.ReadDir(handoffDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Print(err)
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || (!strings.HasSuffix(entry.Name(), ".json") && !strings.HasPrefix(entry.Name(), ".new-")) {
			continue
		}
		info, err := entry.Info()
		if err == nil && !info.ModTime().Add(retention).After(now) {
			if err = os.Remove(filepath.Join(handoffDir, entry.Name())); err != nil {
				log.Print(err)
			}
		}
	}
}
