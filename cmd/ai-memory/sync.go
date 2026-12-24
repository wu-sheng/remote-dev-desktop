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
	"strings"
	"sync"
	"time"
)

type service struct {
	transfers sync.Mutex
	db        database
	mu        sync.RWMutex
	docs      map[string]string
	revision  string
	lastSync  time.Time
	slots     chan struct{}
	cache     string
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
		if !schedulePath(p) && !knowledgePath(p) {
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

// Keep one complete file per approved record. Never add an entire
// directory, and never interpret a missing database row as a Git deletion.
func backup(docs, previous map[string]string, removals ...proposal) error {
	root, err := os.OpenRoot("backup")
	if err != nil {
		return err
	}
	defer root.Close()
	var changed []string
	for p, text := range docs {
		if !knowledgePath(p) && !schedulePath(p) {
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
	}
	for _, p := range removals {
		if p.Action != "remove" || p.validate() != nil {
			return errors.New("invalid backup removal")
		}
		if _, ok := docs[p.Path]; ok {
			return errors.New("cannot remove a live record")
		}
		old, exists := previous[p.Path]
		if !exists {
			continue // A prior attempt committed the removal before a failed push.
		}
		if pointID(old) != p.Base {
			return errors.New("backup version differs from approved removal")
		}
		if err := root.Remove(p.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		changed = append(changed, p.Path)
	}
	if len(changed) > 0 {
		if _, err = git(append([]string{"-c", "user.name=AI Memory", "-c", "user.email=ai-memory@localhost", "commit", "--only", "-m", "Back up approved memory records", "--"}, changed...)...); err != nil {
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
	// Bootstrap from the trusted backup only before the first schedule import.
	// A missing individual policy must never fall back to a hand-edited Git file.
	count := 0
	for _, p := range schedulePaths {
		if _, ok := docs[p]; ok {
			count++
		}
	}
	_, auditLive := docs[auditRunbook]
	_, auditBackedUp := jobs[auditRunbook]
	if count == 0 && auditLive || count > 0 && (count != len(schedulePaths) || auditBackedUp && !auditLive) {
		return errors.New("incomplete Qdrant schedules, repair before dispatch")
	}
	for p, text := range jobs {
		previous[p] = text
	}
	var seed []document
	if count == 0 && len(jobs) > 0 {
		if _, err = scheduleRevision(jobs); err != nil {
			return err
		}
		for p, text := range jobs {
			seed = append(seed, document{p, text})
			docs[p] = text
		}
	}
	if err = s.db.saveAll(seed); err != nil {
		return err
	}
	for p, text := range previous {
		if _, ok := docs[p]; !ok && knowledgePath(p) {
			if err = s.db.save(document{p, text}); err != nil {
				return err
			}
			docs[p] = text
		}
	}
	if remoteErr == nil {
		approved, err := applyApproved(docs, s.db.saveAll)
		if err != nil {
			return err
		}
		// Commit and push explicit removals first so the next bootstrap
		// cannot restore them. Keep the approval until both stores agree.
		if err = backup(docs, previous, approved.removals...); err != nil {
			return err
		}
		if err = s.db.removeApproved(approved.removals); err != nil {
			return err
		}
		for _, path := range approved.files {
			if err = os.Remove(path); err != nil {
				return err
			}
		}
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
		at := time.Now()
		if s.cache != "" && (count > 0 || len(jobs) > 0) {
			if err = publishSchedules(s.cache, docs, at); err != nil {
				return err
			}
		}
		s.mu.Lock()
		s.lastSync = at.UTC()
		s.mu.Unlock()
	}
	return remoteErr
}

func (s *service) refresh() {
	for {
		s.expire(time.Now())
		delay := 5 * time.Minute
		if err := s.sync(); err != nil {
			log.Printf("sync failed: %v", err)
			delay = 30 * time.Second
		}
		time.Sleep(delay)
	}
}

type approvedBatch struct {
	files    []string
	removals []proposal
}

// Reject stale or competing edits independently of unrelated approved records.
// A retry after a successful write but failed push is idempotent.
func applyApproved(docs map[string]string, save func([]document) error) (approvedBatch, error) {
	entries, err := os.ReadDir("state/approved")
	if err != nil {
		return approvedBatch{}, err
	}
	var applied approvedBatch
	var batch []document
	counts := map[string]int{}
	candidates := map[string]proposal{}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join("state/approved", entry.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			return approvedBatch{}, err
		}
		var p proposal
		if json.Unmarshal(data, &p) != nil || entry.Name() != pointID(string(data))+".json" || p.validate() != nil {
			return approvedBatch{}, fmt.Errorf("invalid approval %s", entry.Name())
		}
		candidates[path] = p
		counts[p.Path]++
	}
	for path, p := range candidates {
		prev, exists := docs[p.Path]
		base := "new"
		if exists {
			base = pointID(prev)
		}
		if p.Text != prev && (p.Base != base || counts[p.Path] > 1 || schedulePath(p.Path) && !exists && !canAddSchedule(p.Path, docs)) {
			if err := os.MkdirAll("state/conflicts", 0700); err != nil {
				return approvedBatch{}, err
			}
			if err := os.Rename(path, filepath.Join("state/conflicts", filepath.Base(path))); err != nil {
				return approvedBatch{}, err
			}
			log.Printf("approval needs review: %s", filepath.Base(path))
			continue
		}
		if p.Action == "remove" {
			applied.removals = append(applied.removals, p)
		} else if prev != p.Text {
			batch = append(batch, p.document)
		}
		applied.files = append(applied.files, path)
	}
	if err = save(batch); err != nil {
		return approvedBatch{}, err
	}
	for _, d := range batch {
		docs[d.Path] = d.Text
	}
	for _, p := range applied.removals {
		delete(docs, p.Path)
	}
	return applied, nil
}
