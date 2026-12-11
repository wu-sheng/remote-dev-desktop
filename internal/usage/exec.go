package usage

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

// runCLI runs an agent CLI for the server with a clean environment plus extraEnv, in a
// fresh private working directory: nothing in a shared directory such as /tmp (project
// settings, hooks, files) can affect the run.
func runCLI(ctx context.Context, bin string, args []string, extraEnv ...string) ([]byte, error) {
	var out []byte
	err := inTempDir(func(dir string) error {
		var rerr error
		out, rerr = runIn(ctx, dir, bin, args, extraEnv...)
		return rerr
	})
	return out, err
}

// inTempDir calls fn with a fresh private directory, removed afterwards, for CLI runs that
// belong together. The path is absolute, as the CLIs report their working directory.
func inTempDir(fn func(dir string) error) error {
	dir, err := os.MkdirTemp("", "desktop-server-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if !filepath.IsAbs(dir) { // a relative TMPDIR
		if dir, err = filepath.Abs(dir); err != nil {
			return err
		}
	}
	return fn(dir)
}

// runIn runs an agent CLI in dir with a clean environment plus extraEnv. Once the CLI has
// exited, or ctx ended, it waits at most waitDelay for its output: a background process the
// CLI started may hold the output pipes open for good.
func runIn(ctx context.Context, dir, bin string, args []string, extraEnv ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	cmd.Env = append(cleanEnv(), extraEnv...)
	cmd.WaitDelay = waitDelay
	return cmd.Output()
}

var waitDelay = 5 * time.Second // a variable for the tests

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
