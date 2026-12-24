package usage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// loginHome makes a home with stand-in CLIs and aoe's config; no real CLI or login is touched.
func loginHome(t *testing.T, config string) (home, cfg string) {
	t.Helper()
	home = t.TempDir()
	bin := filepath.Join(home, "stand-in")
	for _, d := range []string{bin, filepath.Join(home, ".claude"), filepath.Join(home, ".claude-company")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"claude", "codex", "kiro-cli"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	old := extraBinDirs
	extraBinDirs = func(string) []string { return nil }
	t.Cleanup(func() { extraBinDirs = old })
	cfg = filepath.Join(home, "aoe", "config.toml")
	writeFile(t, cfg, config)
	return home, cfg
}

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func byTool(t *testing.T, home, cfg string) map[string]Agent {
	t.Helper()
	list, err := Agents(home, cfg)
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]Agent{}
	for _, a := range list {
		if (a.Bin == "") == (a.Reason == "") {
			t.Errorf("%s: a Bin or a Reason, never both or neither: %+v", a.Tool, a)
		}
		m[a.Tool] = a
	}
	return m
}

const twoAccounts = `
[session.agent_acp_cmd]
kiro-opus = "kiro-cli acp --trust-all-tools"
[session.agent_config_dir]
claude-company = "~/.claude-company"
gone = "~/.gone"
[session.agent_detect_as]
claude-company = "claude"
gone = "claude"
remote = "claude"
kiro-opus = "kiro"
[session.custom_agents]
claude-company = "claude"
gone = "claude"
remote = "ssh -t build claude"
kiro-opus = "kiro-cli"
`

func TestAgentsKeepsAccountsApart(t *testing.T) {
	home, cfg := loginHome(t, twoAccounts)
	m := byTool(t, home, cfg)
	if a := m["claude"]; a.Bin == "" || a.Dir != "" || a.Base != "claude" || a.Unattended {
		t.Errorf("the default login: %+v", a)
	}
	if a := m["claude-company"]; a.Bin == "" || a.Dir != filepath.Join(home, ".claude-company") || a.Base != "claude" {
		t.Errorf("the company login: %+v", a)
	}
	if a := m["codex"]; a.Bin == "" || a.Base != "codex" {
		t.Errorf("codex: %+v", a)
	}
	for tool, why := range map[string]string{"remote": "command of its own", "kiro-opus": "command of its own", "gone": "directory is missing"} {
		if a := m[tool]; a.Bin != "" || a.Dir != "" || !strings.Contains(a.Reason, why) {
			t.Errorf("%s must not be runnable (%s): %+v", tool, why, a)
		}
	}
	if !m["kiro-opus"].Unattended || m["remote"].Unattended {
		t.Error("only the command that trusts every tool is unattended")
	}
	if _, ok := m["antigravity"]; ok {
		t.Error("an agent that is not installed is listed")
	}
}

// Settings that could move an agent to another account must take its Bin away, never leave the
// default login in its place.
func TestAgentsFailsClosedOnUnclearAccounts(t *testing.T) {
	for name, config := range map[string]string{
		"inline table":      "[session]\nagent_config_dir = { claude = \"~/.claude-company\" }\n",
		"dotted key":        "[session]\nagent_config_dir.claude = \"~/.claude-company\"\n",
		"top-level dotted":  "session.agent_command_override = { claude = \"wrap\" }\n",
		"environment moves": "environment = [\"CLAUDE_CONFIG_DIR=/elsewhere\"]\n",
		"another provider":  "[session]\nenvironment = [\n  \"CLAUDE_CODE_USE_BEDROCK=1\",\n]\n",
		"command override":  "[session.agent_command_override]\nclaude = \"wrap claude\"\n",
	} {
		home, cfg := loginHome(t, config)
		if a := byTool(t, home, cfg)["claude"]; a.Bin != "" || a.Reason == "" {
			t.Errorf("%s: %+v", name, a)
		}
	}
	home, cfg := loginHome(t, "# CLAUDE_CONFIG_DIR is only mentioned here\n"+twoAccounts)
	if byTool(t, home, cfg)["claude"].Bin == "" {
		t.Error("a comment took the login away")
	}
	writeFile(t, filepath.Join(filepath.Dir(cfg), "profiles", "work", "config.toml"),
		"[session.agent_config_dir]\nclaude = \"~/.claude-company\"\nclaude-company = \"~/.claude-company\"\n")
	m := byTool(t, home, cfg)
	if m["claude"].Bin != "" || !strings.Contains(m["claude"].Reason, "profile") {
		t.Errorf("a profile's account was ignored: %+v", m["claude"])
	}
	if m["claude-company"].Bin == "" {
		t.Error("a profile that repeats the same account is not a change")
	}
	if err := os.Chmod(cfg, 0); err != nil {
		t.Fatal(err)
	}
	if os.Getuid() != 0 {
		if list, err := Agents(home, cfg); err == nil || list != nil {
			t.Errorf("an unreadable config gave %v, %v", list, err)
		}
	}
}

func TestKiroPresetSearch(t *testing.T) {
	for _, extra := range []string{"", " --agent another", "; echo hello"} {
		home, cfg := loginHome(t, strings.Replace(twoAccounts, "kiro-cli acp --trust-all-tools", "kiro-cli acp --agent-engine v2 --model claude-opus-5.5 --effort xhigh --trust-all-tools"+extra, 1))
		a := byTool(t, home, cfg)["kiro-opus"]
		if extra == "" {
			if a.Bin == "" || a.Model != "claude-opus-5.5" || a.Effort != "xhigh" || !a.Unattended {
				t.Fatal(a)
			}
		} else if a.Bin != "" {
			t.Fatal("accepted unexpected arguments")
		}
	}
}
