package demogateway

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// errUnsafeRedirect: the app redirected the browser to a local or private address.
var errUnsafeRedirect = errors.New("the app redirected to a local address")

// buildProxy makes d's reverse proxy to 127.0.0.1:<port>. Each new connection is checked
// against the pinned listener before connecting and again once connected, before the
// transport may send anything over it; a mismatch closes it and fails closed (503). Pooled
// connections are reused without a check: they were accepted by the pinned listener.
func (g *Gateway) buildProxy(d *demo) {
	target := net.JoinHostPort("127.0.0.1", strconv.Itoa(d.Port))
	local := "http://" + target
	origin := g.demoOrigin(d.ID)
	dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	d.transport = &http.Transport{
		Proxy: nil, // never the environment's proxy
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			if !g.listening(d.Port, d.pin) {
				return nil, errOffline
			}
			c, err := dialer.DialContext(ctx, "tcp4", target)
			if err != nil {
				return nil, err
			}
			if !g.connectedToPin(c, d.Port, d.pin) {
				c.Close()
				return nil, errOffline
			}
			return c, nil
		},
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       time.Minute,
		ExpectContinueTimeout: time.Second,
		DisableCompression:    true, // the browser's Accept-Encoding goes through as it is
	}
	d.proxy = &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			in := pr.In.URL
			// The path and query exactly as the browser sent them; no userinfo, no opaque form.
			pr.Out.URL = &url.URL{Scheme: "http", Host: target, Path: in.Path, RawPath: in.RawPath, RawQuery: in.RawQuery}
			pr.Out.Host = target
			cleanRequest(pr.Out.Header, origin, local)
		},
		Transport: d.transport,
		ModifyResponse: func(res *http.Response) error {
			return cleanResponse(res.StatusCode, res.Header, d.Port, origin)
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			kind, code, msg := "upstream", http.StatusBadGateway, "The demo app is not answering."
			switch {
			case errors.Is(err, errUnsafeRedirect):
				kind, msg = "unsafe-redirect", "The demo app redirected to an address on this machine or a private network, which cannot open in your browser."
			case errors.Is(err, errOffline):
				kind, code, msg = "offline", http.StatusServiceUnavailable, "The demo app stopped, or another program took its port. Publish it again."
			case d.ctx.Err() != nil:
				kind, code, msg = "revoked", http.StatusGone, "This demo was unpublished."
			case r.Context().Err() != nil:
				kind = "canceled"
			}
			// The kind only: an error's text can carry the app's paths and queries.
			g.log.Debug("demo proxy", "demo", d.ID, "error", kind)
			plain(w, code, msg)
		},
		ErrorLog: log.New(io.Discard, "", 0),
	}
}

// forward proxies r to d until it ends, d is revoked or the session that let it in ends,
// whichever comes first; that also holds for WebSockets and event streams.
func (g *Gateway) forward(w http.ResponseWriter, r *http.Request, d *demo, end time.Time) {
	ctx, cancel := context.WithTimeout(r.Context(), end.Sub(g.now()))
	defer cancel()
	stop := context.AfterFunc(d.ctx, cancel)
	defer stop()
	d.proxy.ServeHTTP(w, r.WithContext(ctx))
}

// Request headers the app never gets: the proxy chain's forwarding and client-address
// headers and the desktop's and gateway's own. Compared in lower case with "_" as "-", as
// some app servers read them.
var (
	dropRequest = map[string]bool{
		"forwarded": true, "via": true, "x-real-ip": true, "x-client-ip": true, "true-client-ip": true,
		"cf-connecting-ip": true, "x-original-url": true, "x-rewrite-url": true, "x-original-host": true, "x-host": true,
	}
	dropRequestPrefixes = []string{"x-forwarded-", "x-desktop-", "x-demo-", "x-aoe-", "x-haproxy-"}
	// desktopCookies are the desktop's and HAProxy's cookies, never the app's.
	desktopCookies = map[string]bool{"aoe_sess": true, "aoe_test_sess": true, "desk_plain": true}
)

func droppedRequestHeader(k string) bool {
	k = strings.ReplaceAll(strings.ToLower(k), "_", "-")
	if dropRequest[k] {
		return true
	}
	for _, p := range dropRequestPrefixes {
		if strings.HasPrefix(k, p) {
			return true
		}
	}
	return false
}

// reservedCookie: the gateway's session (any rdd cookie) and the desktop's cookies.
func reservedCookie(name string) bool {
	n := strings.ToLower(name)
	return strings.HasPrefix(n, "__host-rdd") || strings.HasPrefix(n, "__secure-rdd") || desktopCookies[n]
}

// cleanRequest leaves the app its own credentials (Authorization, its cookies) and takes
// everything of the gateway's and the desktop's out. The app sees itself at its local
// origin: Host is 127.0.0.1:<port>, and an Origin or Referer of the demo's origin is
// rewritten to it. A Referer from elsewhere, or of the gateway's own paths (the grant
// exchange), is dropped.
func cleanRequest(h http.Header, origin, local string) {
	for k := range h {
		if droppedRequestHeader(k) {
			delete(h, k)
		}
	}
	if vs := h.Values("Cookie"); len(vs) > 0 {
		var keep []string
		for _, v := range vs {
			for _, part := range strings.Split(v, ";") {
				p := strings.TrimSpace(part)
				name, _, _ := strings.Cut(p, "=")
				if p != "" && !reservedCookie(strings.TrimSpace(name)) {
					keep = append(keep, p)
				}
			}
		}
		h.Del("Cookie")
		if len(keep) > 0 {
			h.Set("Cookie", strings.Join(keep, "; "))
		}
	}
	if o := h.Get("Origin"); strings.EqualFold(o, origin) {
		h.Set("Origin", local)
	}
	if ref := h.Get("Referer"); ref != "" {
		if rest, ok := strings.CutPrefix(ref, origin); ok && (rest == "" || rest[0] == '/') &&
			!strings.HasPrefix(rest, strings.TrimSuffix(ReservedPrefix, "/")) {
			if rest == "" {
				rest = "/"
			}
			h.Set("Referer", local+rest)
		} else {
			h.Del("Referer")
		}
	}
}

// cleanResponse keeps the app's response, its status, WWW-Authenticate and cookies
// included, except: a Location to the app's own local origin points at the demo's origin
// instead; a redirect anywhere else local fails (errUnsafeRedirect); a cookie loses its
// Domain, and one with a reserved name is dropped; Clear-Site-Data (it would clear the
// desktop's sign-in too) and Alt-Svc go.
func cleanResponse(status int, h http.Header, port int, origin string) error {
	for _, k := range []string{"Location", "Content-Location"} {
		vs := h.Values(k)
		if len(vs) == 0 {
			continue
		}
		h.Del(k)
		for _, v := range vs {
			nv, ok := rewriteLocation(v, port, origin)
			if !ok {
				if k == "Location" && status >= 300 && status < 400 {
					return errUnsafeRedirect
				}
				continue
			}
			h.Add(k, nv)
		}
	}
	if vs := h.Values("Set-Cookie"); len(vs) > 0 {
		h.Del("Set-Cookie")
		for _, v := range vs {
			if c, ok := cleanSetCookie(v); ok {
				h.Add("Set-Cookie", c)
			}
		}
	}
	for _, k := range []string{"Clear-Site-Data", "Alt-Svc", "Set-Cookie2"} {
		h.Del(k)
	}
	return nil
}

// cleanSetCookie is the cookie without its Domain attribute, so it stays on the demo's host;
// false for one the browser could not read or with a reserved name.
func cleanSetCookie(v string) (string, bool) {
	c, err := http.ParseSetCookie(v)
	if err != nil || reservedCookie(c.Name) {
		return "", false
	}
	parts := strings.Split(v, ";")
	out := parts[:1]
	for _, p := range parts[1:] {
		k, _, _ := strings.Cut(p, "=")
		if !strings.EqualFold(strings.TrimSpace(k), "domain") {
			out = append(out, p)
		}
	}
	return strings.Join(out, ";"), true
}

// rewriteLocation reads a redirect target as a browser would (surrounding spaces and
// controls trimmed, tabs and newlines removed, "\" as "/", any number of slashes before a
// host) and returns what to send: the same target, the demo's origin in place of the app's
// local one, or false for any other local or private address.
func rewriteLocation(v string, port int, origin string) (string, bool) {
	s := strings.TrimFunc(v, func(r rune) bool { return r <= ' ' })
	s = strings.Map(func(r rune) rune {
		switch r {
		case '\t', '\n', '\r':
			return -1
		case '\\':
			return '/'
		}
		return r
	}, s)
	scheme, rest := "", s
	if i := strings.IndexByte(s, ':'); i > 0 && isScheme(s[:i]) {
		scheme, rest = strings.ToLower(s[:i]), s[i+1:]
		if scheme != "http" && scheme != "https" {
			return "", false
		}
	} else if !strings.HasPrefix(s, "//") {
		return s, true // a path, query or fragment on the demo's own host
	}
	authority := strings.TrimLeft(rest, "/")
	end := strings.IndexAny(authority, "/?#")
	if end < 0 {
		end = len(authority)
	}
	authority, tail := authority[:end], authority[end:]
	if at := strings.LastIndexByte(authority, '@'); at >= 0 {
		authority = authority[at+1:]
	}
	host, p, ok := splitAuthority(authority)
	if !ok {
		return "", false
	}
	if p == 0 {
		p = 443
		if scheme == "http" {
			p = 80
		}
	}
	if appHost(host) && p == port {
		if !strings.HasPrefix(tail, "/") {
			tail = "/" + tail
		}
		return origin + tail, true
	}
	if localHost(host) {
		return "", false
	}
	return v, true
}

// isScheme: a URL scheme, a letter and then letters, digits, "+", "-" or ".".
func isScheme(s string) bool {
	for i, c := range s {
		letter := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
		if !letter && (i == 0 || !(c >= '0' && c <= '9' || c == '+' || c == '-' || c == '.')) {
			return false
		}
	}
	return s != ""
}

// splitAuthority splits host[:port], percent-decoding the host and lowering its case. A
// host that is not plain ASCII, or a bad port, is not ok: what a browser makes of it is not
// worth guessing.
func splitAuthority(a string) (host string, port int, ok bool) {
	h, ps := a, ""
	if strings.HasPrefix(a, "[") {
		i := strings.IndexByte(a, ']')
		if i < 0 {
			return "", 0, false
		}
		h, ps = a[:i+1], a[i+1:]
		if ps != "" && ps[0] != ':' {
			return "", 0, false
		}
		ps = strings.TrimPrefix(ps, ":")
	} else if i := strings.LastIndexByte(a, ':'); i >= 0 {
		h, ps = a[:i], a[i+1:]
	}
	if ps != "" {
		n, err := strconv.Atoi(ps)
		if err != nil || n < 0 || n > 65535 || strings.Trim(ps, "0123456789") != "" {
			return "", 0, false
		}
		port = n
	}
	h, err := url.PathUnescape(h)
	if err != nil {
		return "", 0, false
	}
	for i := 0; i < len(h); i++ {
		if h[i] <= ' ' || h[i] >= 0x7f {
			return "", 0, false
		}
	}
	return strings.TrimRight(strings.ToLower(h), "."), port, true
}

// appHost: a name for the app's own listener as apps print it.
func appHost(host string) bool {
	if host == "localhost" {
		return true
	}
	a, isIP, ok := hostAddr(host)
	return isIP && ok && (a == loopback || a.IsUnspecified() || a == netip.IPv6Loopback())
}

var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// localHost: an address a browser would look for on its own machine or network: loopback,
// private, link-local (cloud metadata included), shared (100.64/10) and unspecified
// addresses, names without a dot, and the local-only domains.
func localHost(host string) bool {
	if a, isIP, ok := hostAddr(host); isIP {
		return !ok || a.IsLoopback() || a.IsPrivate() || a.IsUnspecified() || a.IsLinkLocalUnicast() ||
			a.IsLinkLocalMulticast() || a.IsInterfaceLocalMulticast() || cgnat.Contains(a) || (a.Is4() && a.As4()[0] == 0)
	}
	if !strings.Contains(host, ".") {
		return true
	}
	for _, suf := range []string{".localhost", ".local", ".internal", ".lan", ".home.arpa", ".localdomain"} {
		if strings.HasSuffix(host, suf) {
			return true
		}
	}
	return false
}

// hostAddr reads host as a browser does when it is an address: "[v6]", or IPv4 in any of
// the forms the URL standard takes (127.1, 0x7f.0.0.1, 2130706433). isIP says the browser
// would read it as one; ok that it is a valid one.
func hostAddr(host string) (addr netip.Addr, isIP, ok bool) {
	if strings.HasPrefix(host, "[") {
		a, err := netip.ParseAddr(strings.TrimSuffix(strings.TrimPrefix(host, "["), "]"))
		return a.Unmap(), true, err == nil && a.Zone() == ""
	}
	parts := strings.Split(host, ".")
	last := parts[len(parts)-1]
	if !numericLabel(last) {
		return netip.Addr{}, false, false
	}
	if len(parts) > 4 {
		return netip.Addr{}, true, false
	}
	var v uint64
	for i, p := range parts {
		n, good := ipv4Number(p)
		if !good {
			return netip.Addr{}, true, false
		}
		if i < len(parts)-1 {
			if n > 255 {
				return netip.Addr{}, true, false
			}
			v |= n << (8 * (3 - i))
		} else {
			if n >= 1<<(8*(5-len(parts))) {
				return netip.Addr{}, true, false
			}
			v |= n
		}
	}
	return netip.AddrFrom4([4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)}), true, true
}

// numericLabel: a label the URL standard reads as an IPv4 number, decimal or 0x hex.
func numericLabel(s string) bool {
	if s == "" {
		return false
	}
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
		return strings.Trim(s[2:], "0123456789abcdefABCDEF") == ""
	}
	return strings.Trim(s, "0123456789") == ""
}

// ipv4Number reads one IPv4 part: decimal, 0x hex or 0-led octal.
func ipv4Number(s string) (uint64, bool) {
	if s == "" {
		return 0, false
	}
	base := 10
	switch {
	case len(s) >= 2 && (s[:2] == "0x" || s[:2] == "0X"):
		s, base = s[2:], 16
	case len(s) >= 2 && s[0] == '0':
		s, base = s[1:], 8
	}
	if s == "" {
		return 0, true
	}
	n, err := strconv.ParseUint(s, base, 32)
	return n, err == nil
}
