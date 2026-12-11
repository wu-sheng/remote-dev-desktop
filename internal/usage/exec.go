package usage

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"unicode/utf8"
)

// cleanEnv is the environment for agent CLIs run by the server: enough to find the
// binaries and the logins, and none of the aoe session variables that agent hooks key on.
func cleanEnv() []string {
	env := []string{"LANG=C.UTF-8", "TERM=dumb", "NO_COLOR=1"}
	for _, k := range []string{"HOME", "PATH", "USER", "LOGNAME", "TMPDIR", "XDG_RUNTIME_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// errText explains a failed CLI run, preferring what the command printed on stderr.
func errText(runErr, parseErr error) string {
	var ee *exec.ExitError
	if errors.As(runErr, &ee) && len(ee.Stderr) > 0 {
		return firstLine(string(ee.Stderr))
	}
	if runErr != nil {
		return runErr.Error()
	}
	if parseErr != nil {
		return "unreadable output: " + parseErr.Error()
	}
	return "unknown error"
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 300 {
		s = s[:300]
		for !utf8.ValidString(s) { // do not cut a character in half
			s = s[:len(s)-1]
		}
		s += "…"
	}
	return s
}
