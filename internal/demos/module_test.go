package demos

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wu-sheng/remote-dev-desktop/internal/codeview"
)

type desk struct {
	g   *fakeGateway
	w   *world
	mux *http.ServeMux
	log *bytes.Buffer
}

func newDesk(t *testing.T) *desk {
	t.Helper()
	d := &desk{g: newGateway(t), w: newWorld(t), mux: http.NewServeMux(), log: &bytes.Buffer{}}
	New(Options{Client: NewClient(d.g.sock), Sessions: codeview.NewSessions(d.w.home, d.w.aoe, d.w.state),
		Logger: slog.New(slog.NewTextHandler(d.log, nil))}).Register(d.mux)
	return d
}

// do sends a request as HAProxy passes it on: Host is the site, the browser's cookie comes along.
func (d *desk) do(method, path string, hdr map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, nil)
	r.Host = "remotedev.ws"
	r.Header.Set("Cookie", "aoe_sess=SECRET-COOKIE")
	r.Header.Set("Authorization", "Bearer SECRET-TOKEN")
	for k, v := range hdr {
		if v == "" {
			r.Header.Del(k)
		} else {
			r.Header.Set(k, v)
		}
	}
	rec := httptest.NewRecorder()
	d.mux.ServeHTTP(rec, r)
	return rec
}

func (d *desk) list(t *testing.T) (int, []View, map[string]string) {
	t.Helper()
	rec := d.do("GET", "/desk-api/demos", nil)
	if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("headers = %v", rec.Header())
	}
	if rec.Code != 200 {
		var e map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &e)
		return rec.Code, nil, e
	}
	var v struct {
		Demos []View `json:"demos"`
	}
	must(t, json.Unmarshal(rec.Body.Bytes(), &v))
	return rec.Code, v.Demos, nil
}

var okDelete = map[string]string{CSRFHeader: "1", "Origin": "https://remotedev.ws", "Sec-Fetch-Site": "same-origin"}

func TestListShowsSitesAndTheirSessions(t *testing.T) {
	d := newDesk(t)
	if code, ds, _ := d.list(t); code != 200 || ds == nil || len(ds) != 0 {
		t.Fatalf("empty = %d %v", code, ds)
	}
	site := "https://remotedev.ws/demo/"
	d.g.add(
		Demo{ID: "zz1", Name: "install", Port: 3001, Session: sessLive, SessionName: "old title", Root: d.w.second,
			Branch: "stale", URL: site + "install/zz1", Status: "running"},
		Demo{ID: "aa1", Name: "dashboard", Port: 3000, Session: sessLive, SessionName: "AI agent monitoring", Root: d.w.main,
			Branch: "main", URL: site + "dashboard/aa1", Status: "offline"},
		Demo{ID: "bb1", Name: "other", Port: 4000, Session: sessOther, SessionName: "Other repo", Root: d.w.other,
			URL: "javascript:alert(1)", Status: "weird"},
		Demo{ID: "cc1", Name: "old", Port: 4001, Session: sessArchived, SessionName: "Old work", Root: d.w.main,
			URL: site + "old/cc1", Status: "running"},
		Demo{ID: "dd1", Name: "gone", Port: 4002, Session: "eeeeeeeeeeeeeeee", SessionName: "Removed session",
			Root: filepath.Join(d.w.base, "deleted", "tree"), Branch: "feature", URL: site + "gone/dd1", Status: "running"},
		Demo{ID: "ee1", Name: "trashed", Session: "cccccccccccccccc", SessionName: "Trashed", URL: site + "trashed/ee1", Status: "running"},
		Demo{ID: "ff1", Name: "wrong", Session: "cccccccccccccccc", URL: site + "other/ff1", Status: "running"},
		Demo{ID: "../x", Name: "bad", Session: sessLive},
	)
	rec := d.do("GET", "/desk-api/demos", nil)
	if rec.Code != 200 {
		t.Fatalf("list = %d %s", rec.Code, rec.Body)
	}
	// One flat list by name: each site's name, link, status and, while aoe has its session, the
	// session's current title. Nothing about worktrees, branches, ports or stale session names.
	// Each link is the demo's own origin, made from the gateway's /demo/<name>/<id> link; a link
	// of another shape, or for another demo, is none.
	want := `{"demos":[` +
		`{"id":"aa1","name":"dashboard","url":"https://aa1.demo.remotedev.ws/","status":"offline","session_title":"AI agent monitoring"},` +
		`{"id":"dd1","name":"gone","url":"https://dd1.demo.remotedev.ws/","status":"running"},` +
		`{"id":"zz1","name":"install","url":"https://zz1.demo.remotedev.ws/","status":"running","session_title":"AI agent monitoring"},` +
		`{"id":"cc1","name":"old","url":"https://cc1.demo.remotedev.ws/","status":"running","session_title":"Old work"},` +
		`{"id":"bb1","name":"other","url":"","status":"unknown","session_title":"Other repo"},` +
		`{"id":"ee1","name":"trashed","url":"https://ee1.demo.remotedev.ws/","status":"running"},` +
		`{"id":"ff1","name":"wrong","url":"","status":"running"}]}`
	if got := strings.TrimSpace(rec.Body.String()); got != want {
		t.Errorf("list:\n%s\nwant:\n%s", got, want)
	}
	for _, leak := range []string{d.w.base, "stale", "feature", "old title", "Removed session", "3001", "port", "root", "branch", "session\""} {
		if strings.Contains(rec.Body.String(), leak) {
			t.Errorf("the list carries %q: %s", leak, rec.Body)
		}
	}
	for _, c := range d.g.seen() {
		if c.Header.Get("Cookie") != "" || c.Header.Get("Authorization") != "" {
			t.Errorf("the browser's credentials reached the gateway: %v", c.Header)
		}
	}
}

func TestListOfflineAndErrors(t *testing.T) {
	d := newDesk(t)
	d.g.fail(500, `{"error":"broken"}`)
	if code, _, e := d.list(t); code != 502 || e["state"] != "error" || !strings.Contains(e["error"], "broken") {
		t.Errorf("gateway error = %d %v", code, e)
	}
	os.Remove(d.g.sock)
	if code, _, e := d.list(t); code != 503 || e["state"] != "offline" || e["error"] != "The demo gateway is not running." {
		t.Errorf("offline = %d %v", code, e)
	}
	// Without a sessions index (no aoe config), sites still list, alone; a custom port is kept.
	g := newGateway(t)
	g.add(Demo{ID: "aa1", Name: "x", Session: sessLive, SessionName: "human", Root: "/no/such/dir", URL: "https://Desk.Example:8443/demo/x/aa1", Status: "running"})
	mux := http.NewServeMux()
	New(Options{Client: NewClient(g.sock)}).Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/desk-api/demos", nil))
	if got := strings.TrimSpace(rec.Body.String()); got != `{"demos":[{"id":"aa1","name":"x","url":"https://aa1.demo.desk.example:8443/","status":"running"}]}` {
		t.Errorf("without sessions = %s", got)
	}
}

func TestUnpublishFromTheDesktop(t *testing.T) {
	d := newDesk(t)
	d.g.add(Demo{ID: "aa1", Name: "dashboard", Session: sessOther, SessionName: "Other repo", Status: "running"})
	refused := []map[string]string{
		{CSRFHeader: "", "Origin": "https://remotedev.ws"},                                    // no custom header (a form post)
		{CSRFHeader: "0", "Origin": "https://remotedev.ws"},                                   // not the desktop's value
		{CSRFHeader: "1", "Origin": ""},                                                       // no Origin
		{CSRFHeader: "1", "Origin": "https://evil.example"},                                   // another site
		{CSRFHeader: "1", "Origin": "https://remotedev.ws.evil.example"},                      // a lookalike
		{CSRFHeader: "1", "Origin": "http://remotedev.ws"},                                    // plain http on the public name
		{CSRFHeader: "1", "Origin": "https://remotedev.ws:18443"},                             // another port is another origin
		{CSRFHeader: "1", "Origin": "null"},                                                   // a sandboxed frame
		{CSRFHeader: "1", "Origin": "https://remotedev.ws", "Sec-Fetch-Site": "cross-site"},   // the browser says so
		{CSRFHeader: "1", "Origin": "https://remotedev.ws", "Sec-Fetch-Site": "same-site"},    // a sibling subdomain
		{CSRFHeader: "1", "Origin": "https://remotedev.ws/", "Sec-Fetch-Site": "same-origin"}, // not exactly the origin
		{CSRFHeader: "1", "Origin": "https://REMOTEDEV.WS.", "Sec-Fetch-Site": "same-origin"}, // nor a variant of it
		{CSRFHeader: "1", "Origin": "https://remotedev.ws", "Sec-Fetch-Site": "none"},         // typed into the address bar
		{CSRFHeader: "1", "Origin": "https://remotedev.ws@evil.example", "Sec-Fetch-Site": "same-origin"},
	}
	for _, h := range refused {
		if rec := d.do("DELETE", "/desk-api/demos/aa1", h); rec.Code != 403 {
			t.Errorf("%v = %d %s", h, rec.Code, rec.Body)
		}
	}
	for _, c := range d.g.seen() {
		if c.Method == "DELETE" {
			t.Fatalf("a refused request reached the gateway: %+v", c)
		}
	}
	if len(d.g.published()) != 1 {
		t.Fatal("the demo went away")
	}
	// Publishing and every other method are not served here: only agents publish.
	for _, m := range []string{"POST", "PUT", "PATCH"} {
		if rec := d.do(m, "/desk-api/demos", okDelete); rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s /desk-api/demos = %d", m, rec.Code)
		}
		if rec := d.do(m, "/desk-api/demos/aa1", okDelete); rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s /desk-api/demos/aa1 = %d", m, rec.Code)
		}
	}
	// The owner unpublishes any session's demo, without naming a session.
	rec := d.do("DELETE", "/desk-api/demos/aa1", okDelete)
	if rec.Code != 204 || rec.Body.Len() != 0 {
		t.Fatalf("unpublish = %d %s", rec.Code, rec.Body)
	}
	calls := d.g.seen()
	del := calls[len(calls)-1]
	if del.Method != "DELETE" || del.Path != "/demos/aa1" || del.Header.Get(SessionHeader) != "" ||
		del.Header.Get("Cookie") != "" || del.Header.Get("Authorization") != "" || del.Header.Get("Origin") != "" {
		t.Errorf("gateway DELETE = %+v", del)
	}
	if len(d.g.published()) != 0 {
		t.Error("the demo is still published")
	}
	// A browser without Sec-Fetch-Site still gets through with the header and the origin.
	d.g.add(Demo{ID: "bb1", Name: "x", Session: sessLive})
	if rec := d.do("DELETE", "/desk-api/demos/bb1", map[string]string{CSRFHeader: "1", "Origin": "https://remotedev.ws"}); rec.Code != 204 {
		t.Errorf("without Sec-Fetch-Site = %d %s", rec.Code, rec.Body)
	}
	if rec := d.do("DELETE", "/desk-api/demos/aa1", okDelete); rec.Code != 404 || !strings.Contains(rec.Body.String(), "no longer published") {
		t.Errorf("unpublished twice = %d %s", rec.Code, rec.Body)
	}
	before := len(d.g.seen())
	if rec := d.do("DELETE", "/desk-api/demos/Bad.Id", okDelete); rec.Code != 404 {
		t.Errorf("bad id = %d", rec.Code)
	}
	if len(d.g.seen()) != before {
		t.Error("a bad id reached the gateway")
	}
	os.Remove(d.g.sock)
	if rec := d.do("DELETE", "/desk-api/demos/aa1", okDelete); rec.Code != 503 || !strings.Contains(rec.Body.String(), `"offline"`) {
		t.Errorf("offline = %d %s", rec.Code, rec.Body)
	}
	// The log names what happened, never the browser's credentials.
	if s := d.log.String(); strings.Contains(s, "SECRET") || !strings.Contains(s, "id=aa1") {
		t.Errorf("log = %s", s)
	}
}

// A local run without HAProxy (http://127.0.0.1:<port>) can unpublish; the public name over
// plain http cannot.
func TestSameOriginOnLoopback(t *testing.T) {
	for _, c := range []struct {
		host, origin string
		ok           bool
	}{
		{"127.0.0.1:18090", "http://127.0.0.1:18090", true},
		{"localhost:18090", "http://localhost:18090", true},
		{"[::1]:18090", "http://[::1]:18090", true},
		{"127.0.0.1:18090", "http://127.0.0.1:18091", false},
		{"remotedev.ws", "http://remotedev.ws", false},
		{"remotedev.ws", "https://remotedev.ws", true},
		{"10.0.0.5:8090", "http://10.0.0.5:8090", false},
	} {
		r := httptest.NewRequest("DELETE", "/desk-api/demos/x", nil)
		r.Host = c.host
		r.Header.Set("Origin", c.origin)
		r.Header.Set(CSRFHeader, "1")
		if err := sameOrigin(r); (err == nil) != c.ok {
			t.Errorf("%s from %s: %v", c.host, c.origin, err)
		}
	}
}
