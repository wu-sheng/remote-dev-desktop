package transfers

import (
	"context"
	"errors"
	"io"
	"log"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/wu-sheng/remote-dev-desktop/internal/platform"
)

// Limits of the proxy.
const (
	maxJSONBody = 64 << 10 // a Create the browser sends
	maxZipNames = 200      // name= parameters of one zip download
)

// Options configures the file transfers module.
type Options struct {
	Socket string // the files service's socket
	Logger *slog.Logger
}

// Module proxies the desktop's file transfer calls, /desk-api/transfers…, to the files service's
// socket, streaming uploads and downloads both ways. Only the routes of the desktop's API pass,
// each path is checked segment by segment and rebuilt, the query is rebuilt from the names a zip
// download asks for, and only the headers a call needs are passed on: never cookies,
// authorization, forwarding headers or the agents' X-File-Session.
type Module struct {
	log   *slog.Logger
	proxy *httputil.ReverseProxy
}

// New returns the file transfers module.
func New(o Options) *Module {
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	m := &Module{log: o.Logger}
	m.proxy = &httputil.ReverseProxy{
		Rewrite:        m.rewrite,
		Transport:      newTransport(o.Socket, 2*time.Minute),
		FlushInterval:  -1, // a zip is written as it is made
		ModifyResponse: modifyResponse,
		ErrorHandler:   m.proxyError,
		// The proxy's own log lines can quote a request's URL, with a file's name in it.
		ErrorLog: log.New(io.Discard, "", 0),
	}
	return m
}

// Name is the module name on the platform.
func (*Module) Name() string { return "transfers" }

// Run has no background work: the files service does it.
func (*Module) Run(ctx context.Context) { <-ctx.Done() }

// Register serves every call under WebPrefix; anything but the API's routes is a 404.
func (m *Module) Register(mux *http.ServeMux) {
	mux.HandleFunc(WebPrefix, m.serve)
	mux.HandleFunc(WebPrefix+"/", m.serve)
}

// route is a checked call: the path and query sent on, and whether it returns a file.
type route struct {
	path, query string
	download    bool
	file        bool // individual file reads support byte ranges, streamed ZIPs do not
	json        bool // the request has a JSON body
	raw         bool // the request has a raw body (a file)
}

type routeError struct {
	status int
	msg    string
}

var (
	errNoRoute   = &routeError{http.StatusNotFound, "not found"}
	errNoMethod  = &routeError{http.StatusMethodNotAllowed, "method not allowed"}
	errBadName   = &routeError{http.StatusBadRequest, "invalid file name"}
	errBadQuery  = &routeError{http.StatusBadRequest, "invalid query"}
	errTooMany   = &routeError{http.StatusBadRequest, "too many files asked for"}
	errBadTarget = &routeError{http.StatusBadRequest, "invalid request target"}
)

// parse checks a request's method, path and query against the desktop's API. It reads the path
// as the browser sent it (escaped), so an encoded slash, backslash, dot segment or control
// character cannot change which route or file a call names.
func parse(r *http.Request) (route, *routeError) {
	if r.URL.Opaque != "" || r.URL.User != nil || r.URL.Fragment != "" || strings.ContainsAny(r.RequestURI, "#\\") {
		return route{}, errBadTarget
	}
	if r.RequestURI != "" && !strings.HasPrefix(r.RequestURI, "/") {
		return route{}, errBadTarget // absolute-form or authority-form
	}
	esc := r.URL.EscapedPath()
	if esc != WebPrefix && !strings.HasPrefix(esc, WebPrefix+"/") {
		return route{}, errNoRoute
	}
	rest := strings.TrimPrefix(esc, WebPrefix)
	var segs []string
	if rest != "" {
		segs = strings.Split(rest[1:], "/")
	}
	for _, s := range segs {
		if s == "" {
			return route{}, errNoRoute // a trailing or doubled slash
		}
	}
	noQuery := func() *routeError {
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			return errBadQuery
		}
		return nil
	}
	m := r.Method
	switch {
	case len(segs) == 0:
		if m != http.MethodGet && m != http.MethodPost {
			return route{}, errNoMethod
		}
		if e := noQuery(); e != nil {
			return route{}, e
		}
		return route{path: WebPrefix, json: m == http.MethodPost}, nil
	case !validID(segs[0]):
		return route{}, errNoRoute
	}
	id := segs[0]
	base := WebPrefix + "/" + id
	switch {
	case len(segs) == 1:
		if m != http.MethodGet && m != http.MethodDelete {
			return route{}, errNoMethod
		}
		if e := noQuery(); e != nil {
			return route{}, e
		}
		return route{path: base}, nil
	case len(segs) == 2 && segs[1] == "zip":
		if m != http.MethodGet {
			return route{}, errNoMethod
		}
		q, e := zipQuery(r.URL.RawQuery)
		if e != nil {
			return route{}, e
		}
		return route{path: base + "/zip", query: q, download: true}, nil
	case len(segs) == 2 && (segs[1] == "complete" || segs[1] == "unmount" || segs[1] == "mount"):
		if m != http.MethodPost {
			return route{}, errNoMethod
		}
		if e := noQuery(); e != nil {
			return route{}, e
		}
		return route{path: base + "/" + segs[1]}, nil
	case len(segs) == 3 && segs[1] == "files":
		name, err := url.PathUnescape(segs[2])
		if err != nil || !validName(name) || !canonicalEscape(segs[2], name) {
			return route{}, errBadName
		}
		if e := noQuery(); e != nil {
			return route{}, e
		}
		rt := route{path: base + "/files/" + escapeComponent(name)}
		switch m {
		case http.MethodPut:
			rt.raw = true
		case http.MethodGet, http.MethodHead:
			rt.download, rt.file = true, true
		case http.MethodDelete:
		default:
			return route{}, errNoMethod
		}
		return rt, nil
	}
	return route{}, errNoRoute
}

// zipQuery rebuilds a zip download's query: only name= parameters, each a valid file name, at
// most maxZipNames; none means every file.
func zipQuery(raw string) (string, *routeError) {
	if raw == "" {
		return "", nil
	}
	if strings.ContainsAny(raw, ";") {
		return "", errBadQuery
	}
	var out []string
	for _, kv := range strings.Split(raw, "&") {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k != "name" {
			return "", errBadQuery
		}
		n, err := url.PathUnescape(v)
		// Browsers write an apostrophe in a URL's query as %27 even where
		// encodeURIComponent left it alone, so %27 counts as its canonical spelling here.
		if err != nil || !validName(n) || !canonicalEscape(strings.ReplaceAll(v, "%27", "'"), n) {
			return "", errBadName
		}
		if len(out) == maxZipNames {
			return "", errTooMany
		}
		out = append(out, "name="+escapeComponent(n))
	}
	return strings.Join(out, "&"), nil
}

// canonicalEscape: raw is name as encodeURIComponent writes it (hex digits in either case), so
// nothing a browser would have escaped, such as ';', '+' or '&', reaches the service unescaped
// and no name has two spellings.
func canonicalEscape(raw, name string) bool {
	b := []byte(raw)
	for i := 0; i < len(b); i++ {
		if b[i] == '%' && i+2 < len(b) {
			b[i+1], b[i+2] = upperHex(b[i+1]), upperHex(b[i+2])
		}
	}
	return string(b) == escapeComponent(name)
}

func upperHex(c byte) byte {
	if 'a' <= c && c <= 'f' {
		return c - 'a' + 'A'
	}
	return c
}

func (m *Module) serve(w http.ResponseWriter, r *http.Request) {
	secureHeaders(w.Header())
	rt, rerr := parse(r)
	if rerr != nil {
		platform.WriteJSON(w, rerr.status, map[string]string{"error": rerr.msg})
		return
	}
	if err := checkOrigin(r); err != nil {
		platform.WriteJSON(w, http.StatusForbidden, map[string]string{"error": err.Error()})
		return
	}
	switch {
	case rt.json:
		if ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); ct != "application/json" {
			platform.WriteJSON(w, http.StatusUnsupportedMediaType, map[string]string{"error": "the request must be JSON"})
			return
		}
		if r.ContentLength > maxJSONBody {
			platform.WriteJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request too large"})
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxJSONBody)
	case rt.raw:
	default:
		if r.ContentLength > 0 || len(r.TransferEncoding) > 0 {
			platform.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "this call takes no body"})
			return
		}
		r.Body = http.NoBody
		r.ContentLength = 0
	}
	ctx := context.WithValue(r.Context(), routeKey{}, rt)
	m.proxy.ServeHTTP(w, r.WithContext(ctx))
}

type routeKey struct{}

// rewrite builds the request to the socket from the checked route alone. Every header the
// browser sent is dropped but the few a call needs.
func (m *Module) rewrite(pr *httputil.ProxyRequest) {
	rt, _ := pr.In.Context().Value(routeKey{}).(route)
	in, out := pr.In, pr.Out
	out.URL = &url.URL{Scheme: "http", Host: "files", Path: mustUnescape(rt.path), RawPath: rt.path, RawQuery: rt.query}
	out.Host = in.Host
	out.Header = http.Header{}
	if rt.json || rt.raw {
		if ct := in.Header.Get("Content-Type"); ct != "" && !strings.ContainsAny(ct, "\r\n") {
			out.Header.Set("Content-Type", ct)
		}
	}
	// One range per request keeps the response a single attachment. Ignore
	// multipart or ambiguous requests and let the client see a full 200.
	if rt.file && in.Method == http.MethodGet {
		ranges, validators := in.Header.Values("Range"), in.Header.Values("If-Range")
		if len(ranges) == 1 && len(validators) <= 1 && strings.HasPrefix(ranges[0], "bytes=") && !strings.Contains(ranges[0], ",") {
			out.Header.Set("Range", ranges[0])
			if len(validators) == 1 {
				out.Header.Set("If-Range", validators[0])
			}
		}
	}
	if in.Method != http.MethodGet && in.Method != http.MethodHead {
		// Checked by checkOrigin: the files service may check them again.
		out.Header.Set(CSRFHeader, "1")
		out.Header.Set("Origin", in.Header.Get("Origin"))
	}
	out.Header.Set("Accept", "application/json, application/octet-stream, application/zip")
	out.Header.Set("Accept-Encoding", "identity")
}

func mustUnescape(p string) string {
	u, err := url.PathUnescape(p)
	if err != nil {
		return "/"
	}
	return u
}

// modifyResponse keeps the service from setting cookies or anything the browser would treat as
// a page, and makes a file a download, never a preview.
func modifyResponse(resp *http.Response) error {
	h := resp.Header
	for _, k := range []string{"Set-Cookie", "Set-Cookie2", "Access-Control-Allow-Origin", "Access-Control-Allow-Credentials",
		"Access-Control-Allow-Headers", "Access-Control-Allow-Methods", "Location", "Refresh", "Link", "Alt-Svc", "Clear-Site-Data",
		"Server", "X-Powered-By"} {
		h.Del(k)
	}
	secureHeaders(h)
	if h.Get("Cache-Control") == "" {
		h.Set("Cache-Control", "no-store")
	}
	rt, _ := resp.Request.Context().Value(routeKey{}).(route)
	ok := resp.StatusCode >= 200 && resp.StatusCode <= 299
	if rt.download && ok {
		h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
		cd := h.Get("Content-Disposition")
		if disp, _, err := mime.ParseMediaType(cd); err != nil || disp != "attachment" {
			h.Set("Content-Disposition", "attachment")
		}
		if ct := h.Get("Content-Type"); ct == "" || !(strings.HasPrefix(ct, "application/octet-stream") || strings.HasPrefix(ct, "application/zip")) {
			h.Set("Content-Type", "application/octet-stream")
		}
		return nil
	}
	// Every other answer is JSON.
	h.Del("Content-Disposition")
	if ct, _, _ := mime.ParseMediaType(h.Get("Content-Type")); ct != "application/json" {
		h.Set("Content-Type", "application/json")
	}
	h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
	return nil
}

// proxyError answers a failure to reach the service. It is logged by kind only: the error
// quotes the request's URL, which names files.
func (m *Module) proxyError(w http.ResponseWriter, r *http.Request, err error) {
	var se *socketError
	switch {
	case errors.Is(err, ErrOffline):
		platform.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "The file transfer service is not running."})
	case errors.As(err, &se):
		m.log.Warn("file transfer service socket", "error", se.msg)
		platform.WriteJSON(w, http.StatusBadGateway, map[string]string{"error": "The file transfer service cannot be reached."})
	case errors.Is(err, context.Canceled):
		// The browser went away.
	default:
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			platform.WriteJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request too large"})
			return
		}
		m.log.Warn("file transfer service call failed", "method", r.Method, "kind", errKind(err))
		platform.WriteJSON(w, http.StatusBadGateway, map[string]string{"error": "The file transfer service failed."})
	}
}

func errKind(err error) string {
	var ne net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.As(err, &ne) && ne.Timeout():
		return "timeout"
	case errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF):
		return "connection closed"
	}
	return "other"
}

func secureHeaders(h http.Header) {
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
}

// checkOrigin lets a call through only from the desktop page itself. Every change needs
// CSRFHeader and an Origin that is exactly this site's (https and the Host HAProxy let through;
// plain http only on a loopback address), as for Published Sites. A read must not come from
// another site either, a demo's subdomain included: an Origin it sends must be this site's,
// and Sec-Fetch-Site, where the browser sends it, same-origin (or none, typed in by the user).
func checkOrigin(r *http.Request) error {
	host := strings.ToLower(r.Host)
	if host == "" || strings.ContainsAny(host, "/@ \t\\") {
		return errors.New("refused: the request does not say where it is going")
	}
	origin := r.Header.Get("Origin")
	sameSite := func() bool { return origin == "https://"+host || loopback(host) && origin == "http://"+host }
	site := r.Header.Get("Sec-Fetch-Site")
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		if origin != "" && !sameSite() {
			return errors.New("refused: the request comes from another site")
		}
		if site != "" && site != "same-origin" && site != "none" {
			return errors.New("refused: the request comes from another site")
		}
		return nil
	}
	if r.Header.Get(CSRFHeader) != "1" {
		return errors.New("refused: the request does not come from the desktop page")
	}
	if origin == "" {
		return errors.New("refused: the request does not say where it comes from")
	}
	if !sameSite() {
		return errors.New("refused: the request comes from another site")
	}
	if site != "" && site != "same-origin" {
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
