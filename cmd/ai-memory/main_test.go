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
	if got := applicable(docs, "org/repo", "cleanup"); !reflect.DeepEqual(got, want) {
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
	_, stored, err := sources()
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
}
func mustCWD(t *testing.T) string {
	t.Helper()
	p, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return p
}
