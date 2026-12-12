package demogateway

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testSite = "demo.example" // tests use https://demo.example, so demos are <id>.demo.demo.example
	sessA    = "0123456789abcdef"
	sessB    = "fedcba9876543210"
)

// fakeProber is a machine whose listeners the test sets. A connection reaches the one
// loopback listener there is, unless onConnect says what the table shows after connecting.
type fakeProber struct {
	mu        sync.Mutex
	socks     map[int][]Socket
	progs     map[uint64]string
	onConnect func(port int) (listeners []Socket, server Socket, found bool, err error)
	accepted  int // Accepted calls
}

func newFakeProber() *fakeProber {
	return &fakeProber{socks: map[int][]Socket{}, progs: map[uint64]string{}}
}

// up puts a listener of this user's, held by a program named prog, on 127.0.0.1:port.
func (f *fakeProber) up(port int, inode uint64) {
	f.set(port, Socket{Addr: loopback, UID: uint32(os.Getuid()), Inode: inode}, "node")
}

func (f *fakeProber) set(port int, s Socket, prog string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.socks[port] = []Socket{s}
	f.progs[s.Inode] = prog
}

func (f *fakeProber) add(port int, s Socket, prog string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.socks[port] = append(f.socks[port], s)
	f.progs[s.Inode] = prog
}

func (f *fakeProber) down(port int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.socks, port)
}

func (f *fakeProber) Listeners(port int) ([]Socket, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.socks[port]), nil
}

func (f *fakeProber) Accepted(port int, _ netip.AddrPort) ([]Socket, Socket, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.accepted++
	if f.onConnect != nil {
		return f.onConnect(port)
	}
	ls := slices.Clone(f.socks[port])
	for _, s := range ls {
		if s.Addr.Unmap() == loopback {
			return ls, Socket{Addr: s.Addr, UID: s.UID}, true, nil
		}
	}
	return ls, Socket{}, false, nil
}

func (f *fakeProber) Program(inode uint64) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.progs[inode]
	if !ok {
		return "", errors.New("no such process")
	}
	return p, nil
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newTestGateway(t *testing.T, opts ...func(*Options)) (*Gateway, *fakeProber, *clock) {
	t.Helper()
	fp := newFakeProber()
	c := &clock{t: time.Now()}
	o := Options{Site: "https://" + testSite, Prober: fp, Now: c.Now}
	for _, f := range opts {
		f(&o)
	}
	g, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.Close)
	return g, fp, c
}

func regBody(name string, port int, session, root string) string {
	b, _ := json.Marshal(map[string]any{"name": name, "port": port, "session": session,
		"session_name": "human", "root": root, "branch": "main"})
	return string(b)
}

// control makes one control API call; hdr is header name, value pairs.
func control(g *Gateway, method, path, body string, hdr ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://unix"+path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	g.ControlHandler().ServeHTTP(rec, req)
	return rec
}

func register(t *testing.T, g *Gateway, name string, port int, session, root string) Demo {
	t.Helper()
	rec := control(g, "POST", "/demos", regBody(name, port, session, root))
	if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Fatalf("register %s: %d %s", name, rec.Code, rec.Body)
	}
	var d Demo
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func listDemos(t *testing.T, g *Gateway) []Demo {
	t.Helper()
	rec := control(g, "GET", "/demos", "")
	var out struct{ Demos []Demo }
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
		t.Fatalf("GET /demos: %d %s", rec.Code, rec.Body)
	}
	return out.Demos
}

// public makes one request to the public handler; hdr is header name, value pairs.
func public(g *Gateway, method, host, target string, hdr ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://"+host+target, nil)
	req.Host = host
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Add(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	g.PublicHandler().ServeHTTP(rec, req)
	return rec
}

func demoHost(id string) string { return id + ".demo." + testSite }

// grantFor walks the signed-in entry for d and returns the exchange path it redirects to.
func grantFor(t *testing.T, g *Gateway, d Demo, next string) string {
	t.Helper()
	target := "/demo/" + d.Name + "/" + d.ID
	if next != "" {
		target += "?next=" + url.QueryEscape(next)
	}
	rec := public(g, "GET", testSite, target, VerifiedHeader, "1")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("entry: %d %s", rec.Code, rec.Body)
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil || loc.Scheme != "https" || loc.Host != demoHost(d.ID) || loc.Path != ExchangePath {
		t.Fatalf("entry redirected to %q", rec.Header().Get("Location"))
	}
	return loc.RequestURI()
}

// signIn returns a gateway session cookie value for d.
func signIn(t *testing.T, g *Gateway, d Demo) string {
	t.Helper()
	rec := public(g, "GET", demoHost(d.ID), grantFor(t, g, d, ""))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("exchange: %d %s", rec.Code, rec.Body)
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == CookieName {
			return c.Value
		}
	}
	t.Fatal("exchange set no session cookie")
	return ""
}

func cookieHeader(v string) string { return CookieName + "=" + v }

// upstreamPort is the port of an httptest server.
func upstreamPort(t *testing.T, srv *httptest.Server) int {
	t.Helper()
	u, _ := url.Parse(srv.URL)
	p, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func noRedirects() *http.Client {
	return &http.Client{Timeout: 10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// via sends a request through the gateway server gw for host.
func via(t *testing.T, gw *httptest.Server, method, host, target string, hdr ...string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, gw.URL+target, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Add(hdr[i], hdr[i+1])
	}
	res, err := noRedirects().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	return res
}

func must(t *testing.T, cond bool, format string, args ...any) {
	t.Helper()
	if !cond {
		t.Fatalf(format, args...)
	}
}
