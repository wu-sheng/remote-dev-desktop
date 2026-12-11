package usage

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// readTOMLStrings reads the `key = "string"` entries of a TOML file by section. It is
// enough for aoe's agent tables and skips everything else.
func readTOMLStrings(path string) map[string]map[string]string {
	out := map[string]map[string]string{}
	f, err := os.Open(path)
	if err != nil {
		return out
	}
	defer f.Close()
	section := ""
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<16), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		if line[0] == '[' {
			section = strings.Trim(line, "[] ")
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.Trim(strings.TrimSpace(k), `"`)
		v = strings.TrimSpace(v)
		if !strings.HasPrefix(v, `"`) {
			continue
		}
		s, err := strconv.QuotedPrefix(v)
		if err != nil {
			continue
		}
		if s, err = strconv.Unquote(s); err != nil {
			continue
		}
		if out[section] == nil {
			out[section] = map[string]string{}
		}
		out[section][k] = s
	}
	return out
}

// accountSpec says where one agent account keeps its data.
type accountSpec struct {
	id, agent, tool, dir string
	isDefault            bool
}

// discoverAccounts lists the agent accounts aoe knows on this machine: each installed
// agent's default login plus every aoe tool with its own config dir
// ([session.agent_config_dir], mapped to an agent by [session.agent_detect_as]).
func discoverAccounts(home, aoeConfig string) []accountSpec {
	var specs []accountSpec
	exists := func(p string) bool { _, err := os.Stat(p); return err == nil }
	if d := filepath.Join(home, ".claude"); exists(d) {
		specs = append(specs, accountSpec{id: "claude", agent: "claude", tool: "claude", dir: d, isDefault: true})
	}
	codexHome := os.Getenv("CODEX_HOME")
	if codexHome == "" {
		codexHome = filepath.Join(home, ".codex")
	}
	if exists(codexHome) {
		specs = append(specs, accountSpec{id: "codex", agent: "codex", tool: "codex", dir: codexHome, isDefault: true})
	}
	if d := filepath.Join(home, ".kiro"); exists(d) {
		specs = append(specs, accountSpec{id: "kiro", agent: "kiro", tool: "kiro", dir: d, isDefault: true})
	}
	if _, err := lookPath("agy", home); err == nil {
		specs = append(specs, accountSpec{id: "antigravity", agent: "antigravity", tool: "antigravity", isDefault: true})
	}

	cfg := readTOMLStrings(aoeConfig)
	dirs := cfg["session.agent_config_dir"]
	tools := make([]string, 0, len(dirs))
	for t := range dirs {
		tools = append(tools, t)
	}
	sort.Strings(tools)
	for _, tool := range tools {
		agent := cfg["session.agent_detect_as"][tool]
		if agent == "" {
			agent = cfg["session.custom_agents"][tool]
		}
		if agent != "claude" && agent != "codex" {
			continue // only these keep per-account data in a config dir
		}
		dir := expandHome(dirs[tool], home)
		if !exists(dir) {
			continue
		}
		specs = append(specs, accountSpec{id: tool, agent: agent, tool: tool, dir: dir})
	}
	// Keep each agent's accounts together, the default login first.
	rank := map[string]int{"claude": 0, "codex": 1, "kiro": 2, "antigravity": 3}
	sort.SliceStable(specs, func(i, j int) bool { return rank[specs[i].agent] < rank[specs[j].agent] })
	return specs
}

func expandHome(p, home string) string {
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home, p[2:])
	}
	return p
}

// lookPath finds a CLI on PATH or in the usual per-user bin directories, since a
// systemd user service often runs with a short PATH.
func lookPath(name, home string) (string, error) {
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	for _, d := range []string{filepath.Join(home, ".local", "bin"), "/usr/local/bin", filepath.Join(home, "bin")} {
		p := filepath.Join(d, name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", exec.ErrNotFound
}
