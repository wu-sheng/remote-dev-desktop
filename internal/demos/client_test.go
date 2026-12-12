package demos

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestClientCalls(t *testing.T) {
	g := newGateway(t)
	c := NewClient(g.sock)
	ctx := context.Background()
	ds, err := c.List(ctx)
	if err != nil || len(ds) != 0 {
		t.Fatalf("empty list = %v, %v", ds, err)
	}
	d, err := c.Publish(ctx, PublishRequest{Name: "ai-agent-monitoring", Port: 12345, Session: sessLive,
		SessionName: "human", Root: "/abs/worktree", Branch: "main"})
	if err != nil || d.Name != "ai-agent-monitoring" || d.Port != 12345 || d.Status != "running" ||
		d.URL != "https://remotedev.ws/demo/ai-agent-monitoring/"+d.ID {
		t.Fatalf("publish = %+v, %v", d, err)
	}
	calls := g.seen()
	if p := calls[1].Body; calls[1].Method != "POST" || calls[1].Path != "/demos" || p.Session != sessLive ||
		p.SessionName != "human" || p.Root != "/abs/worktree" || p.Branch != "main" {
		t.Errorf("POST = %+v", calls[1])
	}
	if ct := calls[1].Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("POST Content-Type = %q", ct)
	}
	if ds, _ := c.List(ctx); len(ds) != 1 || ds[0].ID != d.ID {
		t.Errorf("list = %v", ds)
	}
	// An agent's DELETE names its session; another session's demo is refused by the gateway.
	if err := c.Unpublish(ctx, d.ID, sessOther); err == nil {
		t.Error("another session unpublished the demo")
	}
	if err := c.Unpublish(ctx, d.ID, sessLive); err != nil {
		t.Fatal(err)
	}
	if err := c.Unpublish(ctx, d.ID, ""); !errors.Is(err, ErrNotFound) {
		t.Errorf("second unpublish = %v", err)
	}
	calls = g.seen()
	if last := calls[len(calls)-2]; last.Method != "DELETE" || last.Path != "/demos/"+d.ID || last.Session != sessLive {
		t.Errorf("agent DELETE = %+v", last)
	}
	if last := calls[len(calls)-1]; last.Session != "" || last.Header.Get(SessionHeader) != "" {
		t.Errorf("desktop DELETE sent a session: %+v", last)
	}
	// Ids that are not DNS labels never reach the gateway.
	before := len(g.seen())
	for _, id := range []string{"", "../x", "A", "a/b", "-a", strings.Repeat("a", 64), "a%2fb"} {
		if err := c.Unpublish(ctx, id, ""); !errors.Is(err, ErrNotFound) {
			t.Errorf("Unpublish(%q) = %v", id, err)
		}
	}
	if len(g.seen()) != before {
		t.Error("an invalid id reached the gateway")
	}
}

func TestClientGatewayErrors(t *testing.T) {
	g := newGateway(t)
	c := NewClient(g.sock)
	ctx := context.Background()
	g.fail(500, `{"error":"disk full\n\u001b[31mred"}`)
	_, err := c.List(ctx)
	var ge *GatewayError
	if !errors.As(err, &ge) || ge.Status != 500 || ge.Message != "disk full [31mred" {
		t.Errorf("500 = %#v", err)
	}
	g.fail(502, strings.Repeat("x", 5000))
	if _, err := c.List(ctx); !errors.As(err, &ge) || len([]rune(ge.Message)) != maxMessage {
		t.Errorf("long error = %v", err)
	}
	g.fail(200, "not json")
	if _, err := c.List(ctx); err == nil || !strings.Contains(err.Error(), "something other than a demo list") {
		t.Errorf("bad list = %v", err)
	}
	g.fail(201, `{"name":"x"}`)
	if _, err := c.Publish(ctx, PublishRequest{Name: "x"}); err == nil || !strings.Contains(err.Error(), "something other than a demo") {
		t.Errorf("publish without id = %v", err)
	}
	g.fail(200, strings.Repeat(" ", maxBody+10))
	if _, err := c.List(ctx); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Errorf("huge answer = %v", err)
	}
}

func TestClientOfflineAndSocketChecks(t *testing.T) {
	ctx := context.Background()
	dir := socketDir(t)
	// No socket: offline.
	if _, err := NewClient(filepath.Join(dir, "demo.sock")).List(ctx); !errors.Is(err, ErrOffline) {
		t.Errorf("missing socket = %v", err)
	}
	// A socket left behind by a gateway that stopped: offline too.
	stale := filepath.Join(dir, "stale.sock")
	l, err := net.Listen("unix", stale)
	must(t, err)
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	l.Close()
	if _, err := os.Lstat(stale); err != nil {
		t.Fatal(err)
	}
	if _, err := NewClient(stale).List(ctx); !errors.Is(err, ErrOffline) {
		t.Errorf("stale socket = %v", err)
	}
	// Not a socket: refused, not offline.
	file := filepath.Join(dir, "file.sock")
	must(t, os.WriteFile(file, nil, 0o600))
	if _, err := NewClient(file).List(ctx); err == nil || errors.Is(err, ErrOffline) || !strings.Contains(err.Error(), "not a socket") {
		t.Errorf("regular file = %v", err)
	}
	// A socket in a directory others can write to could be anyone's.
	g := newGateway(t)
	must(t, os.Chmod(filepath.Dir(g.sock), 0o777))
	if _, err := NewClient(g.sock).List(ctx); err == nil || !strings.Contains(err.Error(), "not private") {
		t.Errorf("shared directory = %v", err)
	}
	must(t, os.Chmod(filepath.Dir(g.sock), 0o700))
	if _, err := NewClient(g.sock).List(ctx); err != nil {
		t.Errorf("private again = %v", err)
	}
	if len(g.seen()) != 1 {
		t.Errorf("the gateway was called %d times, once expected", len(g.seen()))
	}
}

func TestDefaultSocket(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/4242")
	if got := DefaultSocket(); got != "/run/user/4242/remote-dev-desktop/demo.sock" {
		t.Errorf("DefaultSocket = %s", got)
	}
	for _, v := range []string{"", "relative/dir"} {
		t.Setenv("XDG_RUNTIME_DIR", v)
		if got, want := DefaultSocket(), filepath.Join("/run/user", strconv.Itoa(os.Getuid()), "remote-dev-desktop", "demo.sock"); got != want {
			t.Errorf("XDG_RUNTIME_DIR=%q: %s, want %s", v, got, want)
		}
	}
}

func TestDirectURL(t *testing.T) {
	const site = "https://remotedev.ws"
	const direct = "https://k3jx.demo.remotedev.ws/"
	for raw, want := range map[string]string{
		// The gateway's link, as it gives it now: the demo's own origin.
		"https://remotedev.ws/demo/app/k3jx":     direct,
		"https://remotedev.ws/demo/app/k3jx/":    direct,
		"https://REMOTEDEV.WS/demo/app/k3jx":     direct,
		"https://remotedev.ws:443/demo/app/k3jx": direct,
		// Malformed, or another demo's, host's or path's.
		"http://remotedev.ws/demo/app/k3jx":               "",
		"https://evil.example/demo/app/k3jx":              "",
		"https://remotedev.ws.evil.example/demo/app/k3jx": "",
		"https://remotedev.ws:8443/demo/app/k3jx":         "",
		"https://remotedev.ws/demo/other/k3jx":            "",
		"https://remotedev.ws/demo/app/other":             "",
		"https://remotedev.ws/demo/app":                   "",
		"https://remotedev.ws/demo/app/k3jx?x=1":          "",
		"https://remotedev.ws/demo/app/k3jx?":             "",
		"https://remotedev.ws/demo/app/k3jx#x":            "",
		"https://u:p@remotedev.ws/demo/app/k3jx":          "",
		"https://remotedev.ws/x/demo/app/k3jx":            "",
		"https://remotedev.ws/demo/app/k3jx/x":            "",
		"https://remotedev.ws/demo/app/k3jx//":            "",
		"https://remotedev.ws/demo/%61pp/k3jx":            "",
		"https://remotedev.ws/demo/app/k3jx/../../":       "",
		"https:remotedev.ws/demo/app/k3jx":                "",
		"//remotedev.ws/demo/app/k3jx":                    "",
		"javascript:alert(1)//remotedev.ws/demo/":         "",
		"": "",
	} {
		if got, ok := directURL(raw, site, "app", "k3jx"); got != want || ok != (want != "") {
			t.Errorf("directURL(%q) = %q, %v; want %q", raw, got, ok, want)
		}
	}
	// Without a site (the desktop's list), any DNS name the gateway was set up for, with its
	// port kept; the path still has to be this demo's, and the host a name.
	for raw, want := range map[string]string{
		"https://other.example/demo/app/k3jx":         "https://k3jx.demo.other.example/",
		"https://Desk.Example:8443/demo/app/k3jx/":    "https://k3jx.demo.desk.example:8443/",
		"https://localhost:18443/demo/app/k3jx":       "https://k3jx.demo.localhost:18443/",
		"http://x/demo/app/k3jx":                      "",
		"https://127.0.0.1/demo/app/k3jx":             "",
		"https://[::1]:8443/demo/app/k3jx":            "",
		"https://remotedev.ws:/demo/app/k3jx":         "",
		"https://remotedev.ws:0/demo/app/k3jx":        "",
		"https://remotedev.ws:08443/demo/app/k3jx":    "",
		"https://remotedev.ws:65536/demo/app/k3jx":    "",
		"https://remotedev.ws./demo/app/k3jx":         "",
		"https://remote_dev.ws/demo/app/k3jx":         "",
		"https://-remotedev.ws/demo/app/k3jx":         "",
		"https://rémotedev.ws/demo/app/k3jx":          "",
		"https://xn--rmotedev-b1a.ws/demo/app/k3jx":   "https://k3jx.demo.xn--rmotedev-b1a.ws/",
		"https://" + longHost(243) + "/demo/app/k3jx": "https://k3jx.demo." + longHost(243) + "/",
		"https://" + longHost(244) + "/demo/app/k3jx": "",
	} {
		if got, ok := directURL(raw, "", "app", "k3jx"); got != want || ok != (want != "") {
			t.Errorf("directURL(%q, no site) = %q, %v; want %q", raw, got, ok, want)
		}
	}
	// A custom port is kept, and must be the site's.
	if got, _ := directURL("https://remotedev.ws:8443/demo/app/k3jx", "https://remotedev.ws:8443", "app", "k3jx"); got != "https://k3jx.demo.remotedev.ws:8443/" {
		t.Errorf("custom port = %q", got)
	}
	// The site must be an https origin; a path, http or a query is not one.
	for _, s := range []string{"http://remotedev.ws", "https://remotedev.ws/desk", "https://remotedev.ws?x", "https://u@remotedev.ws", "https://1.2.3.4", "::"} {
		if got, ok := directURL("https://remotedev.ws/demo/app/k3jx", s, "app", "k3jx"); ok {
			t.Errorf("site %q = %q", s, got)
		}
	}
	if got, ok := directURL("https://remotedev.ws/demo/app/k3jx", "https://remotedev.ws/", "app", "k3jx"); !ok || got != direct {
		t.Errorf("site with a final slash = %q", got)
	}
	// The name and id are the demo's own, and must be a slug and a DNS label.
	for _, c := range [][2]string{{"App", "k3jx"}, {"a/b", "k3jx"}, {"app", "K3JX"}, {"app", "k3.jx"}, {"app", ""}, {"", "k3jx"}} {
		raw := "https://remotedev.ws/demo/" + c[0] + "/" + c[1]
		if got, ok := directURL(raw, site, c[0], c[1]); ok {
			t.Errorf("name %q, id %q = %q", c[0], c[1], got)
		}
	}
}

// A bare "?" or "#" is refused on the gateway's link and on the site alike, though url.Parse
// drops it; so is an escaped one in the path.
func TestDirectURLRefusesBareQueryAndFragment(t *testing.T) {
	const site, link = "https://remotedev.ws", "https://remotedev.ws/demo/app/k3jx"
	for _, raw := range []string{link + "?", link + "#", link + "/?", link + "/#", link + "?#", link + "%3F", link + "%23"} {
		if got, ok := directURL(raw, site, "app", "k3jx"); ok {
			t.Errorf("gateway link %q = %q", raw, got)
		}
	}
	for _, s := range []string{site + "?", site + "#", site + "/?", site + "/#"} {
		if got, ok := directURL(link, s, "app", "k3jx"); ok {
			t.Errorf("site %q = %q", s, got)
		}
	}
	if got, ok := directURL(link, site, "app", "k3jx"); !ok || got != "https://k3jx.demo.remotedev.ws/" {
		t.Errorf("plain = %q, %v", got, ok)
	}
}

// longHost is a DNS name of n characters.
func longHost(n int) string {
	labels := []string{}
	for n > 0 {
		l := min(n, 63)
		if n-l == 1 { // no empty label at the end
			l--
		}
		labels = append(labels, strings.Repeat("a", l))
		n -= l + 1
	}
	return strings.Join(labels, ".")
}
