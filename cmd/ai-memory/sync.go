package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type service struct {
	db       database
	mu       sync.RWMutex
	docs     map[string]string
	revision string
	lastSync time.Time
	slots    chan struct{}
}

func git(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = "backup"
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return string(out), nil
}

// Read Git objects, never the desktop worktree, agent state or reports.
func sources() (map[string]string, map[string]string, error) {
	files, err := git("ls-tree", "-rz", "--name-only", "HEAD")
	if err != nil {
		return nil, nil, err
	}
	jobs, knowledge := map[string]string{}, map[string]string{}
	for _, p := range strings.Split(files, "\x00") {
		if p != "repositories.csv" && !jobFile.MatchString(p) && !knowledgePath(p) {
			continue
		}
		text, err := git("show", "HEAD:"+p)
		if err != nil {
			return nil, nil, err
		}
		if knowledgePath(p) {
			knowledge[p] = text
		} else {
			jobs[p] = text
		}
	}
	return jobs, knowledge, nil
}

// Keep one complete Markdown file per approved record. Never add an entire
// directory, and never interpret a missing database row as a Git deletion.
func backup(docs, previous map[string]string) error {
	root, err := os.OpenRoot("backup")
	if err != nil {
		return err
	}
	defer root.Close()
	var changed []string
	for p, text := range docs {
		if !knowledgePath(p) {
			return errors.New("unsafe document path")
		}
		if previous[p] == text {
			continue
		}
		dir := "."
		for _, part := range strings.Split(filepath.Dir(p), "/") {
			dir = filepath.Join(dir, part)
			if err := root.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
				return err
			}
			info, err := root.Lstat(dir)
			if err != nil || !info.IsDir() {
				return errors.New("invalid backup directory")
			}
		}
		if info, err := root.Lstat(p); err == nil && !info.Mode().IsRegular() {
			return errors.New("invalid backup file")
		}
		f, err := root.OpenFile(p, os.O_WRONLY|os.O_TRUNC|os.O_CREATE, 0600)
		if err != nil {
			return err
		}
		_, err = f.WriteString(text)
		closeErr := f.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		changed = append(changed, p)
	}
	if len(changed) > 0 {
		if _, err = git(append([]string{"add", "-f", "--"}, changed...)...); err != nil {
			return err
		}
		if _, err = git(append([]string{"-c", "user.name=AI Memory", "-c", "user.email=ai-memory@localhost", "commit", "--only", "-m", "Back up approved engineering knowledge", "--"}, changed...)...); err != nil {
			return err
		}
	}
	rev, err := git("rev-list", "--count", "origin/main..HEAD")
	if err != nil {
		return err
	}
	if strings.TrimSpace(rev) != "0" {
		_, err = git("push", "origin", "HEAD:main")
	}
	return err
}

func (s *service) sync() error {
	// An offline refresh may use the last good checkout. Leave pending
	// approvals untouched until the remote can be checked again.
	_, remoteErr := git("fetch", "--quiet", "origin", "main")
	if remoteErr == nil {
		if _, err := git("merge", "--ff-only", "--quiet", "origin/main"); err != nil {
			return err
		}
	}
	jobs, previous, err := sources()
	if err != nil {
		return err
	}
	if _, err = s.db.ensure(records, object{}); err != nil {
		return err
	}
	docs, err := s.db.documents()
	if err != nil {
		return err
	}
	// Restore missing records idempotently, including after an interrupted import.
	for p, text := range previous {
		if _, ok := docs[p]; !ok {
			if err = s.db.save(document{p, text}); err != nil {
				return err
			}
			docs[p] = text
		}
	}
	var approved []string
	if remoteErr == nil {
		entries, err := os.ReadDir("state/approved")
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".json") {
				continue
			}
			path := filepath.Join("state/approved", entry.Name())
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			var d document
			if err = json.Unmarshal(data, &d); err != nil {
				return err
			}
			if err = s.db.save(d); err != nil {
				return err
			}
			docs[d.Path] = d.Text
			approved = append(approved, path)
		}
		remoteErr = backup(docs, previous)
		if remoteErr == nil {
			for _, path := range approved {
				if err = os.Remove(path); err != nil {
					return err
				}
			}
		}
	}
	for p, text := range jobs {
		docs[p] = text
	}
	data, err := json.Marshal(docs)
	if err != nil {
		return err
	}
	rev := fmt.Sprintf("%x", sha256.Sum256(data))
	created, err := s.db.ensure(passages, object{"size": 384, "distance": "Cosine"})
	if err != nil {
		return err
	}
	s.mu.RLock()
	current := s.revision
	s.mu.RUnlock()
	if created || current != rev {
		if err = s.db.index(docs, rev); err != nil {
			return err
		}
		s.mu.Lock()
		s.docs = docs
		s.revision = rev
		s.mu.Unlock()
		log.Printf("indexed %d documents at %.12s", len(docs), rev)
		if err = s.db.call("POST", passages+"/points/delete?wait=true", object{"filter": object{"must_not": []object{equal("revision", rev)}}}, nil); err != nil {
			return err
		}
	}
	if remoteErr == nil {
		s.mu.Lock()
		s.lastSync = time.Now().UTC()
		s.mu.Unlock()
	}
	return remoteErr
}

func (s *service) refresh() {
	for {
		delay := 5 * time.Minute
		if err := s.sync(); err != nil {
			log.Printf("sync failed: %v", err)
			delay = 30 * time.Second
		}
		time.Sleep(delay)
	}
}

func applicable(docs map[string]string, repo, job string) []string {
	paths := []string{}
	for path := range docs {
		if repo == "" && job == "" || strings.HasPrefix(path, "knowledge/global/") ||
			(repo != "" && strings.HasPrefix(path, "knowledge/"+repo+"/")) ||
			(job != "" && strings.HasPrefix(path, job+"/")) || path == "repositories.csv" {
			paths = append(paths, path)
		}
	}
	sort.Strings(paths)
	return paths
}
