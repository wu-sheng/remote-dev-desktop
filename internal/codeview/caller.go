package codeview

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// callerSession finds the aoe session an MCP server process works for. aoe gives a
// session's agent the session's id: as AOE_INSTANCE_ID in a terminal session, and as the
// name of AOE_ARTIFACT_DIR (the session's artifact directory) in the structured view. Some
// agents start MCP servers with a trimmed environment (Codex passes a few variables only),
// so on Linux the environments of this process's ancestors are read as well. The id found
// is only a claim: the caller checks it against aoe's session records.
func callerSession(getenv func(string) string) string {
	if id := sessionFromEnv(getenv); id != "" {
		return id
	}
	pid := os.Getppid()
	for hops := 0; hops < 16 && pid > 1; hops++ {
		env, err := readSmall("/proc/"+strconv.Itoa(pid)+"/environ", 1<<20)
		if err != nil {
			return "" // not Linux, or another user's process
		}
		vars := map[string]string{}
		for _, kv := range bytes.Split(env, []byte{0}) {
			if k, v, ok := strings.Cut(string(kv), "="); ok && (k == "AOE_INSTANCE_ID" || k == "AOE_ARTIFACT_DIR") {
				vars[k] = v
			}
		}
		if id := sessionFromEnv(func(k string) string { return vars[k] }); id != "" {
			return id
		}
		if pid = parentOf(pid); pid <= 0 {
			return ""
		}
	}
	return ""
}

func sessionFromEnv(getenv func(string) string) string {
	if id := getenv("AOE_INSTANCE_ID"); sessionIDPattern.MatchString(id) {
		return id
	}
	if d := getenv("AOE_ARTIFACT_DIR"); d != "" {
		if id := filepath.Base(filepath.Clean(d)); sessionIDPattern.MatchString(id) {
			return id
		}
	}
	return ""
}

// parentOf reads a process's parent from /proc/<pid>/stat: "pid (comm) state ppid …", where
// comm may hold spaces and parentheses.
func parentOf(pid int) int {
	b, err := readSmall("/proc/"+strconv.Itoa(pid)+"/stat", 4096)
	if err != nil {
		return 0
	}
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return 0
	}
	f := strings.Fields(string(b[i+1:]))
	if len(f) < 2 {
		return 0
	}
	ppid, err := strconv.Atoi(f[1])
	if err != nil {
		return 0
	}
	return ppid
}
