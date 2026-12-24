package main

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestScope(t *testing.T) {
	for _, bad := range []string{"knowledge/../../x.md", "knowledge/global/.git/data.md", "knowledge/owner/repo/../run.sh", "state.json", "reports/a.md", "knowledge/global/.env", "knowledge/global/run.sh", "knowledge/owner/repo/.git.md", "/etc/shadow"} {
		if knowledgePath(bad) {
			t.Fatal(bad)
		}
	}
	docs := map[string]string{"knowledge/global/review.md": "a", "knowledge/org/repo/review.md": "b", "knowledge/org/repo2/other.md": "c", "cleanup/RUNBOOK.md": "d", "sw-gha-watcher/JOB.md": "e", "repositories.csv": "f"}
	for p := range docs {
		if strings.HasPrefix(p, "knowledge/") && !knowledgePath(p) {
			t.Fatal(p)
		}
	}
	want := []string{"cleanup/RUNBOOK.md", "knowledge/global/review.md", "knowledge/org/repo/review.md", "repositories.csv"}
	if got := selected(docs, arguments{Repo: "org/repo", Job: "cleanup"}); !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
	s := &service{revision: "test", docs: docs}
	if _, err := s.call("memory_read", arguments{Path: "../secret"}); err == nil {
		t.Fatal("read outside map")
	}
	if _, err := s.call("memory_search", arguments{Job: "foo", Query: "a"}); err == nil {
		t.Fatal("unknown job")
	}
}
func TestSplit(t *testing.T) {
	text := strings.Repeat("测试 runbook\n", 300)
	parts := split(text)
	combined := parts[0]
	for _, part := range parts[1:] {
		combined += string([]rune(part)[60:])
	}
	if combined != text {
		t.Fatal("truncated runbook")
	}
}

func fixture(t *testing.T) {
	t.Helper()
	t.Chdir(t.TempDir())
	t.Setenv("HOME", t.TempDir())
	for _, dir := range []string{"state/pending", "state/approved", "backup/cleanup", "backup/cleanup/reports"} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for file, text := range map[string]string{"backup/cleanup/RUNBOOK.md": "housekeeping", "backup/cleanup/reports/report.md": "private", "backup/.gitignore": "*\n"} {
		if err := os.WriteFile(file, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-b", "main"}, {"init", "--bare", "-b", "main", "../remote.git"}, {"remote", "add", "origin", "../remote.git"}, {"add", "-f", "cleanup", ".gitignore"}, {"-c", "user.name=test", "-c", "user.email=test@localhost", "commit", "-m", "seed"}, {"push", "-u", "origin", "main"}} {
		if _, err := git(args...); err != nil {
			t.Fatal(err)
		}
	}
}
func TestBackup(t *testing.T) {
	fixture(t)
	a := arguments{Path: "knowledge/global/process.md", Text: "Stop only your own process."}
	id, err := propose(a)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := propose(a); err != nil || !strings.Contains(again, "Already pending") {
		t.Fatal(again, err)
	}
	jobs, previous, err := sources()
	if err != nil || len(previous) != 0 || len(jobs) != 1 || jobs["cleanup/RUNBOOK.md"] != "housekeeping" {
		t.Fatal(jobs, previous, err)
	}
	if err = backup(map[string]string{a.Path: a.Text}, previous); err != nil {
		t.Fatal(err)
	}
	_, got, err := sources()
	if err != nil || got[a.Path] != a.Text || len(got) != 1 {
		t.Fatal(got, err)
	}
	remote, err := git("diff", "--name-only", "origin/main^", "origin/main")
	if err != nil || strings.TrimSpace(remote) != a.Path {
		t.Fatal(remote, err)
	}
	if err = backup(map[string]string{"../bad": "x"}, previous); err == nil {
		t.Fatal(id)
	}
	if err = os.Symlink("global", "backup/knowledge/symlink"); err != nil {
		t.Fatal(err)
	}
	if err = backup(map[string]string{"knowledge/symlink/owner/x.md": "x"}, previous); err == nil {
		t.Fatal("symlink")
	}
}

// Optional integration test. Start a dedicated process on an ephemeral loopback
// port and use only a private temporary Git repository.
func TestDisposableQdrant(t *testing.T) {
	binary := os.Getenv("TEST_QDRANT")
	if binary == "" {
		t.Skip("set TEST_QDRANT to the absolute binary path")
	}
	fixture(t)
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	key := pointID(t.TempDir())
	config := fmt.Sprintf("telemetry_disabled: true\nservice:\n  host: 127.0.0.1\n  http_port: %d\n  grpc_port: null\n  api_key: %s\n", port, key)
	if err = os.WriteFile("test.yaml", []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(binary, "--config-path", filepath.Join(mustCWD(t), "test.yaml"))
	cmd.Stderr = os.Stderr
	cmd.Env = []string{"HOME=" + mustCWD(t)}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	db := database{fmt.Sprintf("http://127.0.0.1:%d", port), key, &http.Client{Timeout: 3 * time.Second}}
	for i := 0; i < 60; i++ {
		if _, err = db.ensure(records, object{}); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	d := document{"knowledge/org/repo/demo.md", "Code review guidance"}
	if err = db.save(d); err != nil {
		t.Fatal(err)
	}
	var seed []document
	for path, text := range schedules() {
		seed = append(seed, document{path, text})
	}
	if err = db.saveAll(seed); err != nil {
		t.Fatal(err)
	}
	docs, err := db.documents()
	if err != nil || docs[d.Path] != d.Text {
		t.Fatal(docs, err)
	}
	if err = backup(docs, nil); err != nil {
		t.Fatal(err)
	}
	if err = db.call("DELETE", records, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err = db.ensure(records, object{}); err != nil {
		t.Fatal(err)
	}
	jobs, stored, err := sources()
	for k, v := range jobs {
		stored[k] = v
	}
	if err != nil {
		t.Fatal(err)
	}
	for p, text := range stored {
		if err = db.save(document{p, text}); err != nil {
			t.Fatal(err)
		}
	}
	restored, err := db.documents()
	if err != nil || !reflect.DeepEqual(docs, restored) {
		t.Fatal(restored, err)
	}
	removal := proposal{document: document{Path: d.Path}, Action: "remove", Base: pointID(d.Text)}
	delete(restored, d.Path)
	if err = backup(restored, stored, removal); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = db.removeApproved([]proposal{removal}); err != nil {
			t.Fatal(err)
		}
	}
	current, err := db.documents()
	if err != nil || !reflect.DeepEqual(restored, current) {
		t.Fatal(current, err)
	}
	_, knowledge, err := sources()
	if _, exists := knowledge[d.Path]; err != nil || exists {
		t.Fatal("would restore deleted record", err)
	}
}
func mustCWD(t *testing.T) string {
	t.Helper()
	p, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestTaskSharing(t *testing.T) {
	docs := map[string]string{
		"knowledge/global/always.md":    "No scope.",
		"knowledge/global/shared.md":    `<!-- memory {"tasks":["review"],"repos":["org/a","org/b"]} -->`,
		"knowledge/org/a/design.md":     `<!-- memory {"tasks":["design"]} -->`,
		"knowledge/global/scheduled.md": `<!-- memory {"jobs":["sw-cve-fixer"]} -->`,
		"sw-cve-fixer/JOB.md":           "prompt",
		"cleanup/RUNBOOK.md":            "cleanup",
		"knowledge/global/invalid.md":   `<!-- memory {"repo":"wrong"} -->`,
	}
	for _, tc := range []struct {
		args arguments
		want []string
	}{
		{arguments{Repo: "ORG/A", Task: "review"}, []string{"knowledge/global/always.md", "knowledge/global/shared.md"}},
		{arguments{Repo: "org/b", Task: "review"}, []string{"knowledge/global/always.md", "knowledge/global/shared.md"}},
		{arguments{Repo: "org/c", Task: "review"}, []string{"knowledge/global/always.md"}},
		{arguments{Repo: "org/a", Task: "design"}, []string{"knowledge/global/always.md", "knowledge/org/a/design.md"}},
		{arguments{Job: "sw-cve-fixer"}, []string{"knowledge/global/always.md", "knowledge/global/scheduled.md", "sw-cve-fixer/JOB.md"}},
	} {
		if got := selected(docs, tc.args); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("got %v want %v", got, tc.want)
		}
	}
}
func TestHandoff(t *testing.T) {
	t.Chdir(t.TempDir())
	s := new(service)
	now := time.Now().UTC()
	a := arguments{Repo: "org/repo", Task: "pr-42", Base: "new", Text: "verified build, inspect rolling upgrades"}
	h, err := s.transfer(a, true, now)
	if err != nil || h.Revision == "new" {
		t.Fatal(h, err)
	}
	// A fresh daemon and a different client can read the same work item.
	s = new(service)
	got, err := s.transfer(arguments{Repo: "ORG/Repo", Task: "pr-42"}, false, now)
	if err != nil || got != h {
		t.Fatal(got, err)
	}
	if _, err = s.transfer(a, true, now); err == nil {
		t.Fatal("accepted stale update")
	}
	a.Base = h.Revision
	a.Text = "checked rolling upgrades"
	if _, err = s.transfer(a, true, now); err != nil {
		t.Fatal(err)
	}
	other, err := s.transfer(arguments{Repo: "org/other", Task: "pr-42"}, false, now)
	if err != nil || other.Text != "" {
		t.Fatal(other, err)
	}
	if _, err = s.transfer(arguments{Repo: "org/repo", Task: "../escape"}, false, now); err == nil {
		t.Fatal("invalid ID")
	}
	expired, err := s.transfer(a, false, now.Add(retention))
	if err != nil || expired.Revision != "new" || expired.Text != "" {
		t.Fatal(expired, err)
	}
	s.expire(now.Add(retention + time.Minute))
	entries, err := os.ReadDir(handoffDir)
	if err != nil || len(entries) != 0 {
		t.Fatal("expiry", entries, err)
	}
}

func TestMaintenanceGuidance(t *testing.T) {
	s := &service{revision: "test", docs: map[string]string{"knowledge/org/repo/architecture.md": "overview"}}
	init := s.handle(request{Method: "initialize"})["result"].(object)
	for _, args := range []arguments{{}, {Repo: "org/repo", Task: "implement"}, {Job: "cleanup"}} {
		result, err := s.call("memory_context", args)
		if err != nil {
			t.Fatal(err)
		}
		guide, ok := result.(object)["maintenance"].(string)
		if !ok || !strings.Contains(init["instructions"].(string), guide) {
			t.Fatal("context guidance missing from initialization")
		}
		for _, key := range []string{
			"principle", "historical evidence", "merge or approval", "current code",
			"features, components and versions", "conflicts", "prior reasoning", "what changed",
			"adding", "updates", "stabilized", "retiring", "human review", "Never self-approve", "Unattended",
		} {
			if !strings.Contains(guide, key) {
				t.Errorf("missing %q", key)
			}
		}
	}
}

func TestSchedulerSetupDiscovery(t *testing.T) {
	const path = "knowledge/global/scheduler-setup.md"
	s := &service{revision: "test", docs: map[string]string{
		path: `<!-- memory {"tasks":["schedule"]} -->`,
	}}
	for _, args := range []arguments{{Task: "schedule"}, {Repo: "org/new", Task: "schedule"}, {Job: "cleanup", Task: "schedule"}} {
		result, err := s.call("memory_context", args)
		if err != nil {
			t.Fatal(err)
		}
		ctx := result.(object)
		if !reflect.DeepEqual(ctx["documents"], []string{path}) || !strings.Contains(ctx["maintenance"].(string), path) {
			t.Fatalf("missing setup guidance for %+v", args)
		}
	}
	if _, err := s.call("memory_context", arguments{Job: "not-registered"}); err == nil || !strings.Contains(err.Error(), "task=schedule") {
		t.Fatal("unregistered job needs a setup lookup hint")
	}
	if got := selected(s.docs, arguments{Task: "review"}); len(got) != 0 {
		t.Fatal(got)
	}
}
