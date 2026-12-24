// Package filegateway is the file transfer gateway: managed directories (mounts), upload
// requests and download snapshots under one storage root, served over HTTP. The public
// routes under /desk-api/transfers are for the signed-in browser through desktop-server's
// proxy; the private routes under /control/ are for agents (with X-File-Session) and the
// local service tools. The handler trusts its caller (a 0600 Unix socket); the proxy checks
// the browser's Origin.
package filegateway

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	publicPrefix  = "/desk-api/transfers"
	privatePrefix = "/control/transfers"
	sessionHeader = "X-File-Session"

	kindMount, kindUpload, kindDownload            = "mount", "upload", "download"
	accessUpload, accessDownload, accessBoth       = "upload", "download", "both"
	statusActive, statusCompleted                  = "active", "completed"
	statusUnmounted, statusStaging                 = "unmounted", "staging"
	maxJSONBody                              int64 = 64 << 10
)

// limits are the gateway's thresholds; tests use tiny ones.
type limits struct {
	maxFileBytes      int64 // per file
	reserveBytes      int64 // free space kept on the filesystem
	maxConcurrent     int   // simultaneous ordinary transfers (a zip counts once)
	maxRanges         int   // separate slots for parallel file reads
	maxUploadFiles    int   // files per upload request or mount (default max_files)
	maxDownloadFiles  int   // files per download snapshot (above maxUploadFiles: zip only)
	maxRequestFiles   int   // max_files of an upload request answered with one archive
	defaultTTLHours   int
	maxTTLHours       int
	maxSensitiveHours int
	stagingMaxAge     time.Duration // staging snapshots older than this are cleaned up
	maxListed         int           // directory entries read per listing
}

func productionLimits() limits {
	return limits{
		maxFileBytes: 5 << 30, reserveBytes: 5 << 30, maxConcurrent: 4, maxRanges: 16,
		maxUploadFiles: 50, maxDownloadFiles: 200, maxRequestFiles: 10000,
		defaultTTLHours: 336, maxTTLHours: 336, maxSensitiveHours: 24,
		stagingMaxAge: time.Hour, maxListed: 10000,
	}
}

type gateway struct {
	root      string
	lim       limits
	now       func() time.Time
	freeSpace func(path string) (int64, error)
	sem       chan struct{}
	ranges    chan struct{}
	handler   http.Handler

	mu       sync.Mutex
	recs     map[string]*record // by current id
	partials map[string]bool    // partial files being written
	reserved int64              // bytes of uploads in flight, not yet in storage
}

// New returns the gateway's handler over the storage root (created, mode 0700, if needed).
func New(root string) (http.Handler, error) {
	g, err := newGateway(root, productionLimits())
	if err != nil {
		return nil, err
	}
	return g.handler, nil
}

type scope struct {
	agent   bool
	session string
}

func (g *gateway) routes() http.Handler {
	m := http.NewServeMux()
	P, Q := publicPrefix, privatePrefix
	m.HandleFunc("GET "+P, g.pub(g.list))
	m.HandleFunc("POST "+P, g.pub(g.create))
	m.HandleFunc("GET "+P+"/{id}", g.pub(g.get))
	m.HandleFunc("DELETE "+P+"/{id}", g.pub(g.remove))
	m.HandleFunc("PUT "+P+"/{id}/files/{name}", g.pub(g.putFile))
	m.HandleFunc("GET "+P+"/{id}/files/{name}", g.pub(g.getFile))
	m.HandleFunc("DELETE "+P+"/{id}/files/{name}", g.pub(g.deleteFile))
	m.HandleFunc("GET "+P+"/{id}/zip", g.pub(g.zip))
	m.HandleFunc("POST "+P+"/{id}/complete", g.pub(g.complete))
	m.HandleFunc("POST "+P+"/{id}/unmount", g.pub(g.unmount))
	m.HandleFunc("POST "+P+"/{id}/mount", g.pub(g.mount))

	m.HandleFunc("GET "+Q, g.agt(g.list))
	m.HandleFunc("POST "+Q, g.agt(g.create))
	m.HandleFunc("GET "+Q+"/{id}", g.agt(g.get))
	m.HandleFunc("DELETE "+Q+"/{id}", g.agt(g.remove))
	m.HandleFunc("PUT "+Q+"/{id}/files/{name}", g.agt(g.putFile))
	m.HandleFunc("POST "+Q+"/{id}/complete", g.agt(g.complete))
	m.HandleFunc("POST "+Q+"/{id}/unmount", g.agt(g.unmount))
	m.HandleFunc("POST "+Q+"/{id}/mount", g.agt(g.mount))

	m.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
	m.HandleFunc("POST /control/cleanup", g.cleanupHandler)
	m.HandleFunc("GET /control/events", g.events)
	m.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeErr(w, http.StatusNotFound, "not found")
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
		h.Set("Referrer-Policy", "no-referrer")
		p := r.URL.Path
		if p == Q || strings.HasPrefix(p, Q+"/") {
			if !sessionRE.MatchString(r.Header.Get(sessionHeader)) {
				writeErr(w, http.StatusUnauthorized, "missing or invalid session")
				return
			}
		} else if r.Header.Get(sessionHeader) != "" {
			writeErr(w, http.StatusBadRequest, "session header not allowed here")
			return
		}
		m.ServeHTTP(w, r)
	})
}

// pub wraps a browser route: mutations need X-Desk-Request: 1 (the proxy checks Origin).
func (g *gateway) pub(h func(http.ResponseWriter, *http.Request, scope)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Header.Get("X-Desk-Request") != "1" {
			writeErr(w, http.StatusForbidden, "missing X-Desk-Request header")
			return
		}
		h(w, r, scope{})
	}
}

// agt wraps an agent route; the session header was checked in routes.
func (g *gateway) agt(h func(http.ResponseWriter, *http.Request, scope)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h(w, r, scope{agent: true, session: r.Header.Get(sessionHeader)})
	}
}

var (
	idRE      = regexp.MustCompile(`^[0-9a-f]{32}$`)
	sessionRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	extRE     = regexp.MustCompile(`^\.[a-z0-9]{1,16}(\.[a-z0-9]{1,16})?$`)
)

// validName accepts a flat file name, exactly as internal/transfers/client.go's validName
// does (keep the two identical): dotfiles such as .env are allowed; "", ".", "..", .git, a
// separator, surrounding whitespace, invalid UTF-8, control and format (bidi) characters and
// line separators are refused, and a name is at most 255 bytes. Other punctuation is safe on
// Linux, and names travel URL-encoded.
func validName(n string) bool {
	if n == "" || len(n) > 255 || n == "." || n == ".." || !utf8.ValidString(n) {
		return false
	}
	if strings.TrimSpace(n) != n || strings.EqualFold(n, ".git") {
		return false
	}
	for _, r := range n {
		if r == '/' || r == '\\' || r == utf8.RuneError || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) ||
			r == '\u2028' || r == '\u2029' {
			return false
		}
	}
	return true
}

func validText(s string, max int, multiline bool) bool {
	if !utf8.ValidString(s) || utf8.RuneCountInString(s) > max {
		return false
	}
	for _, c := range s {
		if (c < 0x20 && !(multiline && (c == '\n' || c == '\t'))) || c == 0x7f || (c >= 0x80 && c < 0xa0) {
			return false
		}
	}
	return true
}

type createReq struct {
	Title      string   `json:"title"`
	Kind       string   `json:"kind"`
	Access     string   `json:"access"`
	Sensitive  bool     `json:"sensitive"`
	Message    string   `json:"message"`
	MinFiles   *int     `json:"min_files"`
	MaxFiles   *int     `json:"max_files"`
	Extensions []string `json:"extensions"`
	TTLHours   *int     `json:"ttl_hours"`
}

type agentCreateReq struct {
	createReq
	SessionTitle string `json:"session_title"`
}

// newRecord validates a Create and returns the record it describes, or a message.
func (g *gateway) newRecord(c *createReq, sc scope, sessionTitle string) (*record, string) {
	if strings.TrimSpace(c.Title) == "" || !validText(c.Title, 200, false) {
		return nil, "invalid title"
	}
	if !validText(c.Message, 2000, true) {
		return nil, "invalid message"
	}
	if !validText(sessionTitle, 200, false) {
		return nil, "invalid session_title"
	}
	switch c.Kind {
	case kindMount:
		if c.Access != accessUpload && c.Access != accessDownload && c.Access != accessBoth {
			return nil, "invalid access"
		}
		if c.MinFiles != nil {
			return nil, "min_files applies to upload and download only"
		}
	case kindUpload:
		// An agent's upload request is upload-only; the browser's Personal Inbox may also
		// read back what it uploaded (access both).
		if sc.agent && c.Access != accessUpload {
			return nil, "upload requests need access upload"
		}
		if !sc.agent && c.Access != accessUpload && c.Access != accessBoth {
			return nil, "upload requests need access upload or both"
		}
	case kindDownload:
		if !sc.agent {
			return nil, "download snapshots are created by agents"
		}
		if c.Access != accessDownload {
			return nil, "download snapshots need access download"
		}
	default:
		return nil, "invalid kind"
	}
	if len(c.Extensions) > 32 {
		return nil, "too many extensions"
	}
	for i, e := range c.Extensions {
		if !extRE.MatchString(e) || slices.Contains(c.Extensions[:i], e) {
			return nil, "invalid extensions"
		}
	}
	rec := &record{
		Title: c.Title, Kind: c.Kind, Access: c.Access, Sensitive: c.Sensitive, Message: c.Message,
		Extensions: c.Extensions, Status: statusActive,
	}
	if c.MinFiles != nil {
		rec.MinFiles = *c.MinFiles
		if rec.MinFiles < 1 {
			return nil, "invalid min_files"
		}
	}
	if c.MaxFiles != nil {
		rec.MaxFiles = *c.MaxFiles
		if rec.MaxFiles < 1 {
			return nil, "invalid max_files"
		}
	}
	switch c.Kind {
	case kindUpload:
		if rec.MinFiles == 0 {
			rec.MinFiles = 1
		}
		if rec.MaxFiles == 0 {
			rec.MaxFiles = max(g.lim.maxUploadFiles, rec.MinFiles)
		}
		if rec.MaxFiles > g.lim.maxUploadFiles && (rec.MaxFiles > g.lim.maxRequestFiles || !extAllowed("a.zip", rec.Extensions)) {
			return nil, "max_files above the file limit needs .zip allowed (send one archive)"
		}
	case kindDownload:
		rec.Status = statusStaging
		if rec.MaxFiles > g.lim.maxDownloadFiles {
			return nil, "max_files too large"
		}
	case kindMount:
		if rec.MaxFiles > g.lim.maxUploadFiles {
			return nil, "max_files too large"
		}
	}
	if rec.MinFiles > 0 && rec.MaxFiles > 0 && rec.MinFiles > rec.MaxFiles {
		return nil, "min_files above max_files"
	}
	ttl, maxTTL := g.lim.defaultTTLHours, g.lim.maxTTLHours
	if c.Sensitive {
		maxTTL = g.lim.maxSensitiveHours
		ttl = min(ttl, maxTTL)
	}
	if c.TTLHours != nil {
		ttl = *c.TTLHours
	}
	if ttl < 1 || ttl > maxTTL {
		return nil, "invalid ttl_hours"
	}
	now := g.now()
	rec.CreatedAt = now.UnixMilli()
	rec.ExpiresAt = now.Add(time.Duration(ttl) * time.Hour).UnixMilli()
	if sc.agent {
		rec.SessionID, rec.SessionTitle = sc.session, sessionTitle
	}
	return rec, ""
}

func extAllowed(name string, exts []string) bool {
	if len(exts) == 0 {
		return true
	}
	l := strings.ToLower(name)
	for _, e := range exts {
		// >= so ".env" also allows the dotfile named exactly .env, as the desktop does.
		if len(l) >= len(e) && strings.HasSuffix(l, e) {
			return true
		}
	}
	return false
}

func decodeJSON(r *http.Request, v any) bool {
	if ct := r.Header.Get("Content-Type"); ct != "" && !strings.HasPrefix(ct, "application/json") {
		return false
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, maxJSONBody))
	dec.DisallowUnknownFields()
	if dec.Decode(v) != nil {
		return false
	}
	var extra json.RawMessage
	return errors.Is(dec.Decode(&extra), io.EOF)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// writeErr sends a fixed message; no user content ever goes into one.
func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}
