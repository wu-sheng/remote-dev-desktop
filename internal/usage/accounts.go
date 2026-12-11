package usage

import (
	"bufio"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// readTOMLStrings reads the string entries (`key = "basic"` or `key = 'literal'`) of a
// TOML file by table. It is enough for aoe's agent tables and skips everything else. A
// missing file has no entries; a file that cannot be read fully is an error, so a caller
// never mistakes a failed read for a config without registrations.
func readTOMLStrings(path string) (map[string]map[string]string, error) {
	out := map[string]map[string]string{}
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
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
			// [table] or [[array]], optionally followed by a comment.
			if end := strings.Index(line, "]"); end > 0 {
				section = strings.TrimSpace(strings.Trim(line[:end], "[ "))
			}
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.Trim(strings.TrimSpace(k), `"'`)
		v = strings.TrimSpace(v)
		var s string
		switch {
		case strings.HasPrefix(v, "'"): // literal string: no escapes
			end := strings.Index(v[1:], "'")
			if end < 0 {
				continue
			}
			s = v[1 : 1+end]
		case strings.HasPrefix(v, `"`):
			q, err := strconv.QuotedPrefix(v)
			if err != nil {
				continue
			}
			if s, err = strconv.Unquote(q); err != nil {
				continue
			}
		default:
			continue
		}
		if out[section] == nil {
			out[section] = map[string]string{}
		}
		out[section][k] = s
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// accountSpec says where one agent account keeps its data.
type accountSpec struct {
	id, agent, tool, dir string
	isDefault            bool
}

// discoverAccounts lists the agent accounts aoe knows on this machine: each installed
// agent's default login plus every aoe tool with its own config dir
// ([session.agent_config_dir], mapped to an agent by [session.agent_detect_as]). When aoe's
// config exists but cannot be read, it returns the default logins with the error.
func discoverAccounts(home, aoeConfig string) ([]accountSpec, error) {
	var specs []accountSpec
	exists := func(p string) bool { _, err := os.Stat(p); return err == nil }
	if d := filepath.Join(home, ".claude"); exists(d) {
		specs = append(specs, accountSpec{id: "claude", agent: "claude", tool: "claude", dir: d, isDefault: true})
	}
	codexHome := filepath.Join(home, ".codex")
	if v := os.Getenv("CODEX_HOME"); v != "" {
		codexHome = expandHome(v, home)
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

	cfg, err := readTOMLStrings(aoeConfig)
	if err != nil {
		return sortSpecs(specs), err
	}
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
		if strings.TrimSpace(dirs[tool]) == "" {
			continue // no directory of its own
		}
		dir := expandHome(dirs[tool], home)
		if !exists(dir) {
			continue
		}
		spec := accountSpec{id: tool, agent: agent, tool: tool, dir: dir}
		if hasSpec(specs, func(o accountSpec) bool { return o.agent == agent && o.dir == dir }) {
			continue // the same login under another name
		}
		for n := 2; hasSpec(specs, func(o accountSpec) bool { return o.id == spec.id }); n++ {
			spec.id = tool + ":" + filepath.Base(dir) // keep ids unique
			if n > 2 {
				spec.id += ":" + strconv.Itoa(n)
			}
		}
		specs = append(specs, spec)
	}
	return sortSpecs(specs), nil
}

// sortSpecs keeps each agent's accounts together, the default login first.
func sortSpecs(specs []accountSpec) []accountSpec {
	rank := map[string]int{"claude": 0, "codex": 1, "kiro": 2, "antigravity": 3}
	sort.SliceStable(specs, func(i, j int) bool { return rank[specs[i].agent] < rank[specs[j].agent] })
	return specs
}

func hasSpec(specs []accountSpec, match func(accountSpec) bool) bool {
	for _, o := range specs {
		if match(o) {
			return true
		}
	}
	return false
}

// expandHome resolves "~" and relative paths against the home directory, so the log
// readers and the CLIs (which run in a temporary directory) see the same absolute path.
func expandHome(p, home string) string {
	switch {
	case p == "~":
		return home
	case strings.HasPrefix(p, "~/"):
		return filepath.Join(home, p[2:])
	case !filepath.IsAbs(p):
		return filepath.Join(home, p)
	}
	return filepath.Clean(p)
}

// extraBinDirs are searched after PATH, since a systemd user service often runs with a
// short PATH. Tests replace it.
var extraBinDirs = func(home string) []string {
	return []string{filepath.Join(home, ".local", "bin"), "/usr/local/bin", filepath.Join(home, "bin")}
}

// lookPath finds a CLI on PATH or in the usual per-user bin directories.
func lookPath(name, home string) (string, error) {
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	for _, d := range extraBinDirs(home) {
		p := filepath.Join(d, name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", exec.ErrNotFound
}
