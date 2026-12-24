package memory

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wu-sheng/remote-dev-desktop/internal/usage"
)

func TestIsolatedEvents(t *testing.T) {
	for _, tt := range []struct{ base, start, tool, finish string }{
		{"codex", `{"type":"thread.started"}
{"type":"turn.started"}`, `{"type":"item.started","item":{"type":"command_execution"}}`, `{"type":"item.completed","item":{"type":"agent_message","text":"Answer [1]"}}
{"type":"turn.completed"}`},
		{"kiro", `{"type":"runStarted","data":{"engine":"v2"}}`, `{"type":"sessionUpdate","data":{"update":{"sessionUpdate":"tool_call"}}}`, `{"type":"runFinished","data":{"status":"success","stopReason":"end_turn","finalText":"Answer [1]"}}`},
		{"antigravity", `{"event":"init","init":{"agent":"memory-reader"}}`, `{"event":"step_update","step_update":{"step_type":"tool","tool_name":"manage_task"}}`, `{"event":"result","result":{"status":"SUCCESS","response":"Answer [1]"}}`},
	} {
		t.Run(tt.base, func(t *testing.T) {
			for _, input := range []string{tt.start, tt.finish, tt.start + "\n{}\n" + tt.finish, tt.start + "\n" + tt.finish + "\n" + tt.finish} {
				if s, err := readIsolated(strings.NewReader(input), tt.base); err == nil || s != "" {
					t.Fatalf("accepted invalid stream %s", input)
				}
			}
			if s, err := readIsolated(strings.NewReader(tt.start+"\n"+tt.finish), tt.base); err != nil || s != "Answer [1]" {
				t.Fatal(s, err)
			}
			if _, err := readIsolated(strings.NewReader(tt.start+"\n"+tt.tool+"\n"+tt.finish), tt.base); !errors.Is(err, errNotReadOnly) {
				t.Fatalf("accepted a tool: %v", err)
			}
		})
	}
}

func TestIsolatedCommand(t *testing.T) {
	if _, err := os.Stat(bubblewrap); err != nil {
		t.Skip("no bubblewrap")
	}
	root := t.TempDir()
	t.Setenv("HOME", root)
	for base, path := range map[string]string{"codex": "api/auth.json", "kiro": ".local/share/kiro-cli/data.sqlite3", "antigravity": ".gemini/antigravity-cli/antigravity-oauth-token"} {
		a := usage.Agent{Base: base, Bin: "/bin/true"}
		if base == "codex" {
			a.Dir = filepath.Join(root, "api")
		}
		if ok, _ := searchable(a); ok {
			t.Fatal("missing account", base)
		}
		file := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("fake"), 0600); err != nil {
			t.Fatal(err)
		}
		cmd, err := isolatedReader(context.Background(), a, "private marker", t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		args := strings.Join(cmd.Args, " ")
		for _, s := range []string{"private marker", "--trust-all-tools", "--dangerously-skip-permissions", "--bind ", "/run/ai-memory.sock"} {
			if strings.Contains(args, s) {
				t.Fatalf("%s contained %s", base, s)
			}
		}
		if !strings.Contains(args, "--ro-bind "+file+" ") || !strings.Contains(args, "--unshare-all") {
			t.Fatal("missing isolation")
		}
	}
}

// Opt in to one synthetic question per explicitly named installed account.
func TestInstalledReader(t *testing.T) {
	names := os.Getenv("TEST_MEMORY_READERS")
	if names == "" {
		t.Skip("live login test")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	agents, err := usage.Agents(home, usage.DefaultAOEConfig(home))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range strings.Split(names, ",") {
		t.Run(name, func(t *testing.T) {
			for _, a := range agents {
				if a.Tool != name {
					continue
				}
				if ok, why := searchable(a); !ok {
					t.Fatal(why)
				}
				msg, err := prompt(Question{Question: "Which calls are retried? Answer in one sentence with a numeric citation."}, []Record{{Path: "knowledge/global/retries.md", Text: "Only idempotent calls are retried."}})
				if err != nil {
					t.Fatal(err)
				}
				answer, model, err := runReader(context.Background(), a, msg)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(answer, "[1]") || !strings.Contains(strings.ToLower(answer), "idempotent") {
					t.Fatal("answer or citation missing")
				}
				t.Log("verified", a.Tool, model)
				return
			}
			t.Fatal("agent not found")
		})
	}
}
