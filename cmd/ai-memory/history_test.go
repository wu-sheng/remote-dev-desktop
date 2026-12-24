package main

import (
	"strings"
	"testing"
)

func TestHistoryOnlyBackedUpRecords(t *testing.T) {
	fixture(t)
	events := func() []historyEntry {
		t.Helper()
		data, err := backupHistory()
		if err != nil {
			t.Fatal(err)
		}
		return data["events"].([]historyEntry)
	}
	const path = "knowledge/global/safety.md"
	if _, err := propose(arguments{Path: path, Text: "pending"}); err != nil {
		t.Fatal(err)
	}
	if len(events()) != 0 {
		t.Fatal("draft or seed appeared in history")
	}
	if _, err := git("remote", "set-url", "--push", "origin", "../no-backup.git"); err != nil {
		t.Fatal(err)
	}
	docs := map[string]string{path: "approved", "cleanup/RUNBOOK.md": "new policy"}
	if err := backup(docs, nil); err == nil {
		t.Fatal("failed push expected")
	}
	if len(events()) != 0 {
		t.Fatal("incorrectly reported failed push as synced")
	}
	if _, err := git("remote", "set-url", "--push", "origin", "../remote.git"); err != nil {
		t.Fatal(err)
	}
	if err := backup(docs, docs); err != nil {
		t.Fatal(err)
	}
	got := events()
	if len(got) != 1 || got[0].Synced == nil || len(got[0].Changes) != 2 ||
		got[0].Changes[0] != (recordChange{"cleanup/RUNBOOK.md", "Updated"}) ||
		got[0].Changes[1] != (recordChange{path, "Added"}) {
		t.Fatalf("unexpected changes %+v", got)
	}
	if err := backup(docs, docs); err != nil || len(events()) != 1 {
		t.Fatal("no-op check added a sync", err)
	}
	if err := backup(map[string]string{path: "revised"}, docs); err != nil {
		t.Fatal(err)
	}
	got = events()
	if len(got) != 2 || got[0].Changes[0].Action != "Updated" || got[0].Commit == got[1].Commit {
		t.Fatal(got)
	}
}

func TestHistoryDoesNotInferPushFromFetch(t *testing.T) {
	hash := strings.Repeat("a", 40)
	raw := hash + "\x00100\x00\nA\x00knowledge/global/checks.md\x00A\x00cleanup/reports/private.md\x00A\x00state/pending/file.json\x00"
	entries, err := parseHistory(raw, hash+" refs/remotes/origin/main@{101} fetch origin main")
	if err != nil || len(entries) != 1 || entries[0].Synced != nil || len(entries[0].Changes) != 1 {
		t.Fatal(entries, err)
	}
}

func TestOnlyReviewedDeletionChangesBackup(t *testing.T) {
	fixture(t)
	const path = "knowledge/global/demo.md"
	stored := map[string]string{path: "old", "knowledge/global/keep.md": "other"}
	if err := backup(stored, nil); err != nil {
		t.Fatal(err)
	}
	if err := backup(nil, stored); err != nil {
		t.Fatal(err)
	}
	_, docs, err := sources()
	if err != nil || docs[path] != "old" {
		t.Fatal("missing row caused deletion", docs, err)
	}
	p := proposal{document: document{Path: path}, Base: pointID("wrong"), Action: "remove"}
	if err = backup(nil, docs, p); err == nil {
		t.Fatal("removed different backup version")
	}
	p.Base = pointID("old")
	if _, err = git("remote", "set-url", "--push", "origin", "../offline.git"); err != nil {
		t.Fatal(err)
	}
	if err = backup(nil, docs, p); err == nil {
		t.Fatal("failed push expected")
	}
	_, docs, err = sources()
	if _, ok := docs[path]; err != nil || ok || docs["knowledge/global/keep.md"] != "other" {
		t.Fatal("wrong local backup after deletion", docs, err)
	}
	if _, err = git("remote", "set-url", "--push", "origin", "../remote.git"); err != nil {
		t.Fatal(err)
	}
	if err = backup(nil, docs, p); err != nil {
		t.Fatal(err)
	}
	data, err := backupHistory()
	if err != nil {
		t.Fatal(err)
	}
	events := data["events"].([]historyEntry)
	if len(events) != 2 || len(events[0].Changes) != 1 || events[0].Changes[0] != (recordChange{path, "Removed"}) || events[0].Synced == nil {
		t.Fatal(events)
	}
}
