// Package codeview is the desktop's read-only code view. /code-view/{id} shows one directory
// on this machine, a root (a Git worktree or any project directory), as it is on disk:
// uncommitted and new files included. The page has a lazy directory tree, colored source with
// line numbers, and links to a file and line.
//
// Roots are registered only on this machine, never by a browser: desktop-server registers an
// aoe session's own directories, read from aoe's session records, and the Git worktrees of its
// repositories that its tool calls used, read from aoe's event store (see acp.go); agents can
// register other checkouts through the code_view_link MCP tool (see mcp.go). The browser names
// roots by their opaque ids and files by paths inside them.
package codeview

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/wu-sheng/remote-dev-desktop/internal/platform"
	"github.com/wu-sheng/remote-dev-desktop/web"
)

// pageCSP lets the page run only its own script and style from this server and call the
// platform API. File contents are shown as text, never as markup; with no inline script
// allowed, even markup that slipped through could not run. Only this site may frame the page:
// a code link opened inside the desktop's dashboard frame shows there.
const pageCSP = "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self'; " +
	"form-action 'none'; frame-ancestors 'self'; base-uri 'none'"

// maxConcurrent bounds the file system work the view does at once.
const maxConcurrent = 8

// Options configures the code view.
type Options struct {
	Home      string // the user's home directory
	AOEConfig string // aoe's config.toml: its session records are next to it
	StateDir  string // where the root registry lives (DefaultStateDir)
	Owner     string // whose desktop it is, for the page title
	Logger    *slog.Logger
	Now       func() time.Time
}

// Module serves the code view page and its API.
type Module struct {
	svc    *service
	log    *slog.Logger
	page   []byte
	assets map[string]asset
	sem    chan struct{}
}

type asset struct {
	body []byte
	typ  string
	etag string
}

// New returns the code view module.
func New(opt Options) *Module {
	if opt.Logger == nil {
		opt.Logger = slog.Default()
	}
	m := &Module{
		svc:    newService(opt.Home, opt.AOEConfig, opt.StateDir, opt.Now),
		log:    opt.Logger,
		page:   web.Render(web.CodeView, opt.Owner),
		assets: map[string]asset{},
		sem:    make(chan struct{}, maxConcurrent),
	}
	if m.svc.acp != nil {
		m.svc.acp.warn = opt.Logger.Warn
	}
	for name, a := range map[string]asset{
		"code-view.js":  {body: web.CodeViewJS, typ: "text/javascript; charset=utf-8"},
		"code-view.css": {body: web.CodeViewCSS, typ: "text/css; charset=utf-8"},
	} {
		sum := sha256.Sum256(a.body)
		a.etag = `"` + hex.EncodeToString(sum[:8]) + `"`
		m.assets[name] = a
	}
	return m
}

// Name is the module name on the platform.
func (*Module) Name() string { return "codeview" }

// Run has no background work: nothing is watched, every request reads what it needs.
func (*Module) Run(ctx context.Context) { <-ctx.Done() }

// Register serves the page (GET /code-view/{id}), its script and style, and the read-only
// API under /desk-api/code-view/.
func (m *Module) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /code-view/{id}", m.servePage)
	mux.HandleFunc("GET /code-view/-/{asset}", m.serveAsset)
	api := "GET " + platform.Prefix + "code-view/"
	mux.HandleFunc(api+"roots/{id}", m.api(m.rootInfo))
	mux.HandleFunc(api+"roots/{id}/tree", m.api(m.tree))
	mux.HandleFunc(api+"roots/{id}/file", m.api(m.file))
	mux.HandleFunc(api+"roots/{id}/find", m.api(m.find))
	mux.HandleFunc(api+"roots/{id}/changes", m.api(m.changes))
	mux.HandleFunc(api+"roots/{id}/diff", m.api(m.diff))
	// The session label list: the desktop's File Workspaces menu now reads aoe's live session
	// list, but desktop pages opened before that change and other API callers still read this.
	mux.HandleFunc(api+"sessions", m.api(func(*http.Request) (any, error) { return m.svc.aoe.list(), nil }))
	mux.HandleFunc(api+"sessions/{session}", m.api(m.session))
}

func secureHeaders(h http.Header) {
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Robots-Tag", "noindex")
}

func (m *Module) servePage(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	secureHeaders(h)
	if !validID(r.PathValue("id")) {
		http.NotFound(w, r)
		return
	}
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Frame-Options", "SAMEORIGIN")
	h.Set("Content-Security-Policy", pageCSP)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(m.page)
}

func (m *Module) serveAsset(w http.ResponseWriter, r *http.Request) {
	a, ok := m.assets[r.PathValue("asset")]
	h := w.Header()
	secureHeaders(h)
	if !ok {
		http.NotFound(w, r)
		return
	}
	h.Set("Content-Type", a.typ)
	h.Set("Cache-Control", "no-cache")
	h.Set("ETag", a.etag)
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(a.body))
}

var (
	errUnknownRoot = errors.New("no such code view root")
	errBusy        = errors.New("the code view is busy; try again")
)

// apiError is an error the API reports with its status and, for roots that went away, why.
func apiError(err error) (int, string) {
	switch {
	case errors.Is(err, errUnknownRoot), errors.Is(err, errNoSession):
		return http.StatusNotFound, "unknown"
	case errors.Is(err, errReplaced):
		return http.StatusGone, "replaced"
	case errors.Is(err, errGone):
		return http.StatusGone, "gone"
	case errors.Is(err, errNotFound):
		return http.StatusNotFound, ""
	case errors.Is(err, errBadPath), errors.Is(err, errNotDir), errors.Is(err, errIsDir), errors.Is(err, errNotRegular):
		return http.StatusBadRequest, ""
	case errors.Is(err, fs.ErrPermission):
		return http.StatusForbidden, ""
	case errors.Is(err, errBusy):
		return http.StatusServiceUnavailable, ""
	case errors.Is(err, errGitTooMuch):
		return http.StatusServiceUnavailable, ""
	case errors.Is(err, errGitRun):
		return http.StatusBadGateway, ""
	}
	return http.StatusInternalServerError, ""
}

func (m *Module) api(fn func(*http.Request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		secureHeaders(w.Header())
		select {
		case m.sem <- struct{}{}:
			defer func() { <-m.sem }()
		case <-r.Context().Done():
			return
		case <-time.After(10 * time.Second):
			writeError(w, errBusy)
			return
		}
		v, err := fn(r)
		if err != nil {
			code, _ := apiError(err)
			if code == http.StatusInternalServerError {
				m.log.Warn("code view", "call", r.URL.Path, "error", err)
			}
			writeError(w, err)
			return
		}
		platform.WriteJSON(w, http.StatusOK, v)
	}
}

func writeError(w http.ResponseWriter, err error) {
	code, state := apiError(err)
	msg := err.Error()
	if code == http.StatusInternalServerError {
		msg = "the code view could not read this" // details are logged, not sent
	} else if code == http.StatusForbidden {
		msg = "permission denied"
	}
	body := map[string]string{"error": msg}
	if state != "" {
		body["state"] = state
	}
	platform.WriteJSON(w, code, body)
}

// openByID finds a root by id and opens it; the caller closes it.
func (m *Module) openByID(id string) (rootEntry, *os.Root, error) {
	if !validID(id) {
		return rootEntry{}, nil, errUnknownRoot
	}
	e, ok, err := m.svc.reg.lookup(id)
	if err != nil {
		return rootEntry{}, nil, err
	}
	if !ok {
		return rootEntry{}, nil, errUnknownRoot
	}
	r, err := openRoot(e)
	if err != nil {
		return rootEntry{}, nil, err
	}
	return e, r, nil
}

// GET /desk-api/code-view/roots/{id}: the root's name, branch and whether it is Git.
func (m *Module) rootInfo(r *http.Request) (any, error) {
	e, root, err := m.openByID(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	root.Close()
	return infoOf(e), nil
}

// GET /desk-api/code-view/roots/{id}/tree?path=dir: one directory's entries.
func (m *Module) tree(r *http.Request) (any, error) {
	rel, err := cleanRel(r.URL.Query().Get("path"))
	if err != nil {
		return nil, err
	}
	e, root, err := m.openByID(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return listDir(root, e.Path, rel)
}

// GET /desk-api/code-view/roots/{id}/file?path=file: a file's text, bounded, with colors.
func (m *Module) file(r *http.Request) (any, error) {
	rel, err := cleanRel(r.URL.Query().Get("path"))
	if err != nil {
		return nil, err
	}
	e, root, err := m.openByID(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return readFile(root, e.Path, rel)
}

// GET /desk-api/code-view/sessions/{session}: the checkouts an aoe session works in, the main one first.
func (m *Module) session(r *http.Request) (any, error) {
	return m.svc.sessionRoots(r.Context(), r.PathValue("session"))
}
