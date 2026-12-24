package main

import (
	"crypto/sha256"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Only data can cross this boundary. Scripts, unit files and runtime state
// never become proposals or Qdrant records.
var schedulePaths = []string{
	"cleanup/RUNBOOK.md", "cleanup/policy.json", "repositories.csv",
	"sw-cve-fixer/JOB.md", "sw-cve-fixer/RUNBOOK.md", "sw-cve-fixer/WATCH.md",
	"sw-gha-watcher/JOB.md", "sw-gha-watcher/RUNBOOK.md", "sw-gha-watcher/WATCH.md",
	"sw-graalvm-sync/JOB.md", "sw-graalvm-sync/RUNBOOK.md",
}

// The weekly audit has one self-contained trigger. Existing installations
// keep their exact snapshot digest until its first approved publication.
const auditRunbook = "memory-audit/RUNBOOK.md"

func schedulePath(path string) bool {
	return path == auditRunbook || slices.Contains(schedulePaths, path)
}

func activeSchedules(docs map[string]string) []string {
	if _, ok := docs[auditRunbook]; !ok {
		return schedulePaths
	}
	paths := append(slices.Clone(schedulePaths), auditRunbook)
	slices.Sort(paths)
	return paths
}

func canAddSchedule(path string, docs map[string]string) bool {
	if path != auditRunbook {
		return false
	}
	for _, p := range schedulePaths {
		if _, ok := docs[p]; !ok {
			return false
		}
	}
	return true
}

func validateDocument(d document) error {
	if !utf8.ValidString(d.Text) || strings.ContainsRune(d.Text, 0) || strings.TrimSpace(d.Text) == "" || len(d.Text) > 65536 {
		return errors.New("invalid or empty document (limit 64 KiB)")
	}
	if knowledgePath(d.Path) {
		_, err := parseScope(d.Text)
		return err
	}
	if !schedulePath(d.Path) {
		return errors.New("unsupported record path")
	}
	switch d.Path {
	case "repositories.csv":
		return validateRepositories(d.Text)
	case "cleanup/policy.json":
		return validatePolicy(d.Text)
	}
	return nil
}

var branchName = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_.-]*$`)
var reviewerName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]*$`)

func validateRepositories(text string) error {
	r := csv.NewReader(strings.NewReader(text))
	header, err := r.Read()
	if err != nil || !slices.Equal(header, []string{"order", "repository", "branch", "approval", "reviewers"}) {
		return errors.New("invalid repository header")
	}
	seen := map[string]bool{}
	found := false
	for i := 1; ; i++ {
		row, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("invalid repository row %d", i)
		}
		repo, branch := row[1], row[2]
		key := strings.ToLower(repo)
		if row[0] != strconv.Itoa(i) || seen[key] || !repoName.MatchString(repo) ||
			!(strings.HasPrefix(repo, "apache/") || strings.HasPrefix(repo, "SkyAPM/")) ||
			!branchName.MatchString(branch) || strings.Contains(branch, "..") || strings.HasSuffix(branch, ".") || strings.HasSuffix(branch, ".lock") ||
			!slices.Contains([]string{"yes", "no", "runtime"}, row[3]) {
			return fmt.Errorf("invalid repository row %d", i)
		}
		seen[key] = true
		found = found || repo == "apache/skywalking" || strings.HasPrefix(repo, "apache/skywalking-") && len(repo) > len("apache/skywalking-")
		for _, reviewer := range strings.Split(row[4], ",") {
			if !reviewerName.MatchString(reviewer) || strings.EqualFold(reviewer, "wu-sheng") {
				return fmt.Errorf("invalid reviewer in row %d", i)
			}
		}
	}
	if !found {
		return errors.New("no SkyWalking targets")
	}
	return nil
}

func validatePolicy(text string) error {
	limits := map[string]int{"CONTAINER_AGE": 87600, "IMAGE_AGE_DAYS": 3650, "IMAGE_CAP_GB": 100000, "IMAGE_CAP_AGE_DAYS": 3650, "BUILD_CACHE_AGE": 87600, "NETWORK_AGE": 87600, "TMP_AGE_DAYS": 3650, "LOG_AGE_DAYS": 3650, "GO_BUILD_CAP_GB": 100000, "LOW_FREE_PCT": 99, "BUSY_HOURS": 87600, "AOE_CLOSED_DAYS": 3650}
	dec := json.NewDecoder(strings.NewReader(text))
	if start, err := dec.Token(); err != nil || start != json.Delim('{') {
		return errors.New("expected cleanup policy object")
	}
	for dec.More() {
		token, err := dec.Token()
		key, ok := token.(string)
		var value int
		if err != nil || !ok || dec.Decode(&value) != nil || value < 1 || value > limits[key] {
			return errors.New("unknown, repeated or out of range cleanup setting")
		}
		delete(limits, key)
	}
	if len(limits) != 0 || !json.Valid([]byte(text)) {
		return errors.New("invalid or incomplete cleanup policy")
	}
	return nil
}

// Cache is outside both checkouts. The installer sets the parent setgid and
// grants the desktop group read/traverse only. Keep older generations pinned
// for long-running jobs. No time-based reuse of an unverified generation.
const scheduleCache = "/var/cache/ai-memory-schedules"

func scheduleRevision(docs map[string]string) (string, error) {
	h := sha256.New()
	for _, p := range activeSchedules(docs) {
		if err := validateDocument(document{p, docs[p]}); err != nil {
			return "", fmt.Errorf("%s: %w", p, err)
		}
		fmt.Fprintf(h, "%s %x\n", p, sha256.Sum256([]byte(docs[p])))
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func writeReadonly(path, text string) error {
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		return err
	}
	return os.Chmod(path, 0440)
}

func publishSchedules(root string, docs map[string]string, at time.Time) error {
	version, err := scheduleRevision(docs)
	if err != nil {
		return err
	}
	dst := filepath.Join(root, version)
	if _, err = os.Lstat(dst); os.IsNotExist(err) {
		tmp, err := os.MkdirTemp(root, ".building-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		for _, p := range activeSchedules(docs) {
			path := filepath.Join(tmp, p)
			if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				return err
			}
			if err = writeReadonly(path, docs[p]); err != nil {
				return err
			}
		}
		dirs := map[string]bool{".": true}
		for _, p := range activeSchedules(docs) {
			dirs[filepath.Dir(p)] = true
		}
		for dir := range dirs {
			if err = os.Chmod(filepath.Join(tmp, dir), 0750); err != nil {
				return err
			}
		}
		if err = os.Rename(tmp, dst); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	for _, p := range activeSchedules(docs) {
		data, err := os.ReadFile(filepath.Join(dst, p))
		if err != nil || string(data) != docs[p] {
			return fmt.Errorf("cache mismatch: %s", p)
		}
	}
	// Rename a complete manifest last. A reader sees a single generation.
	manifest, err := json.Marshal(object{"revision": version, "verified_at": at.Unix()})
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(root, ".manifest-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Close(); err != nil {
		return err
	}
	if err = writeReadonly(f.Name(), string(manifest)); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(root, "current.json"))
}
