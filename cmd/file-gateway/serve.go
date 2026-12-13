package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

const usageText = `Usage:
  file-gateway [--root DIR] [--socket PATH]
  file-gateway cleanup [--dry-run] [--socket PATH]

file-gateway serves file transfers on a private Unix socket (mode 0600, this user only).
cleanup asks the gateway running on --socket to remove expired transfers and partial uploads
from its own storage root, and prints one JSON object of the counts it reports (nonnegative
integers only); --dry-run counts without removing anything and adds "dry_run":1.
`

// handlerFunc builds the gateway's handler for a storage root: filegateway.New.
type handlerFunc func(root string) (http.Handler, error)

// defaultRoot is the transfers' only storage directory, by the contract:
// ~/.local/share/remote-dev-desktop/transfers.
func defaultRoot() string {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return ""
	}
	return filepath.Join(home, ".local", "share", "remote-dev-desktop", "transfers")
}

// defaultSocket is $XDG_RUNTIME_DIR/remote-dev-desktop/files.sock, or the same under
// /run/user/<uid> when XDG_RUNTIME_DIR is not an absolute path.
func defaultSocket() string {
	d := os.Getenv("XDG_RUNTIME_DIR")
	if !filepath.IsAbs(d) {
		d = filepath.Join("/run/user", strconv.Itoa(os.Getuid()))
	}
	return filepath.Join(d, "remote-dev-desktop", "files.sock")
}

func runServe(args []string, stderr io.Writer, newHandler handlerFunc) int {
	fl := flag.NewFlagSet("file-gateway", flag.ContinueOnError)
	fl.SetOutput(stderr)
	root := fl.String("root", defaultRoot(), "the transfers' storage directory")
	socket := fl.String("socket", defaultSocket(), "the private Unix socket to serve")
	debug := fl.Bool("debug", false, "log debug messages")
	fl.Usage = func() { fmt.Fprint(stderr, usageText, "\nFlags:\n"); fl.PrintDefaults() }
	if err := fl.Parse(args); err != nil {
		return 2
	}
	if fl.NArg() > 0 {
		fl.Usage()
		return 2
	}
	if !filepath.IsAbs(*root) {
		fmt.Fprintln(stderr, "file-gateway: --root must be an absolute path")
		return 2
	}
	if !filepath.IsAbs(*socket) {
		fmt.Fprintln(stderr, "file-gateway: --socket must be an absolute path")
		return 2
	}
	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: level}))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return serve(ctx, log, filepath.Clean(*root), filepath.Clean(*socket), newHandler, nil)
}

// serve runs the gateway until ctx ends. ready, when set, is closed once the socket accepts.
func serve(ctx context.Context, log *slog.Logger, root, socket string, newHandler handlerFunc, ready chan<- struct{}) int {
	if err := ensureRoot(root); err != nil {
		log.Error("cannot use the storage root", "error", err)
		return 1
	}
	ln, unlock, err := listenSocket(socket)
	if err != nil {
		log.Error("cannot listen on the socket", "error", err)
		return 1
	}
	defer unlock()
	h, err := newHandler(root)
	if err != nil {
		ln.Close()
		log.Error("cannot start the gateway", "error", err)
		return 1
	}
	// No ReadTimeout or WriteTimeout: uploads and zip downloads stream for as long as they
	// take. Headers must arrive promptly, and idle connections are closed.
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute,
		MaxHeaderBytes: 64 << 10, ErrorLog: slog.NewLogLogger(log.Handler(), slog.LevelWarn)}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	log.Info("serving", "socket", socket, "root", root)
	if ready != nil {
		close(ready)
	}
	code := 0
	select {
	case <-ctx.Done():
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Error("server stopped", "error", err)
			code = 1
		}
	}
	sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		_ = srv.Close() // transfers still streaming after the grace period are cut off
	}
	return code
}

// ensureRoot makes the storage root, and any missing parents, with mode 0700, and checks it
// is a real directory of this user's (not a symlink) that no one else can enter. An existing
// directory is never changed: one open to the group or others (a wrong --root such as /tmp or
// the home directory) is refused, and so are /, the home directory and every directory above
// it.
func ensureRoot(root string) error {
	root = filepath.Clean(root)
	if root == "/" {
		return fmt.Errorf("%s: not a storage root", root)
	}
	if home, err := os.UserHomeDir(); err == nil && filepath.IsAbs(home) {
		if rel, err := filepath.Rel(root, filepath.Clean(home)); err == nil && filepath.IsLocal(rel) {
			return fmt.Errorf("%s: the home directory or above it is not a storage root", root)
		}
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	return checkPrivateDir(root)
}

// checkPrivateDir checks that dir is a real directory (not a symlink) of this user's with no
// access for the group or others. It changes nothing.
func checkPrivateDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() || !ownedByMe(fi) {
		return fmt.Errorf("%s: want a directory of this user's", dir)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s: mode %04o lets others in; want a private directory (0700)", dir, fi.Mode().Perm())
	}
	return nil
}

// listenSocket listens on the private socket. Its directory is made with mode 0700 when
// missing; an existing one is never changed, and must be this user's and closed to everyone
// else. A lock file beside the socket keeps a single instance: a second gateway fails rather
// than take the socket over. With the lock held, a leftover socket of this user's that refuses
// connections (ECONNREFUSED) is stale and removed; anything else at the path (a socket that
// answers, times out or is someone else's, or any other file) is refused and left alone. The
// returned listener accepts this user's connections only. unlock releases the lock.
func listenSocket(path string) (ln net.Listener, unlock func(), err error) {
	dir := filepath.Dir(path)
	if err := os.Mkdir(dir, 0o700); err == nil {
		// Ours, just made: set exactly 0700 whatever the umask took away.
		if err := os.Chmod(dir, 0o700); err != nil {
			return nil, nil, err
		}
	} else if !errors.Is(err, fs.ErrExist) {
		return nil, nil, err
	}
	if err := checkPrivateDir(dir); err != nil {
		return nil, nil, err
	}
	unlock, err = lockFile(path + ".lock")
	if err != nil {
		return nil, nil, err
	}
	fail := func(err error) (net.Listener, func(), error) { unlock(); return nil, nil, err }
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode().Type() != fs.ModeSocket {
			return fail(fmt.Errorf("%s exists and is not a socket", path))
		}
		if !ownedByMe(fi) {
			return fail(fmt.Errorf("%s is another user's socket", path))
		}
		c, err := net.DialTimeout("unix", path, time.Second)
		if err == nil {
			c.Close()
			return fail(fmt.Errorf("%s: another process is serving it", path))
		}
		if !errors.Is(err, syscall.ECONNREFUSED) {
			return fail(fmt.Errorf("%s: cannot tell whether the socket is stale", path))
		}
		if err := os.Remove(path); err != nil {
			return fail(err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fail(err)
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		return fail(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		l.Close()
		return fail(err)
	}
	return peerListener{Listener: l, uid: os.Getuid()}, unlock, nil
}

// peerListener accepts connections from its own user only.
type peerListener struct {
	net.Listener
	uid int
}

func (l peerListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if uid, err := peerUID(c); err == nil && uid == l.uid {
			return c, nil
		}
		c.Close()
	}
}
