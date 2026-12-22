package demogateway

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"html/template"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/wu-sheng/remote-dev-desktop/internal/platform"
)

// PublicHandler serves what HAProxy proxies to the loopback listener, by Host:
//
//   - the site's host: GET /demo/<name>/<id> and GET /demo/<name>, signed in by HAProxy;
//   - <id>.demo.<site host>, or <environment>.demo.<site host> for a static environment: the
//     grant exchange, then the app behind a gateway session;
//   - a loopback host (HAProxy's probes): GET /healthz.
//
// Any other host gets 421. The control API is never served here.
func (g *Gateway) PublicHandler() http.Handler { return http.HandlerFunc(g.servePublic) }

func (g *Gateway) servePublic(w http.ResponseWriter, r *http.Request) {
	host := strings.ToLower(r.Host)
	if host == g.mainHost {
		g.serveEntry(w, r)
		return
	}
	if label, ok := strings.CutSuffix(host, g.demoSuffix); ok && namePattern.MatchString(label) {
		g.serveDemo(w, r, label)
		return
	}
	if probeHost(host) {
		if r.URL.Path == "/healthz" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			platform.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
			return
		}
		plain(w, http.StatusNotFound, "not found")
		return
	}
	plain(w, http.StatusMisdirectedRequest, "unknown host")
}

// probeHost: no Host (HTTP/1.0, as HAProxy's checks send by default), localhost or a
// loopback address, with or without a port.
func probeHost(host string) bool {
	if host == "" {
		return true
	}
	h := host
	if hh, _, err := net.SplitHostPort(host); err == nil {
		h = hh
	}
	h = strings.TrimSuffix(strings.TrimPrefix(h, "["), "]")
	if h == "localhost" {
		return true
	}
	a, err := netip.ParseAddr(h)
	return err == nil && a.IsLoopback()
}

// serveEntry is the site's own host. HAProxy forwards /demo/ here only after its sign-in,
// marking the request with X-Desktop-Verified: 1; without that, nothing is looked up.
func (g *Gateway) serveEntry(w http.ResponseWriter, r *http.Request) {
	if vs := r.Header.Values(VerifiedHeader); len(vs) != 1 || vs[0] != "1" {
		plain(w, http.StatusForbidden, "Sign in to the desktop to open a demo.")
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		plain(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !topLevel(r) { // no grant for a script's fetch, a frame or a prefetch, same-site or not
		plain(w, http.StatusForbidden, "Open the demo in a browser tab.")
		return
	}
	name, id, ok := parseEntryPath(r.URL.EscapedPath())
	if !ok {
		g.page(w, http.StatusNotFound, pageData{Title: "No such demo", Link: g.siteOrigin + "/desktop", LinkText: "Back to the desktop"})
		return
	}
	next := cleanNext(r.URL.Query().Get("next"))
	if id == "" {
		g.chooseDemo(w, name, next)
		return
	}
	d := g.lookup(id)
	if d == nil || d.Name != name {
		g.page(w, http.StatusNotFound, pageData{Title: "No such demo",
			Message: "No demo " + name + " is published under this link. It may have been unpublished.",
			Link:    "/demo/" + name + nextQuery(next), LinkText: "Demos named " + name})
		return
	}
	if !g.listening(d.Port, d.pin) {
		g.page(w, http.StatusServiceUnavailable, pageData{Title: "Demo offline",
			Message: "The app behind " + name + " stopped, or another program took its port. Publish it again from its session."})
		return
	}
	tok, ok := g.issueGrant(id, next)
	if !ok {
		plain(w, http.StatusServiceUnavailable, "Too many sign-ins in progress; try again in a minute.")
		return
	}
	redirect(w, d.origin+ExchangePath+"?grant="+tok)
}

// parseEntryPath reads /demo/<name> or /demo/<name>/<id>, with or without a final slash.
func parseEntryPath(p string) (name, id string, ok bool) {
	rest, ok := strings.CutPrefix(p, "/demo/")
	if !ok {
		return "", "", false
	}
	parts := strings.Split(strings.TrimSuffix(rest, "/"), "/")
	if len(parts) > 2 || !namePattern.MatchString(parts[0]) || (len(parts) == 2 && !idPattern.MatchString(parts[1])) {
		return "", "", false
	}
	if len(parts) == 2 {
		id = parts[1]
	}
	return parts[0], id, true
}

// chooseDemo answers /demo/<name>: the one demo of that name, or a list to choose from.
func (g *Gateway) chooseDemo(w http.ResponseWriter, name, next string) {
	g.mu.Lock()
	var ds []*demo
	for _, d := range g.demos {
		if d.Name == name {
			ds = append(ds, d)
		}
	}
	g.mu.Unlock()
	sort.Slice(ds, func(i, j int) bool { return ds[i].seq < ds[j].seq })
	q := nextQuery(next)
	switch len(ds) {
	case 0:
		g.page(w, http.StatusNotFound, pageData{Title: "No such demo", Message: "No demo named " + name + " is published.",
			Link: g.siteOrigin + "/desktop", LinkText: "Back to the desktop"})
	case 1:
		redirect(w, "/demo/"+name+"/"+ds[0].ID+q)
	default:
		p := pageData{Title: "Choose a demo: " + name, Message: "Several sessions publish a demo of this name."}
		for _, d := range ds {
			st := g.status(d)
			label := st.SessionName
			if label == "" {
				label = "Session " + st.Session
			}
			detail := filepath.Base(st.Root)
			if st.Branch != "" {
				detail = st.Branch + " · " + detail
			}
			p.Choices = append(p.Choices, choice{Href: "/demo/" + name + "/" + st.ID + q, Label: label, Detail: detail + " · " + st.Status})
		}
		g.page(w, http.StatusOK, p)
	}
}

func (g *Gateway) issueGrant(id, next string) (string, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.demos[id] == nil {
		return "", false
	}
	if len(g.grants) >= maxGrants {
		g.pruneLocked()
		if len(g.grants) >= maxGrants {
			return "", false
		}
	}
	tok, key := newToken()
	g.grants[key] = &grant{demoID: id, next: next, expires: g.now().Add(g.grantTTL)}
	return tok, true
}

// serveDemo is a demo's host, label its first DNS label: a demo's id or a static
// environment. Nothing here trusts HAProxy's headers: every request but the grant exchange
// needs a gateway session for the very demo the host serves now before it reaches the app,
// and only that host's own pages may make requests to it.
func (g *Gateway) serveDemo(w http.ResponseWriter, r *http.Request, label string) {
	if r.URL.Path == ExchangePath {
		g.exchange(w, r, label)
		return
	}
	if strings.HasPrefix(r.URL.Path, ReservedPrefix) {
		plain(w, http.StatusNotFound, "not found")
		return
	}
	if foreign(r, g.hostOrigin(label)) {
		plain(w, http.StatusForbidden, "Requests to a demo from another site or demo are refused.")
		return
	}
	d, end := g.authorize(r, label)
	if d == nil {
		known := g.atHost(label)
		switch {
		case known == nil:
			plain(w, http.StatusNotFound, "No such demo. It may have been unpublished.")
		case isNavigation(r):
			// Back to the signed-in entry, which hands out a grant and brings the browser
			// back to the same path; with the desktop still signed in, at once and unseen.
			// Only a path on this host travels, as ?next=.
			redirect(w, g.siteOrigin+"/demo/"+known.Name+"/"+known.ID+nextQuery(requestNext(r)))
		default:
			w.Header().Set("X-Content-Type-Options", "nosniff")
			platform.WriteJSON(w, http.StatusUnauthorized, map[string]string{"error": "no demo session: open the demo from the desktop"})
		}
		return
	}
	g.forward(w, r, d, end)
}

// authorize finds the gateway session the request carries for the demo the host with label
// serves now. It returns the demo and the session's end. A session of a demo the host served
// before, such as an earlier publication of its environment, counts for nothing.
func (g *Gateway) authorize(r *http.Request, label string) (*demo, time.Time) {
	for _, c := range r.Cookies() {
		if c.Name != CookieName {
			continue
		}
		key, ok := tokenKey(c.Value)
		if !ok {
			continue
		}
		g.mu.Lock()
		s, d, now := g.sessions[key], g.atHostLocked(label), g.now()
		if s == nil || d == nil || s.demoID != d.ID || !now.Before(s.expires) {
			g.mu.Unlock()
			continue
		}
		end := s.expires
		g.mu.Unlock()
		return d, end
	}
	return nil, time.Time{}
}

// exchange turns a grant into a session on the demo's host it was issued for, then sends
// the browser on to the path it set out for. A grant works once, and only for the demo the
// host serves now; a bad one gets a page, not a redirect, so nothing can loop.
func (g *Gateway) exchange(w http.ResponseWriter, r *http.Request, label string) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		plain(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !topLevel(r) { // refused before the grant is looked at, so it is not spent either
		plain(w, http.StatusForbidden, "Open the demo in a browser tab.")
		return
	}
	key, ok := tokenKey(r.URL.Query().Get("grant"))
	g.mu.Lock()
	var gr *grant
	if ok {
		gr = g.grants[key]
		delete(g.grants, key)
	}
	d, now := g.atHostLocked(label), g.now()
	var cookie, next string
	valid := gr != nil && d != nil && gr.demoID == d.ID && now.Before(gr.expires)
	if valid {
		g.makeRoomLocked()
		var skey [32]byte
		cookie, skey = newToken()
		g.sessions[skey] = &session{demoID: d.ID, expires: now.Add(g.ttl)}
		next = gr.next
	}
	var name, id string
	if d != nil {
		name, id = d.Name, d.ID
	}
	g.mu.Unlock()
	origin := g.hostOrigin(label)
	if !valid {
		if s, _ := g.authorize(r, label); s != nil { // signed in already: a stale link
			redirect(w, origin+"/")
			return
		}
		p := pageData{Title: "Sign in again", Message: "This one-time sign-in link is no longer valid. Reopen the site to continue.",
			Link: g.siteOrigin + "/desktop", LinkText: "Back to the desktop"}
		if name != "" {
			p.Link, p.LinkText = g.siteOrigin+"/demo/"+name+"/"+id, "Open "+name+" again"
		}
		g.page(w, http.StatusForbidden, p)
		return
	}
	w.Header().Add("Set-Cookie", sessionCookie(cookie, g.ttl).String())
	redirect(w, origin+next)
}

// makeRoomLocked keeps the sessions under their cap, dropping the one ending first.
func (g *Gateway) makeRoomLocked() {
	if len(g.sessions) < maxSessions {
		return
	}
	g.pruneLocked()
	for len(g.sessions) >= maxSessions {
		var first [32]byte
		var end time.Time
		for k, s := range g.sessions {
			if end.IsZero() || s.expires.Before(end) {
				first, end = k, s.expires
			}
		}
		delete(g.sessions, first)
	}
}

func sessionCookie(v string, ttl time.Duration) *http.Cookie {
	secs := int(ttl / time.Second)
	if secs < 1 {
		secs = 1
	}
	return &http.Cookie{Name: CookieName, Value: v, Path: "/", MaxAge: secs, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode}
}

// isNavigation: a browser loading a page into its tab, which can be sent through the
// sign-in, rather than a script's fetch, an asset, a frame or a WebSocket, which gets a 401.
func isNavigation(r *http.Request) bool {
	if (r.Method != http.MethodGet && r.Method != http.MethodHead) || !topLevel(r) {
		return false
	}
	switch r.Header.Get("Sec-Fetch-Mode") {
	case "navigate":
		return true
	case "":
		return r.Header.Get("Upgrade") == "" && strings.Contains(r.Header.Get("Accept"), "text/html")
	}
	return false
}

// topLevel: by its fetch metadata, the request loads a page into a browser tab, and is not a
// prefetch. A request without fetch metadata (an older browser, a tool) passes.
func topLevel(r *http.Request) bool {
	h := r.Header
	if h.Get("Sec-Purpose") != "" || h.Get("Purpose") != "" || h.Get("X-Moz") == "prefetch" {
		return false
	}
	mode, dest := h.Get("Sec-Fetch-Mode"), h.Get("Sec-Fetch-Dest")
	return (mode == "" || mode == "navigate") && (dest == "" || dest == "document")
}

// foreign: a request to a demo that another origin made, which the demo's session cookie
// (SameSite=Lax) would still carry when that origin is same-site, such as another demo or
// the desktop. Only a top-level GET or HEAD navigation may come from elsewhere, as a link
// does. By fetch metadata where the browser sends it, else by Origin; a WebSocket's Origin
// must be the demo's own in any case, since the same-origin policy does not guard them.
func foreign(r *http.Request, origin string) bool {
	o := r.Header.Get("Origin")
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-origin", "none":
	case "":
		if o != "" && !strings.EqualFold(o, origin) {
			return true
		}
	default: // same-site, cross-site
		if (r.Method != http.MethodGet && r.Method != http.MethodHead) || !topLevel(r) ||
			r.Header.Get("Sec-Fetch-Mode") != "navigate" {
			return true
		}
	}
	if r.Header.Get("Upgrade") != "" && o != "" && !strings.EqualFold(o, origin) {
		return true
	}
	return false
}

// requestNext is the request's path and query, to come back to after the sign-in; the path
// alone when that is too long or unusual, and "/" when even that is.
func requestNext(r *http.Request) string {
	p := r.URL.EscapedPath()
	if r.URL.RawQuery != "" {
		if pq := p + "?" + r.URL.RawQuery; cleanNext(pq) == pq {
			return pq
		}
	}
	return cleanNext(p)
}

// cleanNext is next if it is a plain path (and query) on the demo's host, else "/": no
// scheme or host, no "//" or backslash a browser could read as one, no fragment, nothing
// unescaped, nothing of the gateway's own.
func cleanNext(s string) string {
	if s == "" || len(s) > 2048 || s[0] != '/' || strings.HasPrefix(s, "//") || strings.ContainsAny(s, "\\#") ||
		strings.HasPrefix(s, ReservedPrefix) {
		return "/"
	}
	for i := 0; i < len(s); i++ {
		if s[i] <= ' ' || s[i] >= 0x7f {
			return "/"
		}
	}
	if u, err := url.ParseRequestURI(s); err != nil || u.Scheme != "" || u.Host != "" {
		return "/"
	}
	return s
}

func nextQuery(next string) string {
	if next == "/" {
		return ""
	}
	return "?next=" + url.QueryEscape(next)
}

func redirect(w http.ResponseWriter, loc string) {
	h := w.Header()
	h.Set("Location", loc)
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(http.StatusSeeOther)
}

func plain(w http.ResponseWriter, code int, msg string) {
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_, _ = w.Write([]byte(msg + "\n"))
}

type pageData struct {
	Title, Message string
	Choices        []choice
	Link, LinkText string
}

type choice struct{ Href, Label, Detail string }

const pageCSS = `body{font:16px/1.5 system-ui,sans-serif;margin:0;color:#1f2328;background:#f6f8fa}` +
	`main{max-width:40rem;margin:4rem auto;padding:0 1rem}h1{font-size:1.4rem}ul{list-style:none;padding:0}` +
	`li{background:#fff;border:1px solid #d0d7de;border-radius:6px;margin:.5rem 0;padding:.75rem 1rem}` +
	`li span{display:block;color:#59636e;font-size:.9rem}`

var (
	pageTmpl = template.Must(template.New("page").Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8">` +
		`<meta name="viewport" content="width=device-width,initial-scale=1"><title>{{.Title}}</title><style>` + pageCSS + `</style></head>` +
		`<body><main><h1>{{.Title}}</h1>{{with .Message}}<p>{{.}}</p>{{end}}` +
		`{{with .Choices}}<ul>{{range .}}<li><a href="{{.Href}}">{{.Label}}</a><span>{{.Detail}}</span></li>{{end}}</ul>{{end}}` +
		`{{with .Link}}<p><a href="{{.}}">{{$.LinkText}}</a></p>{{end}}</main></body></html>`))
	pageCSP = func() string {
		sum := sha256.Sum256([]byte(pageCSS))
		return "default-src 'none'; style-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) +
			"'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
	}()
)

// page writes one of the gateway's own pages: no script, its one style sheet by hash.
func (g *Gateway) page(w http.ResponseWriter, code int, p pageData) {
	var buf bytes.Buffer
	if err := pageTmpl.Execute(&buf, p); err != nil {
		plain(w, http.StatusInternalServerError, "cannot render the page")
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", pageCSP)
	h.Set("X-Frame-Options", "DENY")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(code)
	_, _ = w.Write(buf.Bytes())
}
