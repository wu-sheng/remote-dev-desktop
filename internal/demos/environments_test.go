package demos

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/wu-sheng/remote-dev-desktop/internal/demogateway"
)

// TestPublishStaticEnvironment: with an environment, demo_publish sends the project it is
// reserved for (the repository's common Git directory, the same from every worktree; the
// directory itself without Git) and returns the environment's stable link.
func TestPublishStaticEnvironment(t *testing.T) {
	w, g := newWorld(t), newGateway(t)
	a := newAgent(t, w, g, sessLive)
	srv := app(t)
	stable := "https://observability-local.demo.remotedev.ws/"
	args := map[string]any{"name": "dashboard", "port": srv.port, "root": ".", "environment": "observability-local"}
	text, isErr := a.call("demo_publish", args)
	if isErr || !strings.HasPrefix(text, "Published dashboard: "+stable+"\n") || !strings.Contains(text, "Static environment observability-local") ||
		strings.Contains(text, "/demo/") {
		t.Fatalf("publish = %q", text)
	}
	d := g.published()[0]
	if !strings.Contains(text, "id "+d.ID) || strings.Contains(text, d.ID+".demo.") {
		t.Errorf("the id or its host: %s", text)
	}
	repo := filepath.Join(w.main, ".git")
	if p := g.posts()[0].Body; p.Environment != "observability-local" || p.Project != repo || p.Root != w.main || p.Session != sessLive {
		t.Errorf("gateway got %+v", p)
	}
	// The same publication again: the same demo and link, nothing taken down.
	text, isErr = a.call("demo_publish", args)
	if isErr || !strings.HasPrefix(text, "Already published dashboard: "+stable+"\n") || len(g.deletes()) != 0 {
		t.Errorf("again = %q, deletes %v", text, g.deletes())
	}
	// Another worktree of the repository is the same project; the gateway decides the rest.
	a.cwd = w.second
	other := app(t)
	text, isErr = a.call("demo_publish", map[string]any{"name": "dashboard", "port": other.port, "root": ".", "environment": "observability-local"})
	if p := g.posts()[2].Body; p.Project != repo || p.Root != w.second {
		t.Errorf("second worktree = %+v", p)
	}
	if !isErr || !strings.Contains(text, "is served by demo "+d.ID+"; nothing was published") {
		t.Errorf("over a published environment = %q", text)
	}
	// Another repository is another project: refused as the gateway says.
	b := newAgent(t, w, g, sessOther)
	b.cwd = w.other
	text, isErr = b.call("demo_publish", map[string]any{"name": "dashboard", "port": other.port, "root": ".", "environment": "observability-local"})
	if p := g.posts()[3].Body; p.Project != filepath.Join(w.other, ".git") {
		t.Errorf("other repository = %+v", p)
	}
	if !isErr || !strings.Contains(text, "HTTP 409: environment observability-local is reserved for another project") {
		t.Errorf("another project = %q", text)
	}

	// demo_list gives the stable link and the environment.
	text, _ = a.call("demo_list", map[string]any{})
	var v struct{ Demos []listed }
	must(t, json.Unmarshal([]byte(text), &v))
	if len(v.Demos) != 1 || v.Demos[0].URL != stable || v.Demos[0].Environment != "observability-local" {
		t.Errorf("list = %s", text)
	}

	// An ordinary demo sends no environment or project at all, for gateways without them.
	third := app(t)
	if text, isErr = a.call("demo_publish", map[string]any{"name": "plain", "port": third.port, "root": ".", "environment": ""}); isErr ||
		!strings.Contains(text, ".demo.remotedev.ws/") || strings.Contains(text, "observability") {
		t.Errorf("ordinary = %q", text)
	}
	if raw := g.posts()[4].Raw; strings.Contains(raw, `"environment":`) || strings.Contains(raw, `"project":`) {
		t.Errorf("an ordinary publication sent %s", raw)
	}

	// Without Git, the project is the directory itself.
	w.records([]map[string]any{
		{"id": sessLive, "title": "AI agent monitoring", "project_path": w.main},
		{"id": "dddddddddddddddd", "title": "Scratch", "project_path": w.note},
	})
	s := newAgent(t, w, g, "dddddddddddddddd")
	s.cwd = w.note
	fourth := app(t)
	if text, isErr = s.call("demo_publish", map[string]any{"name": "notes", "port": fourth.port, "root": ".", "environment": "notes-local"}); isErr ||
		!strings.HasPrefix(text, "Published notes: https://notes-local.demo.remotedev.ws/\n") {
		t.Errorf("plain directory = %q", text)
	}
	if p := g.posts()[5].Body; p.Project != w.note || p.Environment != "notes-local" {
		t.Errorf("plain directory = %+v", p)
	}
	for _, x := range []*appPort{srv, other, third, fourth} {
		if n := x.connections(); n != 0 {
			t.Errorf("the app on port %d got %d connections", x.port, n)
		}
	}
}

func TestPublishRefusesBadEnvironments(t *testing.T) {
	w, g := newWorld(t), newGateway(t)
	a := newAgent(t, w, g, sessLive)
	port := app(t).port
	for _, env := range []any{
		"Observability", "observability.local", "https://evil.example/", "evil.example", "//evil.example", "obs local",
		" obs", "obs\n", "-obs", "obs-", "obs_local", "obs%2elocal", "ob\u00e9", strings.Repeat("a", 64), "*",
		"abcdefghijklmnop", "k3jxm2qa7bcd4efg", // a random id's shape
	} {
		text, isErr := a.call("demo_publish", map[string]any{"name": "dashboard", "port": port, "root": ".", "environment": env})
		if !isErr || !strings.Contains(text, "is not an environment name") {
			t.Errorf("environment %q = %q", env, text)
		}
	}
	for _, env := range []any{42, true, map[string]any{"name": "x"}, []string{"a"}} {
		if text, isErr := a.call("demo_publish", map[string]any{"name": "dashboard", "port": port, "root": ".", "environment": env}); !isErr ||
			!strings.Contains(text, "arguments must be") {
			t.Errorf("environment %v = %q", env, text)
		}
	}
	if n := len(g.seen()); n != 0 {
		t.Errorf("refused environments reached the gateway: %d calls", n)
	}

	// A gateway that hands back a demo of the other kind, or of another environment: the new
	// demo is taken down again, never posted as the link asked for.
	for i, c := range []struct{ asked, given string }{{"observability-local", ""}, {"observability-local", "other-local"},
		{"", "observability-local"}, {"observability-local", "Bad.Env"}} {
		g.set(func(g *fakeGateway) {
			g.publish = func(_ PublishRequest, d Demo) Demo { d.Environment = c.given; return d }
		})
		args := map[string]any{"name": "kind-" + string(rune('a'+i)), "port": port + 1 + i, "root": "."}
		if c.asked != "" {
			args["environment"] = c.asked
		}
		text, isErr := a.call("demo_publish", args)
		if !isErr || !strings.Contains(text, "unpublished again and nothing stays published") {
			t.Errorf("asked %q, given %q = %q", c.asked, c.given, text)
		}
		if dels := g.deletes(); len(dels) != i+1 || dels[i].Session != sessLive {
			t.Errorf("not taken down: %+v", dels)
		}
	}
}

// TestListLinksStaticEnvironments: the desktop's list gives an environment's demo its stable
// link, still with nothing about its project, worktree or port.
func TestListLinksStaticEnvironments(t *testing.T) {
	d := newDesk(t)
	entry := "https://remotedev.ws/demo/"
	d.g.add(
		Demo{ID: "aa1", Name: "dashboard", Port: 3000, Session: sessLive, Root: d.w.main, URL: entry + "dashboard/aa1", Status: "running",
			Environment: "observability-local"},
		Demo{ID: "bb1", Name: "bad", Session: sessLive, URL: entry + "bad/bb1", Status: "running", Environment: "Bad.Env"},
		Demo{ID: "cc1", Name: "idlike", Session: sessLive, URL: entry + "idlike/cc1", Status: "running", Environment: "abcdefghijklmnop"},
		Demo{ID: "dd1", Name: "plain", Session: sessLive, URL: entry + "plain/dd1", Status: "running"},
	)
	rec := d.do("GET", "/desk-api/demos", nil)
	want := `{"demos":[` +
		`{"id":"bb1","name":"bad","url":"","status":"running","session_title":"AI agent monitoring"},` +
		`{"id":"aa1","name":"dashboard","url":"https://observability-local.demo.remotedev.ws/","status":"running","session_title":"AI agent monitoring"},` +
		`{"id":"cc1","name":"idlike","url":"","status":"running","session_title":"AI agent monitoring"},` +
		`{"id":"dd1","name":"plain","url":"https://dd1.demo.remotedev.ws/","status":"running","session_title":"AI agent monitoring"}]}`
	if got := strings.TrimSpace(rec.Body.String()); rec.Code != 200 || got != want {
		t.Errorf("list = %d\n%s\nwant:\n%s", rec.Code, got, want)
	}
	if strings.Contains(rec.Body.String(), d.w.base) || strings.Contains(rec.Body.String(), "aa1.demo.") {
		t.Errorf("the list carries a path or the id's host: %s", rec.Body)
	}
}

// TestStaticEnvironmentLinkOpensThroughTheSignIn runs the gateway as it is, with its
// reservations in a temporary directory: the stable link is the host the gateway serves the
// environment on, and an SSO callback opened there without a demo session comes back to it
// through the desktop's sign-in with its path and query.
func TestStaticEnvironmentLinkOpensThroughTheSignIn(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the gateway's state directory needs Linux")
	}
	gw, err := demogateway.New(demogateway.Options{Site: "https://remotedev.ws", Prober: oneApp{}, StateDir: t.TempDir()})
	must(t, err)
	sock := filepath.Join(socketDir(t), "demo.sock")
	l, err := net.Listen("unix", sock)
	must(t, err)
	srv := &http.Server{Handler: gw.ControlHandler()}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })

	c := NewClient(sock)
	d, err := c.Publish(context.Background(), PublishRequest{Name: "dashboard", Port: 3000, Session: sessLive, Root: "/abs/tree",
		Environment: "observability-local", Project: "/abs/repo/.git"})
	must(t, err)
	link, ok := demoURL(d, site)
	if !ok || link != "https://observability-local.demo.remotedev.ws/" || d.Environment != "observability-local" {
		t.Fatalf("demo %+v, link %q %v", d, link, ok)
	}
	// Another project: refused, and the gateway's words come through.
	_, err = c.Publish(context.Background(), PublishRequest{Name: "dashboard", Port: 3001, Session: sessOther, Root: "/abs/other",
		Environment: "observability-local", Project: "/abs/other/.git"})
	var ge *GatewayError
	if !errors.As(err, &ge) || ge.Status != http.StatusConflict || !strings.Contains(ge.Message, "reserved for another project") {
		t.Errorf("another project = %v", err)
	}

	get := func(u string, h ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", u, nil)
		r.Header.Set("Sec-Fetch-Mode", "navigate")
		r.Header.Set("Sec-Fetch-Dest", "document")
		r.Header.Set("Sec-Fetch-Site", "cross-site") // the identity provider's redirect
		for i := 0; i+1 < len(h); i += 2 {
			r.Header.Set(h[i], h[i+1])
		}
		rec := httptest.NewRecorder()
		gw.PublicHandler().ServeHTTP(rec, r)
		return rec
	}
	callback := "auth/callback?code=x%2Fy&state=abc"
	entry := site + "/demo/dashboard/" + d.ID
	rec := get(link + callback)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != entry+"?next="+url.QueryEscape("/"+callback) {
		t.Fatalf("callback without a session = %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if rec := get(rec.Header().Get("Location")); rec.Code != http.StatusForbidden {
		t.Errorf("the entry without the desktop's sign-in = %d", rec.Code)
	}
	rec = get(entry+"?next="+url.QueryEscape("/"+callback), demogateway.VerifiedHeader, "1")
	loc := rec.Header().Get("Location")
	if rec.Code != http.StatusSeeOther || !strings.HasPrefix(loc, strings.TrimSuffix(link, "/")+demogateway.ExchangePath+"?grant=") {
		t.Fatalf("the signed-in entry = %d %q", rec.Code, loc)
	}
	if rec := get(loc); rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != link+callback ||
		!strings.HasPrefix(rec.Header().Get("Set-Cookie"), demogateway.CookieName+"=") {
		t.Errorf("the exchange = %d %q", rec.Code, rec.Header().Get("Location"))
	}
	// The id's host is no alias for the environment.
	if rec := get("https://" + d.ID + ".demo.remotedev.ws/"); rec.Code != http.StatusNotFound {
		t.Errorf("the id's host = %d", rec.Code)
	}
}
