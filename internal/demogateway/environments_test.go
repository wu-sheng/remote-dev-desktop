package demogateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const (
	projA = "/src/obs/.git" // a repository's common Git directory, shared by its worktrees
	projB = "/src/other/.git"
)

// envGateway is a test gateway whose reservations are kept in state, a private temporary
// directory of its own.
func envGateway(t *testing.T, state string, opts ...func(*Options)) (*Gateway, *fakeProber, *clock) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the state directory's ownership checks need Linux")
	}
	return newTestGateway(t, append([]func(*Options){func(o *Options) { o.StateDir = state }}, opts...)...)
}

func envBody(name string, port int, session, root, env, project string) string {
	b, _ := json.Marshal(map[string]any{"name": name, "port": port, "session": session, "session_name": "human",
		"root": root, "branch": "main", "environment": env, "project": project})
	return string(b)
}

func publishEnv(t *testing.T, g *Gateway, name string, port int, session, root, env, project string) (int, Demo, string) {
	t.Helper()
	rec := control(g, "POST", "/demos", envBody(name, port, session, root, env, project))
	var d Demo
	_ = json.Unmarshal(rec.Body.Bytes(), &d)
	return rec.Code, d, rec.Body.String()
}

func envHost(env string) string { return env + ".demo." + testSite }

// envSignIn walks the signed-in entry for d and the exchange on its environment's host, and
// returns the session cookie and where the exchange sent the browser.
func envSignIn(t *testing.T, g *Gateway, d Demo, next string) (cookie, loc string) {
	t.Helper()
	target := "/demo/" + d.Name + "/" + d.ID
	if next != "" {
		target += "?next=" + url.QueryEscape(next)
	}
	rec := public(g, "GET", testSite, target, VerifiedHeader, "1")
	u, err := url.Parse(rec.Header().Get("Location"))
	if rec.Code != http.StatusSeeOther || err != nil || u.Host != envHost(d.Environment) || u.Path != ExchangePath {
		t.Fatalf("entry for %s: %d %q", d.ID, rec.Code, rec.Header().Get("Location"))
	}
	rec = public(g, "GET", u.Host, u.RequestURI())
	for _, c := range rec.Result().Cookies() {
		if c.Name == CookieName {
			cookie = c.Value
		}
	}
	if rec.Code != http.StatusSeeOther || cookie == "" {
		t.Fatalf("exchange for %s: %d %v", d.ID, rec.Code, rec.Header())
	}
	return cookie, rec.Header().Get("Location")
}

func TestEnvironmentNamesAreChecked(t *testing.T) {
	g, fp, _ := envGateway(t, t.TempDir())
	fp.up(4000, 1)
	for _, env := range []string{
		"Observability", "-obs", "obs-", "a.b", "obs_local", "obs local", "obs/x", "https://evil.example", "evil.example",
		"obs%2elocal", "ob\u00e9", "obs\n", strings.Repeat("a", 64), "*", "..", "x.demo.demo.example",
		"abcdefghijklmnop", "aaaaaaaaaaaaaaaa", "k3jxm2qa7bcd4efg", // the shape of a random id
	} {
		code, _, body := publishEnv(t, g, "dashboard", 4000, sessA, "/w/a", env, projA)
		if code != http.StatusBadRequest {
			t.Errorf("environment %q: %d %s", env, code, body)
		}
	}
	// A project only with an environment, and then as a clean absolute path.
	for _, c := range []struct{ env, project string }{{"", projA}, {"obs-local", ""}, {"obs-local", "src/obs/.git"},
		{"obs-local", "/src/../obs/.git"}, {"obs-local", "/src/obs\x07"}} {
		if code, _, body := publishEnv(t, g, "dashboard", 4000, sessA, "/w/a", c.env, c.project); code != http.StatusBadRequest {
			t.Errorf("environment %q, project %q: %d %s", c.env, c.project, code, body)
		}
	}
	// Still 16 characters, but not all of a-z and 2-7: not an id, so an environment.
	for _, env := range []string{"observability-lo", "abcdefghijklmno1", "obs-local", "a", "x9"} {
		fp.up(4000, uint64(len(env)))
		code, d, body := publishEnv(t, g, "dashboard", 4000, sessA, "/w/"+env, env, "/p/"+env)
		must(t, code == http.StatusCreated && d.Environment == env, "environment %q: %d %s", env, code, body)
		must(t, control(g, "DELETE", "/demos/"+d.ID, "").Code == http.StatusNoContent, "delete %s", d.ID)
	}
	entries, _ := os.ReadDir(filepath.Join(g.store.dir))
	must(t, len(entries) == 5, "reservations: %v", entries)
}

func TestEnvironmentWithoutStateDirIsRefused(t *testing.T) {
	g, fp, _ := newTestGateway(t)
	fp.up(4000, 1)
	code, _, body := publishEnv(t, g, "dashboard", 4000, sessA, "/w/a", "obs-local", projA)
	must(t, code == http.StatusServiceUnavailable && strings.Contains(body, "no environment can be published"), "%d %s", code, body)
	must(t, len(listDemos(t, g)) == 0, "published without a reservation")
	// Ordinary demos are as before.
	d := register(t, g, "dashboard", 4000, sessA, "/w/a")
	must(t, d.Environment == "" && idPattern.MatchString(d.ID), "%+v", d)
}

// TestEnvironmentReservation: the first publication reserves the environment for its project,
// on disk; no other project can have it, while it is published, after unpublishing, or after a
// restart. The same project may publish it again from any session, worktree and port, but never
// over a demo whose app still listens.
func TestEnvironmentReservation(t *testing.T) {
	state := t.TempDir()
	g, fp, _ := envGateway(t, state)
	fp.up(4000, 1)
	fp.up(4001, 2)
	fp.up(4002, 3)

	code, a, body := publishEnv(t, g, "dashboard", 4000, sessA, "/w/obs", "observability-local", projA)
	must(t, code == http.StatusCreated && a.Environment == "observability-local" && idPattern.MatchString(a.ID), "first: %d %s", code, body)
	must(t, a.URL == "https://"+testSite+"/demo/dashboard/"+a.ID, "the entry link: %q", a.URL)

	// The reservation: one private file, holding the environment and the project only.
	file := filepath.Join(state, "environments", "observability-local.json")
	fi, err := os.Stat(file)
	must(t, err == nil && fi.Mode().Perm() == 0o600, "reservation file: %v %v", fi, err)
	di, _ := os.Stat(filepath.Dir(file))
	must(t, di.Mode().Perm() == 0o700, "environments directory mode %v", di.Mode().Perm())
	raw, _ := os.ReadFile(file)
	for _, leak := range []string{sessA, "/w/obs", "4000", "dashboard", "human"} {
		must(t, !strings.Contains(string(raw), leak), "the reservation keeps %q: %s", leak, raw)
	}
	entries, _ := os.ReadDir(filepath.Dir(file))
	must(t, len(entries) == 1, "temporary files left: %v", entries)

	// The same publication: the same demo.
	code, again, _ := publishEnv(t, g, "dashboard", 4000, sessA, "/w/obs", "observability-local", projA)
	must(t, code == http.StatusOK && again.ID == a.ID, "idempotent: %d %+v", code, again)

	// Another project: never, whatever it asks for.
	for _, port := range []int{4000, 4001} {
		code, _, body = publishEnv(t, g, "dashboard", port, sessB, "/w/other", "observability-local", projB)
		must(t, code == http.StatusConflict && strings.Contains(body, "reserved for another project"), "another project on %d: %d %s", port, code, body)
	}
	// The same project from another worktree and session, while the app still listens: refused.
	code, _, body = publishEnv(t, g, "dashboard", 4001, sessB, "/w/obs-feature", "observability-local", projA)
	must(t, code == http.StatusConflict && strings.Contains(body, a.ID) && strings.Contains(body, "still listens"), "over a live app: %d %s", code, body)
	// Nor is the live demo's listener published again under the other kind, or another environment.
	must(t, control(g, "POST", "/demos", regBody("dashboard", 4000, sessA, "/w/obs")).Code == http.StatusConflict, "same listener, no environment")
	code, _, _ = publishEnv(t, g, "dashboard", 4000, sessA, "/w/obs", "observability-two", projA)
	must(t, code == http.StatusConflict, "same listener, another environment: %d", code)
	_, err = os.Stat(filepath.Join(state, "environments", "observability-two.json"))
	must(t, os.IsNotExist(err), "a refused publication reserved its environment: %v", err)
	must(t, len(listDemos(t, g)) == 1, "refusals published: %+v", listDemos(t, g))

	// The app stops: the same project may take the environment over, on another port and from another session.
	fp.down(4000)
	code, b, body := publishEnv(t, g, "dashboard", 4001, sessB, "/w/obs-feature", "observability-local", projA)
	must(t, code == http.StatusCreated && b.ID != a.ID && b.Environment == "observability-local", "after the app stopped: %d %s", code, body)
	ds := listDemos(t, g)
	must(t, len(ds) == 1 && ds[0].ID == b.ID, "the stale demo stayed: %+v", ds)

	// Unpublished: still reserved. Another project cannot have it; the project can.
	must(t, control(g, "DELETE", "/demos/"+b.ID, "", SessionHeader, sessB).Code == http.StatusNoContent, "unpublish")
	code, _, body = publishEnv(t, g, "x", 4002, sessB, "/w/other", "observability-local", projB)
	must(t, code == http.StatusConflict && strings.Contains(body, "reserved for another project"), "after unpublishing: %d %s", code, body)
	code, c, _ := publishEnv(t, g, "dashboard", 4002, sessA, "/w/obs", "observability-local", projA)
	must(t, code == http.StatusCreated && c.ID != b.ID, "republish after unpublishing: %d", code)

	// A restart keeps the publication and the reservation.
	g.Close()
	g2, fp2, _ := envGateway(t, state)
	fp2.up(4000, 9)
	ds = listDemos(t, g2)
	must(t, len(ds) == 1 && ds[0].ID == c.ID && ds[0].Status == StatusOffline, "restored publication: %+v", ds)
	code, _, body = publishEnv(t, g2, "dashboard", 4000, sessB, "/w/other", "observability-local", projB)
	must(t, code == http.StatusConflict && strings.Contains(body, "reserved for another project"), "another project after a restart: %d %s", code, body)
	code, d, _ := publishEnv(t, g2, "dashboard", 4000, sessA, "/w/obs", "observability-local", projA)
	must(t, code == http.StatusCreated && d.ID != c.ID, "the project after a restart: %d", code)
	raw2, _ := os.ReadFile(file)
	must(t, string(raw2) == string(raw), "the reservation was rewritten:\n%s\n%s", raw, raw2)

	// Another project gets an environment of its own.
	fp2.up(4001, 10)
	code, e, _ := publishEnv(t, g2, "dashboard", 4001, sessB, "/w/other", "other-local", projB)
	must(t, code == http.StatusCreated && e.Environment == "other-local", "a second environment: %d", code)
}

// TestEnvironmentReservationFailsClosed: a reservation that cannot be read, or does not check
// out, refuses its environment to everyone, and the gateway refuses a state directory it does
// not own outright.
func TestEnvironmentReservationFailsClosed(t *testing.T) {
	state := t.TempDir()
	g, fp, _ := envGateway(t, state)
	fp.up(4000, 1)
	dir := filepath.Join(state, "environments")
	write := func(env, body string) {
		must(t, os.WriteFile(filepath.Join(dir, env+".json"), []byte(body), 0o600) == nil, "write")
	}
	write("garbled", "{not json")
	write("renamed", `{"environment":"other","project":"/src/obs/.git","reserved_at":"2026-01-01T00:00:00Z"}`)
	write("relative", `{"environment":"relative","project":"src/obs/.git","reserved_at":"2026-01-01T00:00:00Z"}`)
	write("extra", `{"environment":"extra","project":"/src/obs/.git","reserved_at":"2026-01-01T00:00:00Z","session":"x"}`)
	write("empty", "")
	valid := func(env string) string {
		return `{"environment":"` + env + `","project":"/src/obs/.git","reserved_at":"2026-01-01T00:00:00Z"}`
	}
	write("trailing", valid("trailing")+"x")
	write("twice", valid("twice")+"\n"+valid("twice"))
	write("closed", valid("closed")+"}")
	write("spaced", valid("spaced")+"\n\t \n")
	must(t, os.Mkdir(filepath.Join(dir, "adir.json"), 0o700) == nil, "mkdir")
	must(t, os.Symlink(filepath.Join(dir, "garbled.json"), filepath.Join(dir, "linked.json")) == nil, "symlink")
	for _, env := range []string{"garbled", "renamed", "relative", "extra", "empty", "trailing", "twice", "closed", "adir", "linked"} {
		for _, proj := range []string{projA, projB, "/src/obs"} {
			code, _, body := publishEnv(t, g, "dashboard", 4000, sessA, "/w/obs", env, proj)
			must(t, code == http.StatusServiceUnavailable && strings.Contains(body, "the operator"), "%s for %s: %d %s", env, proj, code, body)
		}
	}
	must(t, len(listDemos(t, g)) == 0, "published over a bad reservation")
	// Whitespace after the object is no reason to refuse: the reservation holds.
	code, _, body := publishEnv(t, g, "dashboard", 4000, sessB, "/w/other", "spaced", projB)
	must(t, code == http.StatusConflict && strings.Contains(body, "reserved for another project"), "spaced, another project: %d %s", code, body)
	code, sp, body := publishEnv(t, g, "dashboard", 4000, sessA, "/w/obs", "spaced", projA)
	must(t, code == http.StatusCreated, "spaced, its project: %d %s", code, body)
	must(t, control(g, "DELETE", "/demos/"+sp.ID, "").Code == http.StatusNoContent, "delete")

	// A directory it cannot write: nothing published, nothing reserved.
	if os.Getuid() != 0 {
		must(t, os.Chmod(dir, 0o500) == nil, "chmod")
		code, _, body := publishEnv(t, g, "dashboard", 4000, sessA, "/w/obs", "fresh", projA)
		must(t, code == http.StatusServiceUnavailable && strings.Contains(body, "cannot record"), "read-only store: %d %s", code, body)
		must(t, os.Chmod(dir, 0o700) == nil, "chmod")
		must(t, len(listDemos(t, g)) == 0, "published without a reservation")
		code, _, _ = publishEnv(t, g, "dashboard", 4000, sessA, "/w/obs", "fresh", projA)
		must(t, code == http.StatusCreated, "once writable again: %d", code)
	}

	// The state directory: absolute and clean, and its environments a real directory.
	for _, bad := range []string{"relative/state", state + "/../x"} {
		if _, err := New(Options{Site: "https://" + testSite, Prober: newFakeProber(), StateDir: bad}); err == nil {
			t.Errorf("state directory %q accepted", bad)
		}
	}
	if runtime.GOOS == "linux" {
		other := t.TempDir()
		must(t, os.Symlink(t.TempDir(), filepath.Join(other, "environments")) == nil, "symlink")
		if _, err := New(Options{Site: "https://" + testSite, Prober: newFakeProber(), StateDir: other}); err == nil {
			t.Error("a symlinked environments directory accepted")
		}
		open := t.TempDir()
		must(t, os.Mkdir(filepath.Join(open, "environments"), 0o755) == nil, "mkdir")
		_, err := New(Options{Site: "https://" + testSite, Prober: newFakeProber(), StateDir: open})
		fi, _ := os.Stat(filepath.Join(open, "environments"))
		must(t, err == nil && fi.Mode().Perm() == 0o700, "an open directory is closed: %v %v", err, fi.Mode().Perm())
	}
}

func TestDefaultStateDir(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", "/xdg/state")
	must(t, DefaultStateDir() == "/xdg/state/remote-dev-desktop/demo-gateway", "XDG: %q", DefaultStateDir())
	t.Setenv("XDG_STATE_HOME", "relative")
	t.Setenv("HOME", "/home/someone")
	must(t, DefaultStateDir() == "/home/someone/.local/state/remote-dev-desktop/demo-gateway", "home: %q", DefaultStateDir())
}

// TestEnvironmentHostServesTheCurrentDemoOnly: an environment's host serves the demo
// publishing it now, and that demo has no other host. Grants and sessions of an earlier
// publication, and a delete of its id, count for nothing against the next one.
func TestEnvironmentHostServesTheCurrentDemoOnly(t *testing.T) {
	g, fp, _ := envGateway(t, t.TempDir())
	fp.up(4000, 1)
	fp.up(4001, 2)
	fp.up(4002, 3)
	_, a, _ := publishEnv(t, g, "dashboard", 4000, sessA, "/w/obs", "observability-local", projA)
	host := envHost("observability-local")
	authorized := func(cookie string) string {
		req := httptest.NewRequest("GET", "https://"+host+"/", nil)
		req.Header.Set("Cookie", cookieHeader(cookie))
		if d, _ := g.authorize(req, "observability-local"); d != nil {
			return d.ID
		}
		return ""
	}

	// Without a session, an SSO callback goes through the desktop's sign-in and comes back to
	// the environment's host with its path and query.
	callback := "/auth/callback?code=a%2Fb&state=xyz&session_state=1"
	rec := public(g, "GET", host, callback, "Sec-Fetch-Site", "cross-site", "Sec-Fetch-Mode", "navigate", "Sec-Fetch-Dest", "document")
	must(t, rec.Code == http.StatusSeeOther && rec.Header().Get("Location") == "https://"+testSite+"/demo/dashboard/"+a.ID+"?next="+url.QueryEscape(callback),
		"callback without a session: %d %q", rec.Code, rec.Header().Get("Location"))
	cookieA, loc := envSignIn(t, g, a, callback)
	must(t, loc == "https://"+host+callback, "the sign-in lost the callback: %q", loc)
	must(t, authorized(cookieA) == a.ID, "session for a")

	// No random-id alias: the id's host serves nothing, and a grant for a is no good there.
	must(t, public(g, "GET", demoHost(a.ID), "/", "Sec-Fetch-Mode", "navigate").Code == http.StatusNotFound, "id host serves the environment")
	must(t, public(g, "GET", demoHost(a.ID), "/", "Cookie", cookieHeader(cookieA)).Code == http.StatusNotFound, "session on the id host")
	rec = public(g, "GET", testSite, "/demo/dashboard/"+a.ID, VerifiedHeader, "1")
	u, _ := url.Parse(rec.Header().Get("Location"))
	rec = public(g, "GET", demoHost(a.ID), u.RequestURI())
	must(t, rec.Code == http.StatusForbidden && len(rec.Result().Cookies()) == 0, "grant used on the id host: %d", rec.Code)
	must(t, public(g, "GET", host, u.RequestURI()).Code == http.StatusForbidden, "grant still good after the id host saw it")

	// A pending grant and a session of a; then a is unpublished.
	rec = public(g, "GET", testSite, "/demo/dashboard/"+a.ID, VerifiedHeader, "1")
	pending, _ := url.Parse(rec.Header().Get("Location"))
	must(t, control(g, "DELETE", "/demos/"+a.ID, "", SessionHeader, sessA).Code == http.StatusNoContent, "unpublish a")
	must(t, public(g, "GET", host, "/", "Sec-Fetch-Mode", "navigate").Code == http.StatusNotFound, "host after unpublishing")
	must(t, public(g, "GET", host, "/", "Cookie", cookieHeader(cookieA)).Code == http.StatusNotFound, "session outlived its demo")

	// The project publishes it again, from another session: a new demo on the same host.
	_, b, _ := publishEnv(t, g, "dashboard", 4001, sessB, "/w/obs-feature", "observability-local", projA)
	must(t, b.ID != a.ID, "the same id again")
	must(t, authorized(cookieA) == "", "a's session lets in b")
	rec = public(g, "GET", host, "/x", "Cookie", cookieHeader(cookieA), "Sec-Fetch-Mode", "navigate")
	must(t, rec.Code == http.StatusSeeOther && rec.Header().Get("Location") == "https://"+testSite+"/demo/dashboard/"+b.ID+"?next=%2Fx",
		"a's session on b: %d %q", rec.Code, rec.Header().Get("Location"))
	must(t, public(g, "GET", host, "/api", "Cookie", cookieHeader(cookieA)).Code == http.StatusUnauthorized, "a's session on b's API")
	rec = public(g, "GET", host, pending.RequestURI())
	must(t, rec.Code == http.StatusForbidden && len(rec.Result().Cookies()) == 0, "a's grant on b: %d", rec.Code)
	must(t, control(g, "DELETE", "/demos/"+a.ID, "").Code == http.StatusNotFound, "a stale delete")
	must(t, len(listDemos(t, g)) == 1 && listDemos(t, g)[0].ID == b.ID, "a stale delete took b down")
	must(t, public(g, "GET", testSite, "/demo/dashboard/"+a.ID, VerifiedHeader, "1").Code == http.StatusNotFound, "a's entry link")
	cookieB, _ := envSignIn(t, g, b, "")
	must(t, authorized(cookieB) == b.ID, "session for b")

	// b's app stops and the project publishes again: b's session is no good for the new demo.
	fp.down(4001)
	_, c, _ := publishEnv(t, g, "dashboard", 4002, sessA, "/w/obs", "observability-local", projA)
	must(t, c.ID != b.ID && authorized(cookieB) == "", "b's session lets in c")
	// An earlier grant for b, made while b served the host, would not let anyone into c either.
	g.mu.Lock()
	tok, key := newToken()
	g.grants[key] = &grant{demoID: b.ID, next: "/", expires: g.now().Add(g.grantTTL)}
	g.mu.Unlock()
	must(t, public(g, "GET", host, ExchangePath+"?grant="+tok).Code == http.StatusForbidden, "b's grant on c")
}

// TestEnvironmentProxiesTheSSOCallback: behind a session, the app gets the callback's path and
// query as the browser sent them, a cross-site page load as an identity provider makes, and
// sees itself at its local origin; its redirects to that origin point at the environment's.
func TestEnvironmentProxiesTheSSOCallback(t *testing.T) {
	seen := make(chan *http.Request, 4)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r
		if r.URL.Path == "/login" {
			http.Redirect(w, r, "http://"+r.Host+"/auth/callback?code=1", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(up.Close)
	g, fp, _ := envGateway(t, t.TempDir())
	port := upstreamPort(t, up)
	fp.up(port, 1)
	_, d, body := publishEnv(t, g, "dashboard", port, sessA, "/w/obs", "observability-local", projA)
	must(t, d.Environment == "observability-local", "publish: %s", body)
	gw := httptest.NewServer(g.PublicHandler())
	t.Cleanup(gw.Close)
	host := envHost("observability-local")
	cookie, _ := envSignIn(t, g, d, "")

	callback := "/auth/callback?code=a%2Fb&state=xyz&session_state=1"
	res := via(t, gw, "GET", host, callback, "Cookie", cookieHeader(cookie), "Sec-Fetch-Site", "cross-site",
		"Sec-Fetch-Mode", "navigate", "Sec-Fetch-Dest", "document", "Referer", "https://idp.example/authorize")
	must(t, res.StatusCode == http.StatusOK, "callback: %d", res.StatusCode)
	r := <-seen
	must(t, r.RequestURI == callback && r.Header.Get("Referer") == "", "the app got %q, Referer %q", r.RequestURI, r.Header.Get("Referer"))

	res = via(t, gw, "GET", host, "/login", "Cookie", cookieHeader(cookie), "Origin", "https://"+host, "Sec-Fetch-Site", "same-origin")
	r = <-seen
	must(t, r.Header.Get("Origin") == "http://"+up.Listener.Addr().String(), "Origin %q", r.Header.Get("Origin"))
	must(t, res.StatusCode == http.StatusFound && res.Header.Get("Location") == "https://"+host+"/auth/callback?code=1",
		"app redirect: %d %q", res.StatusCode, res.Header.Get("Location"))

	// A form_post callback (a cross-site POST) is refused, as any foreign POST is.
	res = via(t, gw, "POST", host, "/auth/callback", "Cookie", cookieHeader(cookie), "Sec-Fetch-Site", "cross-site",
		"Sec-Fetch-Mode", "navigate", "Sec-Fetch-Dest", "document", "Origin", "https://idp.example")
	must(t, res.StatusCode == http.StatusForbidden, "cross-site POST: %d", res.StatusCode)
}

// TestEnvironmentAndOrdinaryDemosStayApart: an ordinary demo is never handed back for a
// static publication nor the other way round, and each serves on its own host only.
func TestEnvironmentAndOrdinaryDemosStayApart(t *testing.T) {
	g, fp, _ := envGateway(t, t.TempDir())
	fp.up(4000, 1)
	fp.up(4001, 2)
	plain := register(t, g, "dashboard", 4000, sessA, "/w/obs")
	must(t, plain.Environment == "", "ordinary demo: %+v", plain)
	code, _, body := publishEnv(t, g, "dashboard", 4000, sessA, "/w/obs", "observability-local", projA)
	must(t, code == http.StatusConflict && strings.Contains(body, plain.ID), "static over the ordinary demo's listener: %d %s", code, body)
	_, err := os.Stat(filepath.Join(g.store.dir, "observability-local.json"))
	must(t, os.IsNotExist(err), "a refused publication reserved the environment: %v", err)

	code, st, _ := publishEnv(t, g, "dashboard", 4001, sessA, "/w/obs", "observability-local", projA)
	must(t, code == http.StatusCreated && st.ID != plain.ID, "static beside it: %d", code)
	// The same name, session and worktree as either one, of the other kind: still two demos.
	rec := control(g, "POST", "/demos", regBody("dashboard", 4000, sessA, "/w/obs"))
	must(t, rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), plain.ID), "ordinary again: %d %s", rec.Code, rec.Body)
	code, again, _ := publishEnv(t, g, "dashboard", 4001, sessA, "/w/obs", "observability-local", projA)
	must(t, code == http.StatusOK && again.ID == st.ID, "static again: %d", code)
	must(t, len(listDemos(t, g)) == 2, "demos: %+v", listDemos(t, g))

	cPlain := signIn(t, g, plain)
	cStatic, _ := envSignIn(t, g, st, "")
	for _, c := range []struct {
		host, cookie string
		code         int
	}{
		{demoHost(plain.ID), cPlain, 0}, {envHost("observability-local"), cPlain, http.StatusUnauthorized},
		{demoHost(st.ID), cStatic, http.StatusNotFound}, {demoHost(plain.ID), cStatic, http.StatusUnauthorized},
		{envHost("nothing-here"), cStatic, http.StatusNotFound},
	} {
		if c.code == 0 {
			req := httptest.NewRequest("GET", "https://"+c.host+"/", nil)
			req.Header.Set("Cookie", cookieHeader(c.cookie))
			d, _ := g.authorize(req, plain.ID)
			must(t, d != nil && d.ID == plain.ID, "the ordinary demo's own session")
			continue
		}
		rec := public(g, "GET", c.host, "/api", "Cookie", cookieHeader(c.cookie))
		must(t, rec.Code == c.code, "%s: %d, want %d", c.host, rec.Code, c.code)
	}
}
