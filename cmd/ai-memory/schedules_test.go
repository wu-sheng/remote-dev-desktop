package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const exampleCSV = "order,repository,branch,approval,reviewers\n1,apache/skywalking,master,yes,\"user1,user2\"\n"
const examplePolicy = `{"CONTAINER_AGE":48,"IMAGE_AGE_DAYS":30,"IMAGE_CAP_GB":50,"IMAGE_CAP_AGE_DAYS":3,"BUILD_CACHE_AGE":72,"NETWORK_AGE":24,"TMP_AGE_DAYS":3,"LOG_AGE_DAYS":14,"GO_BUILD_CAP_GB":30,"LOW_FREE_PCT":20,"BUSY_HOURS":12,"AOE_CLOSED_DAYS":2}`

func schedules() map[string]string {
	docs := map[string]string{}
	for _, p := range schedulePaths {
		docs[p] = "Instructions for " + p
	}
	docs["repositories.csv"] = exampleCSV
	docs["cleanup/policy.json"] = examplePolicy
	return docs
}

func TestScheduleValidation(t *testing.T) {
	for _, p := range []string{"cleanup/JOB.md", "cleanup/run.sh", "sw-cve-fixer/state.json", "sw-gha-watcher/systemd/foo.timer", "sw-graalvm-sync/WATCH.md", "../repositories.csv", "sw-cve-fixer/reports/note.md"} {
		if validateDocument(document{p, "unsafe"}) == nil {
			t.Fatal(p)
		}
	}
	for _, bad := range []string{"", strings.Replace(exampleCSV, "user1", "wu-sheng", 1), strings.Replace(exampleCSV, "master", "-cmd", 1), strings.Replace(exampleCSV, "yes", "allow", 1), strings.Replace(exampleCSV, "apache", "example", 1), exampleCSV + "2,apache/skywalking,main,no,x\n", exampleCSV + "2,apache/extra\n"} {
		if validateRepositories(bad) == nil {
			t.Fatal(bad)
		}
	}
	for _, bad := range []string{"{}", "null", examplePolicy + "[]", strings.Replace(examplePolicy, "48", "0", 1), strings.Replace(examplePolicy, "48", "48,\"CONTAINER_AGE\":49", 1), strings.Replace(examplePolicy, "20", "101", 1)} {
		if validatePolicy(bad) == nil {
			t.Fatal(bad)
		}
	}
}

func TestScheduleCache(t *testing.T) {
	docs := schedules()
	dir := t.TempDir()
	now := time.Now()
	const path = "sw-cve-fixer/JOB.md"
	if err := publishSchedules(dir, docs, now); err != nil {
		t.Fatal(err)
	}
	read := func() string {
		data, err := os.ReadFile(filepath.Join(dir, "current.json"))
		var m struct{ Revision string }
		if err != nil || json.Unmarshal(data, &m) != nil || len(m.Revision) != 64 {
			t.Fatal(err, string(data))
		}
		return filepath.Join(dir, m.Revision, path)
	}
	old := read()
	f, err := os.Stat(old)
	if err != nil || f.Mode().Perm() != 0440 {
		t.Fatal(err, f)
	}
	docs[path] = "updated"
	if err := publishSchedules(dir, docs, now); err != nil {
		t.Fatal(err)
	}
	current := read()
	data, _ := os.ReadFile(old)
	if current == old || string(data) != "Instructions for "+path {
		t.Fatal("lost previous pin")
	}
	delete(docs, "cleanup/policy.json")
	if publishSchedules(dir, docs, now) == nil || current != read() {
		t.Fatal("partial generation published")
	}
}

func TestScheduleApprovals(t *testing.T) {
	fixture(t)
	docs := schedules()
	s := service{docs: docs, revision: "snapshot"}
	const path = "sw-cve-fixer/JOB.md"
	for _, base := range []string{"", "wrong", "new"} {
		if _, err := s.call("memory_propose", arguments{Path: path, Text: "unsafe", Base: base}); err == nil {
			t.Fatal(base)
		}
	}
	approve := func(p, text string) {
		result, err := s.call("memory_propose", arguments{Path: p, Text: text, Base: pointID(docs[p])})
		if err != nil {
			t.Fatal(err)
		}
		file := strings.TrimPrefix(result.(string), "Pending human review: ") + ".json"
		if err = os.Rename("state/pending/"+file, "state/approved/"+file); err != nil {
			t.Fatal(err)
		}
	}
	approve(path, "one")
	approve(path, "two")
	approve("cleanup/RUNBOOK.md", "three")
	docs["cleanup/RUNBOOK.md"] = "newer"
	approve("sw-gha-watcher/JOB.md", "four")
	if _, err := applyApproved(docs, func([]document) error { return errors.New("offline") }); err == nil {
		t.Fatal("missing error")
	}
	if docs["sw-gha-watcher/JOB.md"] == "four" {
		t.Fatal("uncommitted update visible")
	}
	got, err := applyApproved(docs, func(batch []document) error {
		if len(batch) != 1 || batch[0].Text != "four" {
			t.Fatal(batch)
		}
		return nil
	})
	conflicts, _ := os.ReadDir("state/conflicts")
	if err != nil || len(got.files) != 1 || len(conflicts) != 3 || docs[path] != "Instructions for "+path || docs["cleanup/RUNBOOK.md"] != "newer" {
		t.Fatal(got, err)
	}
	if err = backup(docs, nil); err != nil {
		t.Fatal(err)
	}
	jobs, _, err := sources()
	if err != nil || len(jobs) != len(schedulePaths) || jobs["sw-gha-watcher/JOB.md"] != "four" {
		t.Fatal(err, jobs)
	}
}

func TestOptionalAuditSchedule(t *testing.T) {
	fixture(t)
	docs := schedules()
	s := service{docs: docs, revision: "snapshot"}
	old, err := scheduleRevision(docs)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := publishSchedules(dir, docs, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"memory-audit/JOB.md", "memory-audit/WATCH.md", "memory-audit/state.json", "memory-audit/run.sh"} {
		if _, err := s.call("memory_propose", arguments{Path: p, Text: "run", Base: "new"}); err == nil {
			t.Fatal(p)
		}
	}
	a := arguments{Path: auditRunbook, Text: "report only", Base: "new"}
	empty := service{docs: map[string]string{}, revision: "empty"}
	if _, err := empty.call("memory_propose", a); err == nil {
		t.Fatal("missing baseline")
	}
	result, err := s.call("memory_propose", a)
	if err != nil {
		t.Fatal(err)
	}
	file := strings.TrimPrefix(result.(string), "Pending human review: ") + ".json"
	if err = os.Rename("state/pending/"+file, "state/approved/"+file); err != nil {
		t.Fatal(err)
	}
	if _, err = applyApproved(docs, func([]document) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err = s.call("memory_propose", a); err == nil {
		t.Fatal("reused new base")
	}
	if _, err = s.call("memory_context", arguments{Job: "memory-audit"}); err != nil {
		t.Fatal(err)
	}
	if err = publishSchedules(dir, docs, time.Now()); err != nil {
		t.Fatal(err)
	}
	version, err := scheduleRevision(docs)
	if err != nil || version == old {
		t.Fatal("missing audit generation", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, version, auditRunbook))
	if err != nil || string(data) != a.Text {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(dir, old, auditRunbook)); !os.IsNotExist(err) {
		t.Fatal("old snapshot changed")
	}
	if err = backup(docs, nil); err != nil {
		t.Fatal(err)
	}
	jobs, _, err := sources()
	if err != nil || jobs[auditRunbook] != a.Text {
		t.Fatal("restore", err)
	}
}
