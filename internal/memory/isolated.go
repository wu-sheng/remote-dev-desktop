package memory

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/wu-sheng/remote-dev-desktop/internal/usage"
)

// Search never starts a normal coding session. For these CLIs use a disposable
// filesystem and PID namespace as well as the agent's own restrictions. Only
// the model transport needs networking. No desktop, project, MCP socket,
// user settings or writable host directory is mounted.
const bubblewrap = "/usr/bin/bwrap"
const readerHome = "/home/reader"

type loginMount struct{ path, target, cli string }

func readerLogin(a usage.Agent) (loginMount, error) {
	if st, err := os.Stat(bubblewrap); runtime.GOOS != "linux" || err != nil || st.Mode()&0111 == 0 {
		return loginMount{}, errors.New("Linux Bubblewrap is required for isolated search")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return loginMount{}, errors.New("no home directory")
	}
	var login loginMount
	switch a.Base {
	case "codex":
		folder := a.Dir
		if folder == "" {
			folder = filepath.Join(home, ".codex")
		}
		login = loginMount{filepath.Join(folder, "auth.json"), readerHome + "/.codex/auth.json", "codex"}
	case "kiro":
		const file = "/.local/share/kiro-cli/data.sqlite3"
		login = loginMount{home + file, readerHome + file, "kiro-cli"}
	case "antigravity":
		const file = "/.gemini/antigravity-cli/antigravity-oauth-token"
		login = loginMount{home + file, readerHome + file, "agy"}
	default:
		return loginMount{}, errors.New("agent has no isolated reader")
	}
	if st, err := os.Lstat(login.path); err != nil || !st.Mode().IsRegular() {
		return loginMount{}, errors.New("the selected login is unavailable for isolated search")
	}
	return login, nil
}

const agyPermissions = `{"permissions":{"deny":["read_file(*)","write_file(*)","command(*)","read_url(*)","execute_url(*)","download_url(*)","mcp(*)"]}}`

func isolatedReader(ctx context.Context, a usage.Agent, message, dir string) (*exec.Cmd, error) {
	login, err := readerLogin(a)
	if err != nil {
		return nil, err
	}
	bin, err := filepath.EvalSymlinks(a.Bin)
	if err != nil {
		return nil, err
	}
	target := "/opt/agent/" + login.cli
	args := []string{"--unshare-all", "--share-net", "--new-session", "--die-with-parent", "--clearenv",
		"--setenv", "HOME", readerHome, "--setenv", "USER", "reader", "--setenv", "LANG", "C.UTF-8",
		"--setenv", "TERM", "dumb", "--setenv", "NO_COLOR", "1", "--setenv", "PATH", "/bin",
		"--dir", "/bin", "--symlink", "usr/lib", "/lib", "--symlink", "usr/lib64", "/lib64",
		"--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp", "--dir", readerHome, "--dir", "/work", "--chdir", "/work",
		"--ro-bind", bin, target, "--ro-bind", login.path, login.target}
	for _, p := range []string{"/usr/lib", "/usr/lib64", "/usr/share/ca-certificates", "/etc/resolv.conf", "/etc/hosts", "/etc/nsswitch.conf", "/etc/passwd", "/etc/group", "/etc/localtime", "/etc/ssl/certs"} {
		args = append(args, "--ro-bind-try", p, p)
	}
	input := systemPrompt + "\n\n" + message
	// These files contain only fixed policy. The user's prompt never appears
	// in a command line, workspace definition or persistent conversation.
	policy := func(path, text string) error {
		source := filepath.Join(dir, "reader")
		if err := os.WriteFile(source, []byte(text), 0600); err != nil {
			return err
		}
		args = append(args, "--ro-bind", source, "/work/"+path)
		return nil
	}
	var flags []string
	switch a.Base {
	case "codex":
		flags = []string{"exec", "--ephemeral", "--ignore-user-config", "--ignore-rules", "--sandbox", "read-only", "--skip-git-repo-check", "--json",
			"-c", `approval_policy="never"`, "-c", `web_search="disabled"`, "-c", "project_doc_max_bytes=0"}
		for _, feature := range []string{"code_mode_host", "goals", "image_generation", "shell_tool", "unified_exec", "view_image", "plugins", "apps", "hooks", "multi_agent"} {
			flags = append(flags, "--disable", feature)
		}
		if a.Model != "" {
			flags = append(flags, "--model", a.Model)
		}
		flags = append(flags, "-")
	case "kiro":
		if err := policy(".kiro/agents/memory-reader.json", `{"name":"memory-reader","description":"Answer questions only","tools":[],"allowedTools":[],"resources":[],"includeMcpJson":false,"hooks":{},"mcpServers":{}}`); err != nil {
			return nil, err
		}
		flags = []string{"chat", "--no-interactive", "--trust-tools=", "--agent-engine", "v2", "--agent", "memory-reader", "--output-format", "stream-json"}
		if a.Model != "" {
			flags = append(flags, "--model", a.Model)
		}
		if a.Effort != "" {
			flags = append(flags, "--effort", a.Effort)
		}
	case "antigravity":
		if err := policy(".agents/agents/memory-reader.md", "---\nname: memory-reader\ndescription: Answer questions about approved documents\ntools: []\nexcludeDefaultComponents: true\n---\n"+systemPrompt+"\n"); err != nil {
			return nil, err
		}
		flags = []string{"--no-server", "--disable-slash-commands", "--agent", "memory-reader", "--settings", agyPermissions, "--output-format", "stream-json", "--input-format", "stream-json", "-p", ""}
		line, err := json.Marshal(map[string]any{"event": "user", "message": map[string]string{"role": "user", "content": input}})
		if err != nil {
			return nil, err
		}
		input = string(line)
	}
	args = append(args, "--", target)
	cmd := exec.CommandContext(ctx, bubblewrap, append(args, flags...)...)
	cmd.Env = []string{"LANG=C.UTF-8"}
	cmd.Stdin = strings.NewReader(input + "\n")
	return cmd, nil
}

// Accept one complete text response only. Fail closed on tool activity,
// unexpected protocol events or an incomplete turn. Do not echo CLI logs.
func readIsolated(r io.Reader, base string) (string, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), maxAnswerLine)
	started, done := false, false
	var answer string
	for sc.Scan() {
		if done {
			return "", errUnreadable
		}
		var e struct {
			Type, Event string
			Item        struct{ Type, Text, Message string }
			Data        struct {
				Status, Engine, StopReason, FinalText string
				FinalTextTruncated                    bool
				Update                                struct{ SessionUpdate string }
			}
			Init struct{ Agent string }
			Step struct {
				Type string `json:"step_type"`
				Tool string `json:"tool_name"`
			} `json:"step_update"`
			Result struct{ Status, Response string }
		}
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			return "", errUnreadable
		}
		switch base {
		case "codex":
			switch e.Type {
			case "thread.started":
				if started {
					return "", errUnreadable
				}
			case "turn.started":
				if started {
					return "", errUnreadable
				}
				started = true
			case "item.completed", "item.started":
				switch e.Item.Type {
				case "agent_message":
					if !started {
						return "", errUnreadable
					}
					if e.Type == "item.completed" {
						answer = e.Item.Text
					}
				case "reasoning":
				case "error":
					// A disabled code-mode host emits a notice before turn.started.
					if started || !strings.HasPrefix(e.Item.Message, "Code Mode is unavailable because code-mode host is disabled.") {
						return "", errUnreadable
					}
				default:
					return "", errNotReadOnly
				}
			case "turn.completed":
				done = true
			case "error", "turn.failed":
				return "", errUnreadable
			default:
				return "", errNotReadOnly
			}
		case "kiro":
			switch e.Type {
			case "runStarted":
				if started || e.Data.Engine != "v2" {
					return "", errNotReadOnly
				}
				started = true
			case "metadata":
			case "sessionUpdate":
				switch e.Data.Update.SessionUpdate {
				case "agent_message_chunk", "agent_thought_chunk", "usage_update":
				default:
					return "", errNotReadOnly
				}
			case "runFinished":
				if e.Data.Status != "success" || e.Data.StopReason != "end_turn" || e.Data.FinalTextTruncated {
					return "", errUnreadable
				}
				answer, done = e.Data.FinalText, true
			default:
				return "", errNotReadOnly
			}
		case "antigravity":
			switch e.Event {
			case "init":
				if started || e.Init.Agent != "memory-reader" {
					return "", errNotReadOnly
				}
				started = true
			case "step_update":
				if e.Step.Tool != "" {
					return "", errNotReadOnly
				}
				switch e.Step.Type {
				case "user_input", "agent_response", "thinking":
				default:
					return "", errNotReadOnly
				}
			case "result":
				if e.Result.Status != "SUCCESS" {
					return "", errUnreadable
				}
				answer, done = e.Result.Response, true
			default:
				return "", errNotReadOnly
			}
		default:
			return "", errNotReadOnly
		}
	}
	if sc.Err() != nil || !started || !done || strings.TrimSpace(answer) == "" {
		return "", errUnreadable
	}
	return answer, nil
}
