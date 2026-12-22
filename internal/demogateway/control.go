package demogateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/wu-sheng/remote-dev-desktop/internal/platform"
)

// DefaultSocketPath is the control socket: $XDG_RUNTIME_DIR/remote-dev-desktop/demo.sock,
// or "" when XDG_RUNTIME_DIR is not an absolute path.
func DefaultSocketPath() string {
	d := os.Getenv("XDG_RUNTIME_DIR")
	if !filepath.IsAbs(d) {
		return ""
	}
	return filepath.Join(d, "remote-dev-desktop", "demo.sock")
}

// ControlHandler serves the control API, for the private Unix socket only:
//
//	GET    /demos       {"demos": [Demo…]}, the oldest first
//	POST   /demos       register {"name","port","session","session_name","root","branch"}, and for a
//	                    static environment "environment" and "project" too: 201 with the new Demo,
//	                    or 200 with the same one already published; 409 for an environment
//	                    reserved for another project or served by a running demo, 503 when its
//	                    reservation or the publication catalog cannot be read or written.
//	                    With resume_id, listener_inode and X-Demo-Session, reconnect
//	                    only the specified existing publication and socket.
//	DELETE /demos/{id}  revoke it at once: 204. With X-Demo-Session, only that session's.
func (g *Gateway) ControlHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /demos", func(w http.ResponseWriter, r *http.Request) {
		platform.WriteJSON(w, http.StatusOK, map[string]any{"demos": g.list()})
	})
	mux.HandleFunc("POST /demos", g.createDemo)
	mux.HandleFunc("DELETE /demos/{id}", g.deleteDemo)
	return mux
}

func controlError(w http.ResponseWriter, code int, msg string) {
	platform.WriteJSON(w, code, map[string]string{"error": msg})
}

// owner is the X-Demo-Session a call carries: "" without one, ok false when malformed.
func owner(r *http.Request) (string, bool) {
	vs := r.Header.Values(SessionHeader)
	switch {
	case len(vs) == 0:
		return "", true
	case len(vs) == 1 && sessionPattern.MatchString(vs[0]):
		return vs[0], true
	}
	return "", false
}

func (g *Gateway) createDemo(w http.ResponseWriter, r *http.Request) {
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		controlError(w, http.StatusUnsupportedMediaType, "send the demo as application/json")
		return
	}
	var in struct {
		Name          string `json:"name"`
		Port          int    `json:"port"`
		Session       string `json:"session"`
		SessionName   string `json:"session_name"`
		Root          string `json:"root"`
		Branch        string `json:"branch"`
		Environment   string `json:"environment"`
		Project       string `json:"project"`
		ResumeID      string `json:"resume_id"`
		ListenerInode uint64 `json:"listener_inode"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			controlError(w, http.StatusRequestEntityTooLarge, "the request is too large")
			return
		}
		controlError(w, http.StatusBadRequest, "want {name, port, session, session_name, root, branch[, environment, project]}: "+err.Error())
		return
	}
	if _, err := dec.Token(); err != io.EOF {
		controlError(w, http.StatusBadRequest, "want one JSON object")
		return
	}
	reg := registration{Name: in.Name, Port: in.Port, Session: in.Session, SessionName: in.SessionName, Root: in.Root, Branch: in.Branch,
		Environment: in.Environment, Project: in.Project}
	if err := checkRegistration(reg); err != nil {
		controlError(w, http.StatusBadRequest, err.Error())
		return
	}
	who, ok := owner(r)
	if !ok {
		controlError(w, http.StatusBadRequest, SessionHeader+" must be one 16-character session id")
		return
	}
	if who != "" && who != reg.Session {
		controlError(w, http.StatusForbidden, "a session can publish demos for itself only")
		return
	}
	if in.ResumeID != "" || in.ListenerInode != 0 {
		if !idPattern.MatchString(in.ResumeID) || in.ListenerInode == 0 || who == "" {
			controlError(w, http.StatusBadRequest, "resume requires a publication id, listener inode and session header")
			return
		}
	}
	d, created, err := g.register(reg, in.ResumeID, in.ListenerInode)
	switch {
	case errors.Is(err, errConflict):
		controlError(w, http.StatusConflict, err.Error())
	case errors.Is(err, errClosed), errors.Is(err, errStore):
		controlError(w, http.StatusServiceUnavailable, err.Error())
	case err != nil:
		controlError(w, http.StatusBadRequest, err.Error())
	case created:
		platform.WriteJSON(w, http.StatusCreated, d)
	default:
		platform.WriteJSON(w, http.StatusOK, d)
	}
}

func (g *Gateway) deleteDemo(w http.ResponseWriter, r *http.Request) {
	who, ok := owner(r)
	if !ok {
		controlError(w, http.StatusBadRequest, SessionHeader+" must be one 16-character session id")
		return
	}
	found, allowed, err := g.unregister(r.PathValue("id"), who)
	switch {
	case err != nil:
		controlError(w, http.StatusServiceUnavailable, err.Error())
	case !found:
		controlError(w, http.StatusNotFound, "no such demo")
	case !allowed:
		controlError(w, http.StatusForbidden, "this demo belongs to another session")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// checkRegistration checks the shape of a registration; checkTarget checks its port.
func checkRegistration(r registration) error {
	switch {
	case !namePattern.MatchString(r.Name):
		return errors.New("name: want a slug of lowercase letters, digits and inner hyphens, at most 63 characters")
	case !sessionPattern.MatchString(r.Session):
		return errors.New("session: want the aoe session's 16-character id")
	case r.Port < 1024 || r.Port > 65535:
		return fmt.Errorf("port %d: want an unprivileged port, 1024 to 65535", r.Port)
	case !filepath.IsAbs(r.Root) || filepath.Clean(r.Root) != r.Root || !displayable(r.Root, 4096):
		return errors.New("root: want the worktree's clean absolute path")
	case !displayable(r.SessionName, 256):
		return errors.New("session_name: want printable text, at most 256 bytes")
	case !displayable(r.Branch, 256):
		return errors.New("branch: want printable text, at most 256 bytes")
	case r.Environment == "" && r.Project != "":
		return errors.New("project: only with an environment")
	case r.Environment != "" && !validEnvironment(r.Environment):
		return errors.New("environment: want one DNS label of lowercase letters, digits and inner hyphens, at most 63 " +
			"characters, and not 16 characters of a-z and 2-7, the shape of a demo's random id")
	case r.Environment != "" && !cleanAbs(r.Project):
		return errors.New("project: want the clean absolute path that names the project (its common Git directory, or the directory itself)")
	}
	return nil
}

// displayable: valid UTF-8 of at most max bytes, without control characters.
func displayable(s string, max int) bool {
	if len(s) > max || !utf8.ValidString(s) {
		return false
	}
	for _, c := range s {
		if unicode.IsControl(c) {
			return false
		}
	}
	return true
}

// ListenControl listens on the control socket at path: in a directory of this user's with
// mode 0700 (made if missing), the socket itself 0600. A socket left by a stopped gateway
// is replaced; a live one is an error. Connections from other users are dropped.
func ListenControl(path string) (net.Listener, error) {
	if !filepath.IsAbs(path) {
		return nil, fmt.Errorf("control socket %q: want an absolute path", path)
	}
	dir := filepath.Dir(path)
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() || !ownedByMe(fi) {
		return nil, fmt.Errorf("%s: want a directory of this user's", dir)
	}
	if fi.Mode().Perm() != 0o700 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return nil, err
		}
	}
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode().Type() != fs.ModeSocket {
			return nil, fmt.Errorf("%s exists and is not a socket", path)
		}
		if c, err := net.DialTimeout("unix", path, time.Second); err == nil {
			c.Close()
			return nil, fmt.Errorf("%s: another demo-gateway is serving it", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		l.Close()
		return nil, err
	}
	return peerListener{Listener: l, uid: uint32(os.Getuid())}, nil
}

// peerListener accepts connections from its own user only.
type peerListener struct {
	net.Listener
	uid uint32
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
