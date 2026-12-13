package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// shortDir is a private temporary directory with a path short enough for a Unix socket.
func shortDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "fgw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

func unixClient(socket string) *http.Client {
	return &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		}}}
}

// fakeGateway serves h on a socket in its own directory, as the real gateway would.
func fakeGateway(t *testing.T, h http.Handler) string {
	t.Helper()
	sock := filepath.Join(shortDir(t), "run", "files.sock")
	ln, unlock, err := listenSocket(sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close(); unlock() })
	return sock
}

func cleanup(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var o, e bytes.Buffer
	code = runCleanup(args, &o, &e)
	return code, o.String(), e.String()
}

// jsonGateway answers every request with body as JSON, and records the last request.
type seenRequest struct{ method, path, query, header string }

func jsonGateway(t *testing.T, status int, body string, seen *seenRequest) string {
	t.Helper()
	return fakeGateway(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if seen != nil {
			*seen = seenRequest{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("X-Desk-Request")}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
}

func TestCleanupPrintsOneJSONObjectOfCounts(t *testing.T) {
	var seen seenRequest
	sock := jsonGateway(t, http.StatusOK, `{"removed_transfers": 3, "partial_files": 2, "bytes": 1048576, "zero": 0}`+"\n", &seen)

	code, out, errOut := cleanup(t, "--socket", sock)
	if code != 0 {
		t.Fatalf("code %d, stderr %q", code, errOut)
	}
	if seen != (seenRequest{http.MethodPost, "/control/cleanup", "", "1"}) {
		t.Fatalf("request %+v", seen)
	}
	if want := `{"bytes":1048576,"partial_files":2,"removed_transfers":3,"zero":0}` + "\n"; out != want {
		t.Fatalf("stdout %q, want %q", out, want)
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(out), &obj); err != nil || len(obj) != 4 {
		t.Fatalf("not one JSON object: %v %v", obj, err)
	}

	code, out, errOut = cleanup(t, "--dry-run", "--socket", sock)
	if code != 0 || seen.query != "dry_run=1" {
		t.Fatalf("dry run: code %d query %q err %q", code, seen.query, errOut)
	}
	if want := `{"bytes":1048576,"dry_run":1,"partial_files":2,"removed_transfers":3,"zero":0}` + "\n"; out != want {
		t.Fatalf("dry run stdout %q, want %q", out, want)
	}

	// The gateway may report dry_run itself, when it agrees with the request.
	sock = jsonGateway(t, http.StatusOK, `{"dry_run": 1, "removed_transfers": 0}`, nil)
	if code, out, _ := cleanup(t, "--dry-run", "--socket", sock); code != 0 || out != `{"dry_run":1,"removed_transfers":0}`+"\n" {
		t.Fatalf("gateway dry_run: code %d out %q", code, out)
	}
	sock = jsonGateway(t, http.StatusOK, `{"dry_run": 0, "removed_transfers": 0}`, nil)
	if code, out, _ := cleanup(t, "--socket", sock); code != 0 || out != `{"removed_transfers":0}`+"\n" {
		t.Fatalf("gateway dry_run 0: code %d out %q", code, out)
	}
	sock = jsonGateway(t, http.StatusOK, `{}`, nil)
	if code, out, _ := cleanup(t, "--socket", sock); code != 0 || out != "{}\n" {
		t.Fatalf("no counts: code %d out %q", code, out)
	}
}

func TestCleanupRefusesAnythingButCounts(t *testing.T) {
	many := make([]string, maxCleanupFields+1)
	for i := range many {
		many[i] = `"n` + strconv.Itoa(i) + `":1`
	}
	bad := []string{
		``, `not json`, `[1,2]`, `null`, `"secret.txt"`, `7`, `{`, `{"a":1`, `{"a":1,}`,
		`{"a":1}{"b":2}`, `{"a":1} x`, `{"a":1}]`,
		`{"a":1,"a":2}`,                                                           // duplicate
		`{"a":-1}`, `{"a":1.5}`, `{"a":1.0}`, `{"a":1e3}`, `{"a":01}`, `{"a":-0}`, // not plain nonnegative integers
		`{"a":9007199254740992}`, `{"a":18446744073709551616}`, // above 2^53-1
		`{"a":"1"}`, `{"a":true}`, `{"a":null}`, `{"a":[1]}`, `{"a":{"n":1}}`,
		`{"error":"/home/u/secret.txt: boom"}`,
		`{"bad name":1}`, `{"path/x":1}`, `{"Upper":1}`, `{"":1}`, `{"_x":1}`, `{"9x":1}`,
		`{"` + strings.Repeat("a", 65) + `":1}`,
		`{"dry_run":1}`, `{"dry_run":2}`, // a real run must not be reported as a dry run
		`{` + strings.Join(many, ",") + `}`,
	}
	for _, body := range bad {
		sock := jsonGateway(t, http.StatusOK, body, nil)
		code, out, errOut := cleanup(t, "--socket", sock)
		if code != 1 || out != "" {
			t.Fatalf("body %q: code %d out %q err %q", body, code, out, errOut)
		}
		if strings.Contains(errOut, "secret") || (len(body) > 2 && strings.Contains(errOut, body)) {
			t.Fatalf("body %q echoed: %q", body, errOut)
		}
	}
	sock := jsonGateway(t, http.StatusOK, `{"dry_run":0}`, nil)
	if code, out, _ := cleanup(t, "--dry-run", "--socket", sock); code != 1 || out != "" {
		t.Fatalf("dry run reported as real: code %d out %q", code, out)
	}

	// Not JSON by its type, or too large.
	sock = fakeGateway(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		io.WriteString(w, `{"a":1}`)
	}))
	if code, out, _ := cleanup(t, "--socket", sock); code != 1 || out != "" {
		t.Fatalf("text/plain: code %d out %q", code, out)
	}
	sock = jsonGateway(t, http.StatusOK, `{"a":1}`+strings.Repeat(" ", maxCleanupBody), nil)
	if code, out, _ := cleanup(t, "--socket", sock); code != 1 || out != "" {
		t.Fatalf("too large: code %d out %q", code, out)
	}
}

func TestCleanupHidesGatewayErrors(t *testing.T) {
	for _, status := range []int{http.StatusInternalServerError, http.StatusAccepted, http.StatusForbidden} {
		sock := jsonGateway(t, status, `{"error":"cannot remove /home/u/.local/share/secret.pdf"}`, nil)
		code, out, errOut := cleanup(t, "--socket", sock)
		if code != 1 || out != "" || !strings.Contains(errOut, "HTTP "+strconv.Itoa(status)) || strings.Contains(errOut, "secret") {
			t.Fatalf("status %d: code %d out %q err %q", status, code, out, errOut)
		}
	}
}

func TestCleanupNotRunningAndUsage(t *testing.T) {
	sock := filepath.Join(shortDir(t), "files.sock")
	code, out, errOut := cleanup(t, "--socket", sock)
	if code != 1 || out != "" || !strings.Contains(errOut, "not running") || strings.Contains(errOut, sock) {
		t.Fatalf("code %d out %q err %q", code, out, errOut)
	}
	if code, _, _ := cleanup(t, "--socket", "rel.sock"); code != 2 {
		t.Fatalf("relative socket: code %d", code)
	}
	// The socket alone names the gateway, and so the root, that is cleaned.
	if code, _, _ := cleanup(t, "--root", "/tmp/x", "--socket", sock); code != 2 {
		t.Fatalf("--root accepted: code %d", code)
	}
	if code, _, _ := cleanup(t, "extra"); code != 2 {
		t.Fatalf("extra argument: code %d", code)
	}
}

func TestDefaultSocket(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/4242")
	if got := defaultSocket(); got != "/run/user/4242/remote-dev-desktop/files.sock" {
		t.Fatal(got)
	}
	t.Setenv("XDG_RUNTIME_DIR", "")
	if got, want := defaultSocket(), filepath.Join("/run/user", strconv.Itoa(os.Getuid()), "remote-dev-desktop", "files.sock"); got != want {
		t.Fatalf("%s, want %s", got, want)
	}
	t.Setenv("HOME", "/home/someone")
	if got := defaultRoot(); got != "/home/someone/.local/share/remote-dev-desktop/transfers" {
		t.Fatal(got)
	}
}

func TestListenSocketSingleInstanceAndStale(t *testing.T) {
	dir := shortDir(t)
	sock := filepath.Join(dir, "run", "files.sock")
	ln, unlock, err := listenSocket(sock)
	if err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(sock); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode: %v %v", fi.Mode(), err)
	}
	if fi, err := os.Stat(filepath.Dir(sock)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode: %v %v", fi.Mode(), err)
	}
	if _, _, err := listenSocket(sock); err == nil {
		t.Fatal("a second instance listened")
	}
	ln.Close()
	unlock()

	// A stale socket file, left by a gateway that died, is replaced.
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	l.Close()
	ln, unlock, err = listenSocket(sock)
	if err != nil {
		t.Fatalf("stale socket: %v", err)
	}
	ln.Close()
	unlock()

	// Anything but a socket at the path is left alone.
	if err := os.WriteFile(sock, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := listenSocket(sock); err == nil {
		t.Fatal("replaced a regular file")
	}
	if b, err := os.ReadFile(sock); err != nil || string(b) != "x" {
		t.Fatalf("regular file changed: %q %v", b, err)
	}
	os.Remove(sock)

	// A live socket of another process, with no lock file held, is in use and left alone.
	live, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	if _, _, err := listenSocket(sock); err == nil {
		t.Fatal("took over a live socket")
	}
	if fi, err := os.Lstat(sock); err != nil || fi.Mode().Type() != os.ModeSocket {
		t.Fatalf("live socket removed: %v", err)
	}
}

func TestListenSocketNeverChangesAnExistingDirectory(t *testing.T) {
	dir := filepath.Join(shortDir(t), "open")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := listenSocket(filepath.Join(dir, "files.sock")); err == nil {
		t.Fatal("listened in a directory others can enter")
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatalf("directory mode changed: %v %v", fi.Mode(), err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "files.sock.lock")); !os.IsNotExist(err) {
		t.Fatalf("wrote into the refused directory: %v", err)
	}
	// /tmp is not this user's: refused, and never touched.
	if _, _, err := listenSocket("/tmp/files.sock"); err == nil {
		t.Fatal("listened in /tmp")
	}

	// A symlink to a private directory is not the directory.
	real := filepath.Join(filepath.Dir(dir), "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(filepath.Dir(dir), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if _, _, err := listenSocket(filepath.Join(link, "files.sock")); err == nil {
		t.Fatal("listened through a symlinked directory")
	}
}

func TestEnsureRootNeverChangesAnExistingDirectory(t *testing.T) {
	base := shortDir(t)
	open := filepath.Join(base, "open")
	if err := os.Mkdir(open, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := ensureRoot(open); err == nil {
		t.Fatal("accepted a directory others can enter")
	}
	if fi, err := os.Stat(open); err != nil || fi.Mode().Perm() != 0o750 {
		t.Fatalf("directory mode changed: %v %v", fi.Mode(), err)
	}
	for _, d := range []string{"/", "/tmp"} {
		if err := ensureRoot(d); err == nil {
			t.Fatalf("accepted %s", d)
		}
	}

	// The home directory and every directory above it are refused, even when private.
	home := filepath.Join(base, "home", "u")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	for _, d := range []string{home, home + "/", filepath.Dir(home), base} {
		if err := ensureRoot(d); err == nil {
			t.Fatalf("accepted %s, at or above the home directory", d)
		}
	}

	// A new root is made private; an existing private one is accepted as it is.
	root := filepath.Join(home, ".local", "share", "remote-dev-desktop", "transfers")
	if err := ensureRoot(root); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(root); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("new root mode %v %v", fi.Mode(), err)
	}
	if err := ensureRoot(root); err != nil {
		t.Fatalf("existing private root: %v", err)
	}
}

func TestServeHealthzAndShutdown(t *testing.T) {
	dir := shortDir(t)
	root := filepath.Join(dir, "data", "transfers")
	sock := filepath.Join(dir, "run", "files.sock")
	var gotRoot string
	newHandler := func(r string) (http.Handler, error) {
		gotRoot = r
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"ok":true}`) }), nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan struct{})
	done := make(chan int)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	go func() { done <- serve(ctx, log, root, sock, newHandler, ready) }()
	select {
	case <-ready:
	case code := <-done:
		t.Fatalf("serve exited %d", code)
	}
	if gotRoot != root {
		t.Fatalf("root %q", gotRoot)
	}
	if fi, err := os.Stat(root); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("root mode %v %v", fi, err)
	}
	resp, err := unixClient(sock).Get("http://file-gateway/healthz")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != `{"ok":true}` {
		t.Fatalf("body %q", b)
	}
	cancel()
	if code := <-done; code != 0 {
		t.Fatalf("exit %d", code)
	}
	if _, err := os.Lstat(sock); !os.IsNotExist(err) {
		t.Fatalf("socket left behind: %v", err)
	}
}

func TestServeRefusesSymlinkRoot(t *testing.T) {
	dir := shortDir(t)
	if err := os.Mkdir(filepath.Join(dir, "real"), 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(filepath.Join(dir, "real"), link); err != nil {
		t.Fatal(err)
	}
	if err := ensureRoot(link); err == nil {
		t.Fatal("accepted a symlink as the root")
	}
}

func TestServeFlags(t *testing.T) {
	var e bytes.Buffer
	never := func(string) (http.Handler, error) { t.Fatal("started"); return nil, nil }
	for _, args := range [][]string{{"--root", "rel"}, {"--socket", "rel.sock"}, {"extra"}, {"--nope"}} {
		if code := runServe(args, &e, never); code != 2 {
			t.Fatalf("%v: code %d", args, code)
		}
	}
}
