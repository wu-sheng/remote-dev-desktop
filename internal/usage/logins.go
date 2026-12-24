package usage

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Agent is a coding agent aoe can start on this machine, by aoe's own name for it (its tool),
// with what the desktop needs to run it once under the same login.
type Agent struct {
	Tool string // aoe's name, such as "claude" or "claude-company"
	Base string // the agent it runs: claude, codex, kiro or antigravity; "" when unknown
	Bin  string // the CLI to run; "" when the desktop cannot tell which login or command aoe uses
	Dir  string // the login's own config directory; "" for the agent's default login
	// Unattended says aoe starts this agent with a command that approves every tool by itself.
	Unattended    bool
	Model, Effort string // validated options only, never an AoE command line
	// Reason says why Bin is empty.
	Reason string
}

var (
	// Only carry the model and effort from a known Kiro preset. The ACP trust
	// flags belong to interactive sessions and must never reach a memory reader.
	kiroPreset  = regexp.MustCompile(`^kiro-cli acp(?: --agent-engine v2)? --model ([a-zA-Z0-9][a-zA-Z0-9_.-]*)(?: --effort (low|medium|high|xhigh|max))?(?: --trust-all-tools)?$`)
	loginTables = []string{"agent_config_dir", "agent_command_override", "agent_acp_cmd", "custom_agents", "agent_detect_as"}
	// A per-agent table in a form readTOMLStrings skips: inline, or with dotted keys.
	otherTableForm = regexp.MustCompile(`(?m)^\s*(?:session\s*\.\s*)?["']?(?:` + strings.Join(loginTables, "|") + `)["']?\s*[.=]`)
	// Environment that moves an agent to another login or provider.
	loginEnv   = regexp.MustCompile(`(?m)^[^#\n]*\b(?:CLAUDE_CONFIG_DIR|CLAUDE_CODE_USE_[A-Z]+|CLAUDE_CODE_OAUTH_TOKEN|ANTHROPIC_[A-Z_]+)\b`)
	trustsAll  = regexp.MustCompile(`(?i)--(?:trust-all-tools|yolo|dangerously-[a-z-]+|allow-all-tools)\b|bypassPermissions`)
	builtinCLI = []struct{ tool, bin string }{{"claude", "claude"}, {"codex", "codex"}, {"kiro", "kiro-cli"}, {"antigravity", "agy"}}
)

// Agents lists the agents aoe names here: the built-in ones that are installed and its custom
// ones. It never guesses a login. Where aoe's config, or a profile's, could send a tool to
// another account, provider or command than the one worked out here, the tool has no Bin and a
// Reason, so a caller cannot run it under the wrong account. An unreadable config is an error.
func Agents(home, aoeConfig string) ([]Agent, error) {
	cfg, unclear, err := readLoginConfig(aoeConfig)
	if err != nil {
		return nil, err
	}
	overridden := map[string]bool{}
	profiles, err := filepath.Glob(filepath.Join(filepath.Dir(aoeConfig), "profiles", "*", "config.toml"))
	if err != nil {
		return nil, err
	}
	for _, p := range profiles {
		tables, other, err := readLoginConfig(p)
		if err != nil {
			return nil, err
		}
		unclear = unclear || other
		for _, t := range loginTables {
			for tool, v := range tables["session."+t] {
				if cfg["session."+t][tool] != v {
					overridden[tool] = true
				}
			}
		}
	}
	table := func(name, tool string) string { return strings.TrimSpace(cfg["session."+name][tool]) }

	finish := func(a Agent, command string, plain bool) Agent {
		acp := table("agent_acp_cmd", a.Tool)
		a.Unattended = trustsAll.MatchString(acp) || trustsAll.MatchString(command)
		if match := kiroPreset.FindStringSubmatch(acp); a.Base == "kiro" && plain && match != nil {
			a.Model, a.Effort = match[1], match[2]
			acp = ""
		}
		bin, lerr := lookPath(command, home)
		switch dir := table("agent_config_dir", a.Tool); {
		case unclear:
			a.Reason = "aoe's config sets accounts in a form the desktop does not read"
		case overridden[a.Tool]:
			a.Reason = "an aoe profile changes this agent's account or command"
		case !plain || acp != "" || table("agent_command_override", a.Tool) != "":
			a.Reason = "aoe starts this agent with a command of its own"
		case lerr != nil:
			a.Reason = "its CLI is not installed"
		case dir != "" && (a.Base == "kiro" || a.Base == "antigravity"):
			a.Reason = "this agent uses a custom login directory"
		case dir != "":
			a.Dir = expandHome(dir, home)
			if st, err := os.Stat(a.Dir); err != nil || !st.IsDir() {
				a.Dir, a.Reason = "", "its config directory is missing"
				break
			}
			a.Bin = bin
		default:
			a.Bin = bin
		}
		if a.Base == "codex" && a.Bin != "" {
			dir := a.Dir
			if dir == "" {
				dir = filepath.Join(home, ".codex")
			}
			cfg, err := readTOMLStrings(filepath.Join(dir, "config.toml"))
			c := cfg[""]
			if err != nil || c["model_provider"] != "" && c["model_provider"] != "openai" || c["openai_base_url"] != "" || c["profile"] != "" {
				a.Bin, a.Reason = "", "unsupported Codex provider or profile"
			} else {
				a.Model = c["model"]
			}
		}
		return a
	}

	var out []Agent
	builtin := map[string]bool{}
	for _, b := range builtinCLI {
		builtin[b.tool] = true
		if _, err := lookPath(b.bin, home); err == nil {
			out = append(out, finish(Agent{Tool: b.tool, Base: b.tool}, b.bin, true))
		}
	}
	custom := cfg["session.custom_agents"]
	names := make([]string, 0, len(custom))
	for tool := range custom {
		if !builtin[tool] && strings.TrimSpace(tool) != "" && strings.TrimSpace(custom[tool]) != "" {
			names = append(names, tool)
		}
	}
	sort.Strings(names)
	for _, tool := range names {
		command, detect := strings.TrimSpace(custom[tool]), table("agent_detect_as", tool)
		a := Agent{Tool: tool, Base: detect}
		plain := false
		for _, b := range builtinCLI {
			if command == b.bin {
				plain = detect == "" || detect == b.tool
				if a.Base == "" {
					a.Base = b.tool
				}
			}
		}
		out = append(out, finish(a, command, plain))
	}
	return out, nil
}

// readLoginConfig reads one aoe config file's tables; unclear says it holds account settings
// readTOMLStrings does not return.
func readLoginConfig(path string) (tables map[string]map[string]string, unclear bool, err error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]map[string]string{}, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("aoe's config cannot be read: %w", err)
	}
	if tables, err = readTOMLStrings(path); err != nil {
		return nil, false, fmt.Errorf("aoe's config cannot be read: %w", err)
	}
	return tables, otherTableForm.Match(raw) || loginEnv.Match(raw), nil
}

// CleanEnv is the environment for an agent CLI the server runs (see cleanEnv).
func CleanEnv() []string { return cleanEnv() }
