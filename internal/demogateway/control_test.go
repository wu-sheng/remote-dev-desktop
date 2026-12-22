package demogateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestRegisterRejectsBadRequests(t *testing.T) {
	g, fp, _ := newTestGateway(t)
	fp.up(4000, 1)
	for _, tc := range []struct {
		name, body string
		code       int
	}{
		{"upper-case name", regBody("App", 4000, sessA, "/w/a"), 400},
		{"leading hyphen", regBody("-app", 4000, sessA, "/w/a"), 400},
		{"name too long", regBody(strings.Repeat("a", 64), 4000, sessA, "/w/a"), 400},
		{"name with a dot", regBody("a.b", 4000, sessA, "/w/a"), 400},
		{"privileged port", regBody("app", 80, sessA, "/w/a"), 400},
		{"port out of range", regBody("app", 70000, sessA, "/w/a"), 400},
		{"aoe's port", regBody("app", 8080, sessA, "/w/a"), 400},
		{"desktop-server's port", regBody("app", 8090, sessA, "/w/a"), 400},
		{"the gateway's port", regBody("app", 8091, sessA, "/w/a"), 400},
		{"bad session", regBody("app", 4000, "XYZ", "/w/a"), 400},
		{"relative root", regBody("app", 4000, sessA, "w/a"), 400},
		{"unclean root", regBody("app", 4000, sessA, "/w/../a"), 400},
		{"a generic URL", `{"name":"app","port":4000,"session":"` + sessA + `","root":"/w/a","url":"http://10.0.0.1/"}`, 400},
		{"a target host", `{"name":"app","port":4000,"session":"` + sessA + `","root":"/w/a","host":"example.com"}`, 400},
		{"a URL as the port", `{"name":"app","port":"http://127.0.0.1:4000","session":"` + sessA + `","root":"/w/a"}`, 400},
		{"two objects", regBody("app", 4000, sessA, "/w/a") + "{}", 400},
		{"control characters", `{"name":"app","port":4000,"session":"` + sessA + `","root":"/w/a","branch":"a\u0007"}`, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if rec := control(g, "POST", "/demos", tc.body); rec.Code != tc.code {
				t.Fatalf("got %d %s, want %d", rec.Code, rec.Body, tc.code)
			}
		})
	}
	req := control(g, "POST", "/demos", "")
	must(t, req.Code == http.StatusUnsupportedMediaType, "no JSON content type: %d", req.Code)
	must(t, len(listDemos(t, g)) == 0, "a bad request registered a demo")
}

func TestRegisterChecksTheListener(t *testing.T) {
	g, fp, _ := newTestGateway(t)
	me := uint32(os.Getuid())
	fp.set(4001, Socket{Addr: netip.IPv4Unspecified(), UID: me, Inode: 11}, "node")
	fp.set(4002, Socket{Addr: netip.IPv6Loopback(), UID: me, Inode: 12}, "node")
	fp.set(4003, Socket{Addr: loopback, UID: me + 1, Inode: 13}, "node")
	fp.set(4004, Socket{Addr: loopback, UID: me, Inode: 14}, "aoe")
	fp.set(4005, Socket{Addr: loopback, UID: me, Inode: 15}, "desktop-server")
	fp.set(4006, Socket{Addr: loopback, UID: me, Inode: 16}, "node")
	fp.add(4006, Socket{Addr: loopback, UID: me, Inode: 17}, "node")
	fp.set(4007, Socket{Addr: loopback, UID: me, Inode: 18}, "node")
	fp.mu.Lock()
	delete(fp.progs, 18) // no process of this user's holds it
	fp.mu.Unlock()
	fp.set(4008, Socket{Addr: netip.MustParseAddr("::ffff:127.0.0.1"), UID: me, Inode: 19}, "node")
	fp.set(4009, Socket{Addr: loopback, UID: 0, Inode: 20}, "docker-proxy")
	for port, want := range map[int]string{
		4000: "nothing listens", 4001: "bind the app to 127.0.0.1", 4002: "bind the app to 127.0.0.1",
		4003: "another user", 4004: "part of the platform", 4005: "part of the platform",
		4006: "exactly one", 4007: "cannot find the process", 4008: "an IPv6 socket",
		4009: "DEMO_ROOT_PORTS",
	} {
		rec := control(g, "POST", "/demos", regBody("app", port, sessA, "/w/a"))
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), want) {
			t.Errorf("port %d: %d %s, want 400 with %q", port, rec.Code, rec.Body, want)
		}
	}
}

// TestRootPorts: DEMO_ROOT_PORTS lets root's IPv4 loopback listener on the listed ports be
// a demo, pinned like any other; nothing else of root's, and nobody else's.
func TestRootPorts(t *testing.T) {
	for in, want := range map[string]string{"": "[]", " ": "[]", "18080": "[18080]", "18080, 4010,": "[18080 4010]"} {
		got, err := ParseRootPorts(in)
		must(t, err == nil && fmt.Sprint(got) == want, "%q: %v %v", in, got, err)
	}
	for _, in := range []string{"abc", "18080;18081", "+18080", "18080 18081", "0x4000"} {
		if _, err := ParseRootPorts(in); err == nil {
			t.Errorf("%q parsed", in)
		}
	}
	for _, ports := range [][]int{{8080}, {8090}, {8091}, {18443}, {80}, {0}, {70000}} {
		if _, err := New(Options{Site: "https://" + testSite, Prober: newFakeProber(), RootPorts: ports}); err == nil {
			t.Errorf("root ports %v accepted", ports)
		}
	}
	if _, err := New(Options{Site: "https://" + testSite, Prober: newFakeProber(), ReservedPorts: []int{4010}, RootPorts: []int{4010}}); err == nil {
		t.Error("a reserved port (the gateway's own --listen) accepted as a root port")
	}

	g, fp, _ := newTestGateway(t, func(o *Options) { o.RootPorts = []int{4010, 4011, 4012} })
	me := uint32(os.Getuid())
	// docker-proxy: root's, its process out of sight (no Program entry), on a listed port.
	fp.set(4010, Socket{Addr: loopback, UID: 0, Inode: 30}, "")
	fp.mu.Lock()
	delete(fp.progs, 30)
	fp.mu.Unlock()
	fp.set(4011, Socket{Addr: loopback, UID: me + 7, Inode: 31}, "node")                       // another user, listed or not
	fp.set(4012, Socket{Addr: netip.MustParseAddr("::ffff:127.0.0.1"), UID: 0, Inode: 32}, "") // IPv6, not IPv4
	fp.set(4013, Socket{Addr: loopback, UID: 0, Inode: 33}, "docker-proxy")                    // not listed
	fp.set(4014, Socket{Addr: netip.IPv4Unspecified(), UID: 0, Inode: 34}, "docker-proxy")     // all interfaces
	d := register(t, g, "observability", 4010, sessA, "/w/obs")
	must(t, d.Status == StatusRunning, "root listener on a listed port: %+v", d)
	for port, want := range map[int]string{4011: "another user", 4012: "an IPv6 socket", 4013: "DEMO_ROOT_PORTS", 4014: "bind the app"} {
		rec := control(g, "POST", "/demos", regBody("x", port, sessA, "/w/x"))
		must(t, rec.Code == http.StatusBadRequest && strings.Contains(rec.Body.String(), want), "port %d: %d %s", port, rec.Code, rec.Body)
	}
	// Still pinned: the container restarts, docker-proxy opens a new socket, the demo fails closed.
	fp.set(4010, Socket{Addr: loopback, UID: 0, Inode: 35}, "")
	ds := listDemos(t, g)
	must(t, len(ds) == 1 && ds[0].Status == StatusOffline, "after docker-proxy restarted: %+v", ds)
	// So does another user taking a listed port over.
	again := register(t, g, "observability", 4010, sessA, "/w/obs")
	fp.set(4010, Socket{Addr: loopback, UID: me + 7, Inode: 36}, "node")
	ds = listDemos(t, g)
	must(t, len(ds) == 1 && ds[0].ID == again.ID && ds[0].Status == StatusOffline, "another owner took the port: %+v", ds)
}

func TestRegisterIsIdempotentAndKeepsDeploymentsApart(t *testing.T) {
	g, fp, _ := newTestGateway(t)
	fp.up(4000, 1)
	fp.up(4001, 2)
	fp.up(4002, 3)

	rec := control(g, "POST", "/demos", regBody("app", 4000, sessA, "/w/a"))
	must(t, rec.Code == http.StatusCreated, "first registration: %d %s", rec.Code, rec.Body)
	var a Demo
	_ = json.Unmarshal(rec.Body.Bytes(), &a)
	must(t, idPattern.MatchString(a.ID), "id %q is not a 16-character DNS label", a.ID)
	must(t, a.URL == "https://"+testSite+"/demo/app/"+a.ID && a.Status == StatusRunning, "demo %+v", a)
	must(t, a.Name == "app" && a.Port == 4000 && a.Session == sessA && a.SessionName == "human" && a.Root == "/w/a" && a.Branch == "main",
		"fields not echoed: %+v", a)

	// The same app again: the same demo, with its display fields brought up to date.
	again := strings.Replace(regBody("app", 4000, sessA, "/w/a"), `"main"`, `"feature"`, 1)
	rec = control(g, "POST", "/demos", again)
	must(t, rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), a.ID) && strings.Contains(rec.Body.String(), "feature"),
		"idempotent registration: %d %s", rec.Code, rec.Body)

	// The same name from another session's worktree is a deployment of its own.
	b := register(t, g, "app", 4001, sessB, "/w/b")
	must(t, b.ID != a.ID, "two worktrees share demo %s", a.ID)

	// No replacing a running demo, nor publishing its listener twice.
	rec = control(g, "POST", "/demos", regBody("app", 4002, sessA, "/w/a"))
	must(t, rec.Code == http.StatusConflict && strings.Contains(rec.Body.String(), a.ID), "moved while running: %d %s", rec.Code, rec.Body)
	rec = control(g, "POST", "/demos", regBody("other", 4000, sessB, "/w/b"))
	must(t, rec.Code == http.StatusConflict, "one listener, two demos: %d %s", rec.Code, rec.Body)

	// The app restarts: a new socket on the same port. The old demo is offline and fails
	// closed; registering again reconnects it under the same id.
	fp.up(4000, 99)
	ds := listDemos(t, g)
	must(t, len(ds) == 2 && ds[0].ID == a.ID && ds[0].Status == StatusOffline && ds[1].Status == StatusRunning, "after restart: %+v", ds)
	rec = control(g, "POST", "/demos", regBody("app", 4000, sessA, "/w/a"))
	must(t, rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), a.ID), "replacement: %d %s", rec.Code, rec.Body)
	ds = listDemos(t, g)
	must(t, len(ds) == 2 && ds[0].ID == b.ID && ds[1].ID == a.ID && ds[1].Status == StatusRunning, "reconnected demo: %+v", ds)

	// A session may publish for itself only.
	rec = control(g, "POST", "/demos", regBody("x", 4002, sessA, "/w/a"), SessionHeader, sessB)
	must(t, rec.Code == http.StatusForbidden, "publishing for another session: %d", rec.Code)
}

func TestDeleteEnforcesTheOwner(t *testing.T) {
	g, fp, _ := newTestGateway(t)
	fp.up(4000, 1)
	fp.up(4001, 2)
	a := register(t, g, "app", 4000, sessA, "/w/a")
	b := register(t, g, "app", 4001, sessB, "/w/b")

	must(t, control(g, "DELETE", "/demos/"+a.ID, "", SessionHeader, sessB).Code == http.StatusForbidden, "another session revoked it")
	must(t, control(g, "DELETE", "/demos/"+a.ID, "", SessionHeader, "nope").Code == http.StatusBadRequest, "malformed owner accepted")
	must(t, len(listDemos(t, g)) == 2, "a refused DELETE revoked a demo")
	must(t, control(g, "DELETE", "/demos/"+a.ID, "", SessionHeader, sessA).Code == http.StatusNoContent, "owner cannot revoke")
	must(t, control(g, "DELETE", "/demos/"+a.ID, "").Code == http.StatusNotFound, "revoked twice")
	must(t, control(g, "DELETE", "/demos/"+b.ID, "").Code == http.StatusNoContent, "desktop-server (no owner) cannot revoke")
	must(t, len(listDemos(t, g)) == 0, "demos left")
	must(t, control(g, "PUT", "/demos", "{}").Code == http.StatusMethodNotAllowed, "PUT accepted")
}

func TestControlSocket(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the control socket's checks need Linux")
	}
	base, err := os.MkdirTemp("", "rdd") // short: a socket path has to fit 108 bytes
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	dir := filepath.Join(base, "remote-dev-desktop")
	path := filepath.Join(dir, "demo.sock")

	// A stale socket from a stopped gateway is replaced, and a directory too open is closed.
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	stale, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	stale.(*net.UnixListener).SetUnlinkOnClose(false)
	stale.Close()

	l, err := ListenControl(path)
	if err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]fs.FileMode{dir: 0o700, path: 0o600} {
		fi, err := os.Stat(p)
		must(t, err == nil && fi.Mode().Perm() == want, "%s: mode %v, want %v", p, fi.Mode().Perm(), want)
	}
	g, _, _ := newTestGateway(t)
	srv := &http.Server{Handler: g.ControlHandler()}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })

	if _, err := ListenControl(path); err == nil || !strings.Contains(err.Error(), "another demo-gateway") {
		t.Fatalf("a second gateway took the live socket: %v", err)
	}
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		}}}
	res, err := client.Get("http://unix/demos")
	if err != nil {
		t.Fatal(err)
	}
	var body struct{ Demos []Demo }
	err = json.NewDecoder(res.Body).Decode(&body)
	res.Body.Close()
	must(t, err == nil && res.StatusCode == http.StatusOK && body.Demos != nil && len(body.Demos) == 0,
		"GET /demos over the socket: %d %v %+v", res.StatusCode, err, body)

	srv.Close()
	_, err = os.Lstat(path)
	must(t, os.IsNotExist(err), "socket left behind after close: %v", err)

	// Not a socket: refused, not removed.
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ListenControl(path); err == nil {
		t.Fatal("listened over a regular file")
	}
	// A symlinked directory is refused.
	link := filepath.Join(base, "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	if _, err := ListenControl(filepath.Join(link, "demo.sock")); err == nil {
		t.Fatal("listened in a symlinked directory")
	}
}

// TestJoinedListenerFailsClosed: a second socket on the pinned port, IPv4 (SO_REUSEPORT) or
// IPv4-mapped IPv6, could take the demo's connections: the demo is offline while it is there.
func TestJoinedListenerFailsClosed(t *testing.T) {
	g, fp, _ := newTestGateway(t)
	fp.up(4000, 1)
	d := register(t, g, "app", 4000, sessA, "/w/a")
	me := uint32(os.Getuid())
	for _, extra := range []Socket{
		{Addr: loopback, UID: me, Inode: 2},
		{Addr: netip.MustParseAddr("::ffff:127.0.0.1"), UID: me, Inode: 3},
	} {
		fp.add(4000, extra, "node")
		ds := listDemos(t, g)
		must(t, len(ds) == 1 && ds[0].ID == d.ID && ds[0].Status == StatusOffline, "with %v joined: %+v", extra, ds)
		fp.up(4000, 1)
		must(t, listDemos(t, g)[0].Status == StatusRunning, "pinned socket alone again")
	}
	// A socket on another address of the port does not compete for 127.0.0.1.
	fp.add(4000, Socket{Addr: netip.MustParseAddr("10.0.0.5"), UID: me, Inode: 4}, "node")
	must(t, listDemos(t, g)[0].Status == StatusRunning, "an unrelated address took the demo offline")
}
