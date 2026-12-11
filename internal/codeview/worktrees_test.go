package codeview

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A native AoE workspace can contain several worktrees. Other sessions can use the
// same checkout or another checkout of the same Git repository at the same commit.
func TestAoEWorkspaceLinksIdentifyPhysicalWorktrees(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "workspace")
	profiles := filepath.Join(base, "profiles", "default")
	for _, folder := range []string{dir, profiles} {
		if err := os.MkdirAll(folder, 0700); err != nil {
			t.Fatal(err)
		}
	}
	repo, task := filepath.Join(dir, "primary"), filepath.Join(dir, "task")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	git("init", "-q", repo)
	git("-C", repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-qm", "base", "--allow-empty")
	git("-C", repo, "worktree", "add", "-q", "--detach", task)
	records := []map[string]any{
		{"id": "multi", "project_path": dir, "workspace_info": map[string]any{"workspace_dir": dir, "repos": []map[string]string{
			{"worktree_path": repo, "main_repo_path": repo}, {"worktree_path": task, "main_repo_path": repo},
		}}},
		{"id": "shared", "project_path": task},
	}
	data, err := json.Marshal(records)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profiles, "sessions.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(base, "config.toml")
	server := newService(filepath.Join(base, "home"), config, filepath.Join(base, "state"), nil)
	multi, err := server.sessionRoots(context.Background(), "multi")
	if err != nil || len(multi.Roots) != 2 {
		t.Fatalf("multi-repo session: %+v, %v", multi, err)
	}
	primary, secondary := multi.Roots[0], multi.Roots[1]
	if primary.ID == secondary.ID || !primary.Primary || secondary.Primary {
		t.Fatalf("worktree identities: %+v", multi.Roots)
	}
	// Each worktree comes with its own directory; the second, added with --detach, says so.
	if primary.Path != cleanAbs(repo) || secondary.Path != cleanAbs(task) {
		t.Errorf("paths: %q, %q", primary.Path, secondary.Path)
	}
	if primary.Detached || primary.Branch == "" || !secondary.Detached || len(secondary.Branch) != 7 || !secondary.Git {
		t.Errorf("heads: %+v", multi.Roots)
	}
	// A different session and a fresh service (e.g. another MCP process) agree.
	other := newService(filepath.Join(base, "home"), config, filepath.Join(base, "state"), nil)
	shared, err := other.sessionRoots(context.Background(), "shared")
	if err != nil || len(shared.Roots) != 1 || shared.Roots[0].ID != secondary.ID {
		t.Fatalf("shared checkout: %+v, %v", shared, err)
	}
}
