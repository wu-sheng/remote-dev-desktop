package main

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// History comes only from the service's backup clone. A commit time is not a
// push time. A fetch, an unpushed commit or a routine check is not a push.
type historyEntry struct {
	Commit  string         `json:"commit"`
	Created time.Time      `json:"created"`
	Synced  *time.Time     `json:"synced,omitempty"`
	Changes []recordChange `json:"changes"`
}
type recordChange struct {
	Path   string `json:"path"`
	Action string `json:"action"`
}

var githubOrigin = regexp.MustCompile(`^(?:git@github\.com:|https://github\.com/|ssh://git@github\.com/)([a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+)$`)
var hashPattern = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
var pushLine = regexp.MustCompile(`^([0-9a-f]+) refs/remotes/origin/main@\{([0-9]+)\} update by push$`)

func parseHistory(log, reflog string) ([]historyEntry, error) {
	pushed := map[string]time.Time{}
	for _, line := range strings.Split(reflog, "\n") {
		m := pushLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		if n, err := strconv.ParseInt(m[2], 10, 64); err == nil {
			pushed[m[1]] = time.Unix(n, 0).UTC()
		}
	}
	events := []historyEntry{}
	// -z reports each name as one field. Never return commit messages, account
	// details or the contents of a record, even for a mixed commit.
	fields := strings.Split(strings.TrimSuffix(log, "\x00"), "\x00")
	var entry historyEntry
	finish := func() {
		if len(entry.Changes) > 0 {
			events = append(events, entry)
		}
	}
	for i := 0; i+1 < len(fields); i += 2 {
		key, value := strings.TrimPrefix(fields[i], "\n"), fields[i+1]
		if hashPattern.MatchString(key) {
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				return nil, errors.New("invalid backup time")
			}
			finish()
			entry = historyEntry{Commit: key, Created: time.Unix(n, 0).UTC()}
			if t, ok := pushed[key]; ok {
				entry.Synced = &t
			}
			continue
		}
		if entry.Commit == "" || !knowledgePath(value) && !schedulePath(value) {
			continue
		}
		action := map[string]string{"A": "Added", "M": "Updated", "D": "Removed"}[key]
		if action == "" {
			continue
		}
		entry.Changes = append(entry.Changes, recordChange{value, action})
	}
	finish()
	return events, nil
}

func backupHistory() (object, error) {
	raw, err := git("log", "--format=%H%x00%ct", "--name-status", "-z", "--no-renames", "--first-parent", "-100",
		"--author=AI Memory <ai-memory@localhost>", "--grep=^Back up approved memory records$", "--grep=^Back up approved engineering knowledge$", "origin/main", "--")
	if err != nil {
		return nil, errors.New("backup history is unavailable")
	}
	reflog, _ := git("reflog", "show", "--format=%H %gD %gs", "--date=unix", "-500", "origin/main")
	events, err := parseHistory(raw, reflog)
	if err != nil {
		return nil, err
	}
	remote, _ := git("remote", "get-url", "origin")
	repo := ""
	if m := githubOrigin.FindStringSubmatch(strings.TrimSuffix(strings.TrimSpace(remote), ".git")); m != nil && repoName.MatchString(m[1]) {
		repo = m[1]
	}
	return object{"events": events, "repository": repo}, nil
}
