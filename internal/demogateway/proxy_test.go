package demogateway

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// proxied is a demo of an upstream test server, published and signed in to.
type proxied struct {
	g      *Gateway
	fp     *fakeProber
	gw     *httptest.Server // the gateway's public listener
	up     *httptest.Server // the app
	demo   Demo
	host   string
	cookie string
}

func newProxied(t *testing.T, app http.Handler, opts ...func(*Options)) *proxied {
	t.Helper()
	g, fp, _ := newTestGateway(t, opts...)
	up := httptest.NewServer(app)
	t.Cleanup(up.Close)
	port := upstreamPort(t, up)
	fp.up(port, 1)
	d := register(t, g, "app", port, sessA, "/w/a")
	gw := httptest.NewServer(g.PublicHandler())
	t.Cleanup(gw.Close)
	return &proxied{g: g, fp: fp, gw: gw, up: up, demo: d, host: demoHost(d.ID), cookie: signIn(t, g, d)}
}

func (p *proxied) get(t *testing.T, target string, hdr ...string) *http.Response {
	t.Helper()
	return via(t, p.gw, "GET", p.host, target, append([]string{"Cookie", cookieHeader(p.cookie)}, hdr...)...)
}

func TestProxyRequestCarriesOnlyTheAppsOwn(t *testing.T) {
	seen := make(chan *http.Request, 1)
	p := newProxied(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r
		w.WriteHeader(http.StatusNoContent)
	}))
	origin := "https://" + p.host
	res := via(t, p.gw, "GET", p.host, "/a%2Fb/c?x=1;y=2&z=%ZZ",
		"Cookie", cookieHeader(p.cookie)+"; app=1; aoe_sess=desk; desk_plain=1",
		"Cookie", "__Host-rdd-other=x; theme=dark",
		"Authorization", "Basic YXBwOnNlY3JldA==",
		"Origin", origin,
		"Referer", origin+"/page?q=1",
		"X-Forwarded-For", "203.0.113.9", "X-Forwarded-Host", testSite, "X-Forwarded-Proto", "https",
		"Forwarded", "for=203.0.113.9", "X-Real-IP", "203.0.113.9", "X_Forwarded_For", "203.0.113.9",
		VerifiedHeader, "1", SessionHeader, sessA, "Via", "1.1 haproxy",
		"X-App-Header", "kept")
	must(t, res.StatusCode == http.StatusNoContent, "status %d", res.StatusCode)
	r := <-seen
	local := "http://" + p.up.Listener.Addr().String()
	must(t, r.Host == p.up.Listener.Addr().String(), "Host %q", r.Host)
	must(t, r.RequestURI == "/a%2Fb/c?x=1;y=2&z=%ZZ", "path and query changed: %q", r.RequestURI)
	must(t, r.Header.Get("Cookie") == "app=1; theme=dark", "Cookie %q", r.Header.Get("Cookie"))
	must(t, r.Header.Get("Authorization") == "Basic YXBwOnNlY3JldA==", "Authorization %q", r.Header.Get("Authorization"))
	must(t, r.Header.Get("Origin") == local && r.Header.Get("Referer") == local+"/page?q=1",
		"Origin %q, Referer %q", r.Header.Get("Origin"), r.Header.Get("Referer"))
	must(t, r.Header.Get("X-App-Header") == "kept", "an app header was dropped")
	for k := range r.Header {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "x-forwarded") || strings.HasPrefix(lk, "x_forwarded") || strings.HasPrefix(lk, "x-desktop") ||
			strings.HasPrefix(lk, "x-demo") || lk == "forwarded" || lk == "x-real-ip" || lk == "via" {
			t.Errorf("the app got %s: %q", k, r.Header[k])
		}
	}

	// A Referer from elsewhere, or of the grant exchange, is dropped.
	for _, ref := range []string{"https://evil.example/x", "https://" + testSite + "/demo/app/" + p.demo.ID + "?next=%2F",
		origin + ExchangePath + "?grant=" + strings.Repeat("A", 43), origin + "/__demo-gateway?grant=x"} {
		via(t, p.gw, "GET", p.host, "/", "Cookie", cookieHeader(p.cookie), "Referer", ref)
		r = <-seen
		must(t, r.Header.Get("Referer") == "", "Referer %q reached the app as %q", ref, r.Header.Get("Referer"))
	}
}

// TestForeignRequestsRefused: with the session cookie in hand (SameSite=Lax sends it from
// any same-site origin, such as another demo), only the demo's own pages reach the app;
// other origins get top-level GET page loads, as links make, and nothing else.
func TestForeignRequestsRefused(t *testing.T) {
	hits := make(chan string, 64)
	p := newProxied(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits <- r.Method + " " + r.URL.Path
		if r.Header.Get("Upgrade") == "websocket" {
			w.Header().Set("Upgrade", "websocket")
			w.Header().Set("Connection", "Upgrade")
			w.WriteHeader(http.StatusSwitchingProtocols)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	own, sibling := "https://"+p.host, "https://aaaaaaaaaaaaaaaa.demo."+testSite
	for _, tc := range []struct {
		method string
		hdr    []string
		code   int
	}{
		{"GET", []string{"Sec-Fetch-Site", "same-origin", "Sec-Fetch-Mode", "cors", "Origin", own}, 200},
		{"POST", []string{"Sec-Fetch-Site", "same-origin", "Sec-Fetch-Mode", "cors", "Origin", own}, 200},
		{"GET", []string{"Sec-Fetch-Site", "none", "Sec-Fetch-Mode", "navigate", "Sec-Fetch-Dest", "document"}, 200},
		{"GET", []string{"Sec-Fetch-Site", "same-site", "Sec-Fetch-Mode", "navigate", "Sec-Fetch-Dest", "document"}, 200},
		{"GET", []string{"Sec-Fetch-Site", "cross-site", "Sec-Fetch-Mode", "navigate", "Sec-Fetch-Dest", "document"}, 200},
		{"GET", nil, 200}, // no fetch metadata, no Origin: a tool
		{"GET", []string{"Sec-Fetch-Site", "same-site", "Sec-Fetch-Mode", "cors", "Origin", sibling}, 403},
		{"GET", []string{"Sec-Fetch-Site", "same-site", "Sec-Fetch-Mode", "no-cors", "Sec-Fetch-Dest", "image"}, 403},
		{"GET", []string{"Sec-Fetch-Site", "same-site", "Sec-Fetch-Mode", "navigate", "Sec-Fetch-Dest", "iframe"}, 403},
		{"POST", []string{"Sec-Fetch-Site", "same-site", "Sec-Fetch-Mode", "navigate", "Sec-Fetch-Dest", "document", "Origin", sibling}, 403},
		{"GET", []string{"Sec-Fetch-Site", "same-site", "Sec-Fetch-Mode", "navigate", "Sec-Fetch-Dest", "document", "Sec-Purpose", "prefetch"}, 403},
		{"GET", []string{"Sec-Fetch-Site", "cross-site", "Sec-Fetch-Mode", "cors", "Origin", "https://evil.example"}, 403},
		{"POST", []string{"Origin", sibling}, 403}, // no fetch metadata: Origin decides
		{"POST", []string{"Origin", "null"}, 403},
		{"GET", []string{"Upgrade", "websocket", "Connection", "Upgrade", "Sec-WebSocket-Version", "13", "Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==", "Origin", own}, 101},
		{"GET", []string{"Upgrade", "websocket", "Connection", "Upgrade", "Sec-WebSocket-Version", "13", "Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==", "Origin", sibling, "Sec-Fetch-Site", "same-origin"}, 403},
		{"GET", []string{"Upgrade", "websocket", "Connection", "Upgrade", "Sec-WebSocket-Version", "13", "Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==", "Origin", sibling}, 403},
	} {
		res := via(t, p.gw, tc.method, p.host, "/x", append([]string{"Cookie", cookieHeader(p.cookie)}, tc.hdr...)...)
		reached := false
		select {
		case <-hits:
			reached = true
		case <-time.After(50 * time.Millisecond):
		}
		must(t, res.StatusCode == tc.code && reached == (tc.code != 403) && res.Header.Get("Access-Control-Allow-Origin") == "",
			"%s %v: %d, reached the app %v", tc.method, tc.hdr, res.StatusCode, reached)
	}
}

// TestStreamsEndWithTheSession: an event stream or WebSocket opened under a session is
// closed when that session ends, however busy.
func TestStreamsEndWithTheSession(t *testing.T) {
	done := make(chan string, 2)
	p := newProxied(t, streamingApp(done), func(o *Options) { o.Now = time.Now; o.SessionMax = 700 * time.Millisecond })
	started := time.Now()
	events, ws, wr := openStreams(t, p)
	defer ws.Close()
	ws.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, err := wr.ReadByte()
	must(t, err != nil && !isTimeout(err), "WebSocket outlived its session: %v", err)
	_, err = io.ReadAll(events)
	took := time.Since(started)
	must(t, took < 4*time.Second, "event stream outlived its session by %v (%v)", took, err)
	for i := 0; i < 2; i++ {
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("the app's side stayed open")
		}
	}
	must(t, p.get(t, "/events").StatusCode == http.StatusUnauthorized, "session still good after its end")
}

func TestProxyResponseKeepsTheAppsAuthAndRewritesItsOrigin(t *testing.T) {
	var local string
	p := newProxied(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		switch r.URL.Path {
		case "/private":
			h.Set("WWW-Authenticate", `Basic realm="app"`)
			http.Error(w, "app login", http.StatusUnauthorized)
		case "/cookies":
			h.Add("Set-Cookie", "a=1; Domain=demo.example; Path=/; HttpOnly")
			h.Add("Set-Cookie", "b=2; Path=/x; domain=.example; Secure; SameSite=Strict")
			h.Add("Set-Cookie", CookieName+"=forged; Path=/; Secure")
			h.Add("Set-Cookie", "aoe_sess=forged")
			h.Add("Set-Cookie", "bad name=1")
			h.Set("Clear-Site-Data", `"cookies"`)
			h.Set("Alt-Svc", `h3=":443"`)
			w.WriteHeader(http.StatusOK)
		case "/to-self":
			http.Redirect(w, r, local+"/next?x=1", http.StatusFound)
		case "/to-localhost":
			http.Redirect(w, r, "http://localhost:"+strings.Split(local, ":")[2]+"/n", http.StatusFound)
		case "/to-other-port":
			http.Redirect(w, r, "http://127.0.0.1:9/", http.StatusFound)
		case "/to-relative":
			http.Redirect(w, r, "/login?back=%2F", http.StatusFound)
		case "/to-external":
			http.Redirect(w, r, "https://github.com/login/oauth/authorize?x=1", http.StatusFound)
		case "/created":
			h.Set("Location", "http://10.0.0.5/item/1")
			w.WriteHeader(http.StatusCreated)
		}
	}))
	local = "http://" + p.up.Listener.Addr().String()
	origin := "https://" + p.host

	// The app's own challenge goes to the browser as it is, even for a page load.
	res := p.get(t, "/private", "Sec-Fetch-Mode", "navigate", "Accept", "text/html")
	must(t, res.StatusCode == http.StatusUnauthorized && res.Header.Get("WWW-Authenticate") == `Basic realm="app"` && res.Header.Get("Location") == "",
		"app challenge: %d %v", res.StatusCode, res.Header)

	res = p.get(t, "/cookies")
	got := res.Header.Values("Set-Cookie")
	must(t, len(got) == 2 && got[0] == "a=1; Path=/; HttpOnly" && got[1] == "b=2; Path=/x; Secure; SameSite=Strict", "Set-Cookie %q", got)
	must(t, res.Header.Get("Clear-Site-Data") == "" && res.Header.Get("Alt-Svc") == "", "headers kept: %v", res.Header)

	for path, want := range map[string]string{
		"/to-self":      origin + "/next?x=1",
		"/to-localhost": origin + "/n",
		"/to-relative":  "/login?back=%2F",
		"/to-external":  "https://github.com/login/oauth/authorize?x=1",
	} {
		res = p.get(t, path)
		must(t, res.StatusCode == http.StatusFound && res.Header.Get("Location") == want, "%s: %d %q, want %q", path, res.StatusCode, res.Header.Get("Location"), want)
	}
	res = p.get(t, "/to-other-port")
	must(t, res.StatusCode == http.StatusBadGateway && res.Header.Get("Location") == "", "local redirect: %d %q", res.StatusCode, res.Header.Get("Location"))
	res = p.get(t, "/created")
	must(t, res.StatusCode == http.StatusCreated && res.Header.Get("Location") == "", "201 with a private Location: %d %q", res.StatusCode, res.Header.Get("Location"))
}

func TestRewriteLocation(t *testing.T) {
	const port, origin = 3000, "https://abc.demo.remotedev.ws"
	for loc, want := range map[string]string{
		"http://127.0.0.1:3000/a?b#c":    origin + "/a?b#c",
		"http://localhost:3000":          origin + "/",
		"https://LOCALHOST:3000/x":       origin + "/x",
		"http://[::1]:3000/x":            origin + "/x",
		"http://0.0.0.0:3000/x":          origin + "/x",
		"http://user:pw@127.0.0.1:3000/": origin + "/",
		"//127.0.0.1:3000/x":             origin + "/x",
		"http://2130706433:3000/x":       origin + "/x",
		"http://127.1:03000/x":           origin + "/x",
		"/path?q=1":                      "/path?q=1",
		"path":                           "path",
		"?q":                             "?q",
		"https://example.com/x":          "https://example.com/x",
		"https://remotedev.ws/desktop":   "https://remotedev.ws/desktop",
		"https://93.184.215.14/":         "https://93.184.215.14/",
	} {
		if got, ok := rewriteLocation(loc, port, origin); !ok || got != want {
			t.Errorf("%q: %q %v, want %q", loc, got, ok, want)
		}
	}
	for _, loc := range []string{
		"http://127.0.0.1:3001/", "http://127.0.0.2:3000/", "http://localhost/", "http://localhost.:8080/",
		"//localhost:5000/", "///localhost:5000/", "/\\localhost:5000/", "\\\\localhost", " http://localhost:1/",
		"ht\ttp://localhost:1/", "http:localhost:1/", "http://foo.localhost/", "http://printer.local/",
		"http://metadata.google.internal/", "http://169.254.169.254/latest", "http://10.0.0.1/", "http://192.168.1.1/",
		"http://172.16.0.1/", "http://100.100.1.1/", "http://[fe80::1]/", "http://[fd00::1]/", "http://[::ffff:127.0.0.1]/",
		"http://0x7f000001/", "http://0177.0.0.1/", "http://intranet/", "http://%6c%6fcalhost/", "http://ｌocalhost/",
		"file:///etc/passwd", "javascript:alert(1)", "vscode://x", "localhost:3000/x", "http://[::1/",
	} {
		if got, ok := rewriteLocation(loc, port, origin); ok {
			t.Errorf("%q passed as %q", loc, got)
		}
	}
}

// streamingApp serves an event stream at /events and an echoing WebSocket at /ws, and
// reports on done when the gateway hangs up either.
func streamingApp(done chan<- string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "data: one\n\n")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			done <- "events"
		case "/ws":
			if r.Header.Get("Upgrade") != "websocket" || r.Header.Get("Cookie") != "" {
				http.Error(w, "want a bare upgrade", http.StatusBadRequest)
				return
			}
			conn, brw, err := http.NewResponseController(w).Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			brw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
			brw.Flush()
			io.Copy(conn, brw.Reader) // echo until the gateway hangs up
			done <- "ws"
		}
	})
}

// openStreams opens the app's event stream (its first event read) and WebSocket (one echo
// done) through the gateway, as the demo's own page would.
func openStreams(t *testing.T, p *proxied) (io.Reader, net.Conn, *bufio.Reader) {
	t.Helper()
	events := p.get(t, "/events", "Accept", "text/event-stream", "Sec-Fetch-Site", "same-origin", "Sec-Fetch-Mode", "cors")
	er := bufio.NewReader(events.Body)
	line, err := er.ReadString('\n')
	must(t, err == nil && line == "data: one\n", "first event: %q %v", line, err)

	conn, err := net.Dial("tcp", p.gw.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(conn, "GET /ws HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\n"+
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nOrigin: https://%s\r\nSec-Fetch-Site: same-origin\r\nSec-Fetch-Mode: websocket\r\n"+
		"Cookie: %s\r\n\r\n", p.host, p.host, cookieHeader(p.cookie))
	wr := bufio.NewReader(conn)
	res, err := http.ReadResponse(wr, nil)
	must(t, err == nil && res.StatusCode == http.StatusSwitchingProtocols, "upgrade: %v %v", res, err)
	fmt.Fprint(conn, "ping")
	buf := make([]byte, 4)
	_, err = io.ReadFull(wr, buf)
	must(t, err == nil && string(buf) == "ping", "echo %q %v", buf, err)
	return er, conn, wr
}

func TestRevokeClosesStreams(t *testing.T) {
	done := make(chan string, 2)
	p := newProxied(t, streamingApp(done))
	events, ws, wr := openStreams(t, p)
	defer ws.Close()

	// Unpublishing ends both at once, at the app too.
	must(t, control(p.g, "DELETE", "/demos/"+p.demo.ID, "").Code == http.StatusNoContent, "delete")
	ws.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, err := wr.ReadByte()
	must(t, err != nil && !isTimeout(err), "WebSocket still open after revoke: %v", err)
	closed := make(chan error, 1)
	go func() { _, err := io.ReadAll(events); closed <- err }()
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("event stream still open after revoke")
	}
	got := map[string]bool{}
	for len(got) < 2 {
		select {
		case s := <-done:
			got[s] = true
		case <-time.After(3 * time.Second):
			t.Fatalf("the app's side stayed open: %v", got)
		}
	}
	// And the session is gone with the demo.
	must(t, p.get(t, "/events").StatusCode == http.StatusNotFound, "revoked demo still served")
}

func isTimeout(err error) bool {
	ne, ok := err.(net.Error)
	return ok && ne.Timeout()
}

// TestReplacedListenerFailsClosed: once the pinned socket is gone, nothing reaches whatever
// listens on the port now.
func TestReplacedListenerFailsClosed(t *testing.T) {
	hits := make(chan struct{}, 10)
	p := newProxied(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits <- struct{}{} }))
	must(t, p.get(t, "/").StatusCode == http.StatusOK, "before")
	<-hits
	p.up.Config.SetKeepAlivesEnabled(false) // no pooled connection to the old app either
	p.up.CloseClientConnections()
	p.fp.up(upstreamPort(t, p.up), 2) // a new socket took the port
	p.g.mu.Lock()
	p.g.demos[p.demo.ID].transport.CloseIdleConnections()
	p.g.mu.Unlock()
	res := p.get(t, "/")
	must(t, res.StatusCode == http.StatusServiceUnavailable, "after the listener changed: %d", res.StatusCode)
	select {
	case <-hits:
		t.Fatal("a request reached the new listener")
	default:
	}
}

// syncBuffer is a log sink the servers' goroutines can share.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestTicketsNeverLeak: through a whole sign-in, proxied requests and every error the proxy
// logs, neither the gateway's log nor the app sees a grant, a session cookie or the
// desktop's cookie, and the log holds no path or query of the app's.
func TestTicketsNeverLeak(t *testing.T) {
	var logs syncBuffer
	var mu sync.Mutex
	var seen []string
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, fmt.Sprint(r.RequestURI, r.Header))
		mu.Unlock()
		if r.URL.Path == "/away" {
			http.Redirect(w, r, "http://127.0.0.1:9/private?key=s3cr3t", http.StatusFound)
		}
	}))
	t.Cleanup(app.Close)
	g, fp, _ := newTestGateway(t, func(o *Options) {
		o.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	port := upstreamPort(t, app)
	fp.up(port, 1)
	d := register(t, g, "app", port, sessA, "/w/a")
	gw := httptest.NewServer(g.PublicHandler())
	t.Cleanup(gw.Close)
	host := demoHost(d.ID)

	// A page load without a session, back through the entry with its path, the exchange
	// and on to the page.
	nav := []string{"Sec-Fetch-Mode", "navigate", "Sec-Fetch-Dest", "document", "Cookie", "aoe_sess=desktop-secret"}
	res := via(t, gw, "GET", host, "/s3cr3t-page?token=s3cr3t", nav...)
	entry, _ := url.Parse(res.Header.Get("Location"))
	res = via(t, gw, "GET", testSite, entry.RequestURI(), append([]string{VerifiedHeader, "1", "Sec-Fetch-Site", "same-site"}, nav...)...)
	ex, _ := url.Parse(res.Header.Get("Location"))
	grant := ex.Query().Get("grant")
	res = via(t, gw, "GET", host, ex.RequestURI(), append([]string{"Sec-Fetch-Site", "same-site"}, nav...)...)
	must(t, res.StatusCode == http.StatusSeeOther && res.Header.Get("Referrer-Policy") == "no-referrer", "exchange: %d", res.StatusCode)
	var cookie string
	for _, c := range res.Cookies() {
		cookie = c.Value
	}
	next, _ := url.Parse(res.Header.Get("Location"))
	must(t, grant != "" && cookie != "" && next.RequestURI() == "/s3cr3t-page?token=s3cr3t", "flow: %q %q %q", grant, cookie, next)
	// A browser that sent the exchange as its Referer anyway.
	ck := cookieHeader(cookie) + "; aoe_sess=desktop-secret"
	res = via(t, gw, "GET", host, next.RequestURI(), "Cookie", ck, "Referer", "https://"+host+ex.RequestURI())
	must(t, res.StatusCode == http.StatusOK, "page: %d", res.StatusCode)
	// Errors the proxy logs: an unsafe redirect, then the app gone.
	must(t, via(t, gw, "GET", host, "/away?token=s3cr3t", "Cookie", ck).StatusCode == http.StatusBadGateway, "unsafe redirect")
	fp.up(port, 2)
	must(t, via(t, gw, "GET", host, "/gone?token=s3cr3t", "Cookie", ck).StatusCode == http.StatusServiceUnavailable, "offline")
	must(t, control(g, "DELETE", "/demos/"+d.ID, "").Code == http.StatusNoContent, "delete")

	log := logs.String()
	must(t, strings.Contains(log, "unsafe-redirect") && strings.Contains(log, "offline"), "the errors were not logged: %s", log)
	for _, secret := range []string{grant, cookie, "desktop-secret", "s3cr3t", "grant="} {
		must(t, !strings.Contains(log, secret), "the log holds %q:\n%s", secret, log)
	}
	mu.Lock()
	defer mu.Unlock()
	must(t, len(seen) == 2, "the app saw %d requests", len(seen))
	for _, s := range seen {
		for _, secret := range []string{grant, cookie, "desktop-secret", CookieName, "grant", ReservedPrefix, "Referer"} {
			must(t, !strings.Contains(s, secret), "the app saw %q in %s", secret, s)
		}
	}
}

// TestConnectRaceFailsClosed: the pin is checked again once connected. Whatever the socket
// table shows then that is not this connection reaching the pinned listener closes the
// connection before any request goes over it, and the demo answers 503.
func TestConnectRaceFailsClosed(t *testing.T) {
	var conns, closed, active atomic.Int32
	var requests atomic.Int32
	up := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1) }))
	up.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		switch s {
		case http.StateNew:
			conns.Add(1)
		case http.StateActive:
			active.Add(1)
		case http.StateClosed, http.StateHijacked:
			closed.Add(1)
		}
	}
	up.Start()
	t.Cleanup(up.Close)
	g, fp, _ := newTestGateway(t)
	port := upstreamPort(t, up)
	fp.up(port, 1)
	d := register(t, g, "app", port, sessA, "/w/a")
	gw := httptest.NewServer(g.PublicHandler())
	t.Cleanup(gw.Close)
	cookie := signIn(t, g, d)
	me := uint32(os.Getuid())
	pin := Socket{Addr: loopback, UID: me, Inode: 1}

	for _, tc := range []struct {
		name   string
		table  func(int) ([]Socket, Socket, bool, error)
		checks int
	}{
		{"replaced while connecting", func(int) ([]Socket, Socket, bool, error) {
			return []Socket{{loopback, me, 99}}, Socket{Addr: loopback, UID: me}, true, nil
		}, 1},
		{"another socket joined", func(int) ([]Socket, Socket, bool, error) {
			return []Socket{pin, {loopback, me, 98}}, Socket{Addr: loopback, UID: me}, true, nil
		}, 1},
		{"another owner's end", func(int) ([]Socket, Socket, bool, error) {
			return []Socket{pin}, Socket{Addr: loopback, UID: me + 1}, true, nil
		}, 1},
		{"an IPv6 socket's end", func(int) ([]Socket, Socket, bool, error) {
			return []Socket{pin}, Socket{Addr: netip.MustParseAddr("::ffff:127.0.0.1"), UID: me}, true, nil
		}, 1},
		{"gone after connecting", func(int) ([]Socket, Socket, bool, error) {
			return nil, Socket{}, false, nil
		}, 1},
		{"the table cannot be read", func(int) ([]Socket, Socket, bool, error) {
			return nil, Socket{}, false, errors.New("too large")
		}, 1},
		{"never listed", func(int) ([]Socket, Socket, bool, error) {
			return []Socket{pin}, Socket{}, false, nil
		}, connectChecks},
	} {
		fp.mu.Lock()
		fp.onConnect, fp.accepted = tc.table, 0
		fp.mu.Unlock()
		before := conns.Load()
		res := via(t, gw, "GET", demoHost(d.ID), "/", "Cookie", cookieHeader(cookie))
		fp.mu.Lock()
		checks := fp.accepted
		fp.mu.Unlock()
		must(t, res.StatusCode == http.StatusServiceUnavailable, "%s: %d", tc.name, res.StatusCode)
		must(t, checks == tc.checks, "%s: %d readings after connecting, want %d", tc.name, checks, tc.checks)
		must(t, requests.Load() == 0 && active.Load() == 0, "%s: a request reached the listener", tc.name)
		for deadline := time.Now().Add(2 * time.Second); closed.Load() < conns.Load() && time.Now().Before(deadline); {
			time.Sleep(5 * time.Millisecond)
		}
		must(t, conns.Load() == before+1 && closed.Load() == conns.Load(), "%s: %d connections made, %d closed", tc.name, conns.Load()-before, closed.Load())
	}

	// The connection the table shows reaching the pinned listener goes through.
	fp.mu.Lock()
	fp.onConnect = nil
	fp.mu.Unlock()
	must(t, via(t, gw, "GET", demoHost(d.ID), "/", "Cookie", cookieHeader(cookie)).StatusCode == http.StatusOK, "verified connection refused")
	must(t, requests.Load() == 1, "requests %d", requests.Load())
}
