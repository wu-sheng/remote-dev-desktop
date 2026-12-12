package demos

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"sort"
	"strings"

	"github.com/wu-sheng/remote-dev-desktop/internal/codeview"
	"github.com/wu-sheng/remote-dev-desktop/internal/platform"
)

// CSRFHeader must be on every call of the desktop's that changes something. A page of another
// site cannot send it without the browser asking first (a CORS preflight), which this server
// never allows; with the exact Origin check, it keeps other sites from unpublishing demos with
// the owner's sign-in.
const CSRFHeader = "X-Desk-Request"

// Options configures the Published Demos module.
type Options struct {
	Client   *Client
	Sessions *codeview.Sessions // AoE sessions and checkouts, for names, groups and branches; nil for none
	Logger   *slog.Logger
}

// Module serves GET /desk-api/demos and DELETE /desk-api/demos/{id} for the desktop's
// Published Demos menu. Publishing is not among them: only agents publish, through the MCP
// tools.
type Module struct {
	client   *Client
	sessions *codeview.Sessions
	log      *slog.Logger
}

// New returns the Published Demos module.
func New(o Options) *Module {
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	return &Module{client: o.Client, sessions: o.Sessions, log: o.Logger}
}

// Name is the module name on the platform.
func (*Module) Name() string { return "demos" }

// Run has no background work: every list asks the gateway.
func (*Module) Run(ctx context.Context) { <-ctx.Done() }

// Register serves the list and unpublishing.
func (m *Module) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET "+platform.Prefix+"demos", m.list)
	mux.HandleFunc("DELETE "+platform.Prefix+"demos/{id}", m.unpublish)
}

// View is a demo as the desktop's menu shows it: the gateway's record with the AoE session's
// current title and group, and the project, worktree and branch of its root.
type View struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	URL    string `json:"url"` // "" when the gateway's link is not a demo link of the expected shape
	Status string `json:"status"`
	Port   int    `json:"port"`

	Session      string `json:"session"`
	SessionTitle string `json:"session_title"`
	Group        string `json:"group,omitempty"`
	// SessionState is "live", "archived", or "gone" when aoe no longer has the session.
	SessionState string `json:"session_state"`

	Root     string `json:"root"`
	Project  string `json:"project"`  // the repository's name, or the directory's without Git
	Worktree string `json:"worktree"` // the root directory's name
	Branch   string `json:"branch,omitempty"`
	Detached bool   `json:"detached,omitempty"` // Branch is the short commit id of a detached HEAD
	Git      bool   `json:"git,omitempty"`
	RootGone bool   `json:"root_gone,omitempty"`
}

func secureHeaders(h http.Header) {
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
}

// GET /desk-api/demos: {"demos": [View…]}, by project, session and worktree. With the gateway
// down, 503 {"state": "offline"}; when it fails, 502 {"state": "error"}.
func (m *Module) list(w http.ResponseWriter, r *http.Request) {
	secureHeaders(w.Header())
	ds, err := m.client.List(r.Context())
	if err != nil {
		m.fail(w, "list", err)
		return
	}
	views := make([]View, 0, len(ds))
	for _, d := range ds {
		if !validID(d.ID) {
			continue // a demo the desktop could not name to unpublish it
		}
		views = append(views, m.view(d))
	}
	sort.SliceStable(views, func(i, j int) bool {
		a, b := views[i], views[j]
		for _, p := range [][2]string{{a.Project, b.Project}, {a.SessionTitle, b.SessionTitle}, {a.Session, b.Session},
			{a.Worktree, b.Worktree}, {a.Root, b.Root}, {a.Name, b.Name}} {
			if p[0] != p[1] {
				return p[0] < p[1]
			}
		}
		return a.ID < b.ID
	})
	platform.WriteJSON(w, http.StatusOK, map[string]any{"demos": views})
}

func (m *Module) view(d Demo) View {
	v := View{ID: d.ID, Name: d.Name, Status: d.Status, Port: d.Port, Session: d.Session, SessionTitle: d.SessionName,
		SessionState: "gone", Root: d.Root, Branch: d.Branch}
	if launchURL(d.URL, "", d.Name, d.ID) {
		v.URL = d.URL
	}
	if v.Status != "running" && v.Status != "offline" {
		v.Status = "unknown"
	}
	if m.sessions != nil {
		if s, ok := m.sessions.Find(d.Session); ok {
			v.SessionTitle, v.Group, v.SessionState = s.Title, s.Group, "live"
			if s.Archived {
				v.SessionState = "archived"
			}
		}
	}
	if v.SessionTitle == "" {
		v.SessionTitle = d.Session
	}
	v.Worktree = filepath.Base(d.Root)
	v.Project = v.Worktree
	if c, ok := m.describe(d.Root); ok {
		v.Project, v.Worktree, v.Branch, v.Detached, v.Git = c.Project, c.Name, c.Branch, c.Detached, c.Git
	} else {
		v.RootGone = true
		v.Git = d.Branch != ""
	}
	return v
}

func (m *Module) describe(root string) (codeview.Checkout, bool) {
	if m.sessions == nil || !filepath.IsAbs(root) {
		return codeview.Checkout{}, false
	}
	return m.sessions.Describe(root)
}

// DELETE /desk-api/demos/{id}: ends the demo's public access, whichever session published it;
// the app keeps running. 204 when done.
func (m *Module) unpublish(w http.ResponseWriter, r *http.Request) {
	secureHeaders(w.Header())
	if err := sameOrigin(r); err != nil {
		platform.WriteJSON(w, http.StatusForbidden, map[string]string{"error": err.Error()})
		return
	}
	id := r.PathValue("id")
	if !validID(id) {
		platform.WriteJSON(w, http.StatusNotFound, map[string]string{"error": ErrNotFound.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), callTimeout)
	defer cancel()
	// The owner may unpublish any demo: no session header.
	if err := m.client.Unpublish(ctx, id, ""); err != nil {
		m.fail(w, "unpublish", err)
		return
	}
	m.log.Info("demo unpublished from the desktop", "id", id)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// fail answers a gateway failure; it is logged by kind, without request data.
func (m *Module) fail(w http.ResponseWriter, call string, err error) {
	var ge *GatewayError
	switch {
	case errors.Is(err, ErrOffline):
		platform.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"state": "offline",
			"error": "The demo gateway is not running."})
	case errors.Is(err, ErrNotFound):
		platform.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "This demo is no longer published."})
	case errors.As(err, &ge):
		m.log.Warn("demo gateway", "call", call, "status", ge.Status)
		platform.WriteJSON(w, http.StatusBadGateway, map[string]string{"state": "error", "error": ge.Error()})
	default:
		m.log.Warn("demo gateway", "call", call, "error", err)
		platform.WriteJSON(w, http.StatusBadGateway, map[string]string{"state": "error", "error": err.Error()})
	}
}

// sameOrigin lets a state change through only from the desktop page itself: with CSRFHeader,
// and an Origin that is exactly this site's (https and the Host HAProxy let through; plain
// http only on a loopback address, for a local run without HAProxy), and, where the browser
// says, a same-origin fetch.
func sameOrigin(r *http.Request) error {
	if r.Header.Get(CSRFHeader) != "1" {
		return errors.New("refused: the request does not come from the desktop page")
	}
	host := strings.ToLower(r.Host)
	origin := r.Header.Get("Origin")
	if host == "" || origin == "" || strings.ContainsAny(host, "/@ \t") {
		return errors.New("refused: the request does not say where it comes from")
	}
	if origin != "https://"+host && !(loopback(host) && origin == "http://"+host) {
		return errors.New("refused: the request comes from another site")
	}
	if s := r.Header.Get("Sec-Fetch-Site"); s != "" && s != "same-origin" {
		return errors.New("refused: the request comes from another site")
	}
	return nil
}

func loopback(hostport string) bool {
	h := hostport
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		h = host
	}
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(strings.Trim(h, "[]"))
	return ip != nil && ip.IsLoopback()
}
