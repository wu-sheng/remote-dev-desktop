//go:build linux

package demogateway

import (
	"encoding/binary"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// procHex prints an address as the kernel does in /proc/net/tcp: 32-bit words in host order.
func procHex(a netip.Addr) string {
	b := a.AsSlice()
	var s strings.Builder
	for i := 0; i < len(b); i += 4 {
		fmt.Fprintf(&s, "%08X", binary.NativeEndian.Uint32(b[i:]))
	}
	return s.String()
}

func TestScanTable(t *testing.T) {
	line := func(a netip.Addr, port int, ra netip.Addr, rport int, st string, uid, ino int) string {
		return fmt.Sprintf("   0: %s:%04X %s:%04X %s 00000000:00000000 00:00000000 00000000 %5d        0 %d 1 0000000000000000 100 0 0 10 0",
			procHex(a), port, procHex(ra), rport, st, uid, ino)
	}
	any4, mapped := netip.IPv4Unspecified(), netip.MustParseAddr("::ffff:127.0.0.1")
	tbl := "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n" +
		line(loopback, 3000, any4, 0, "0A", 1001, 111) + "\n" +
		line(loopback, 3001, any4, 0, "0A", 1001, 113) + "\n" +
		line(mapped, 3000, netip.IPv6Unspecified(), 0, "0A", 1002, 114) + "\n" +
		line(netip.IPv6Unspecified(), 3000, netip.IPv6Unspecified(), 0, "0A", 0, 115) + "\n" +
		line(loopback, 40000, loopback, 3000, "01", 1001, 116) + "\n" + // the client's end: not the server's
		line(loopback, 3000, loopback, 40001, "06", 0, 0) + "\n" + // TIME_WAIT: owner unknown
		line(loopback, 3000, loopback, 40002, "03", 1001, 0) + "\n" + // SYN_RECV, the listener's owner
		line(loopback, 3000, loopback, 40000, "01", 1001, 0) + "\n" // ESTABLISHED, not accepted yet
	ls, srv, found, err := scanTable(strings.NewReader(tbl), 3000, netip.MustParseAddrPort("127.0.0.1:40000"))
	if err != nil {
		t.Fatal(err)
	}
	want := []Socket{{loopback, 1001, 111}, {mapped, 1002, 114}, {netip.IPv6Unspecified(), 0, 115}}
	must(t, fmt.Sprint(ls) == fmt.Sprint(want), "listeners %v, want %v", ls, want)
	must(t, found && srv == Socket{loopback, 1001, 0}, "server end %v %v", srv, found)
	_, srv, found, _ = scanTable(strings.NewReader(tbl), 3000, netip.MustParseAddrPort("127.0.0.1:40002"))
	must(t, found && srv.UID == 1001, "SYN_RECV end %v %v", srv, found)
	for _, c := range []string{"127.0.0.1:40001", "127.0.0.1:40003"} {
		_, _, found, _ = scanTable(strings.NewReader(tbl), 3000, netip.MustParseAddrPort(c))
		must(t, !found, "%s found", c)
	}
	if _, _, _, err := scanTable(strings.NewReader("header\n   0: zz:1 x 0A a b c d 1 0 1\n"), 1, netip.AddrPort{}); err == nil {
		t.Fatal("garbage parsed")
	}
	huge := strings.Repeat(line(loopback, 9, any4, 0, "0A", 1, 1)+"\n", maxTableLines+1)
	if _, _, _, err := scanTable(strings.NewReader("header\n"+huge), 3000, netip.AddrPort{}); err == nil {
		t.Fatal("an unbounded table was read")
	}
}

// TestSystemProber runs against this machine's own /proc with a real socket.
func TestSystemProber(t *testing.T) {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	port := l.Addr().(*net.TCPAddr).Port
	p := SystemProber()
	socks, err := p.Listeners(port)
	must(t, err == nil && len(socks) == 1 && socks[0].Addr == loopback && socks[0].UID == uint32(os.Getuid()) && socks[0].Inode != 0,
		"listeners: %v %v", socks, err)
	prog, err := p.Program(socks[0].Inode)
	exe, _ := os.Executable()
	must(t, err == nil && prog == filepath.Base(exe), "program %q %v, want %q", prog, err, filepath.Base(exe))
	if _, err := p.Program(1); err == nil {
		t.Fatal("found a process for inode 1")
	}

	// A connection's server end, as connectedToPin reads it.
	c, err := net.Dial("tcp4", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	client := c.LocalAddr().(*net.TCPAddr).AddrPort()
	ls, srv, found, err := p.Accepted(port, client)
	must(t, err == nil && found && srv.Addr == loopback && srv.UID == uint32(os.Getuid()) && fmt.Sprint(ls) == fmt.Sprint(socks),
		"accepted: %v %v %v %v", ls, srv, found, err)
	_, _, found, _ = p.Accepted(port, netip.AddrPortFrom(loopback, client.Port()+1))
	must(t, !found, "a connection that was never made was found")
}

// racingProber hands the port to a new socket right after the check before connecting.
type racingProber struct {
	Prober
	armed atomic.Bool
	swap  func()
}

func (p *racingProber) Listeners(port int) ([]Socket, error) {
	socks, err := p.Prober.Listeners(port)
	if p.armed.CompareAndSwap(true, false) {
		p.swap()
	}
	return socks, err
}

// TestConnectRaceOnThisMachine: with real sockets, the app's port changes hands after the
// check before connecting. The connection lands on the new socket; the check after
// connecting sees it, closes it before a request is sent, and the demo answers 503.
func TestConnectRaceOnThisMachine(t *testing.T) {
	rp := &racingProber{Prober: SystemProber()}
	g, err := New(Options{Site: "https://" + testSite, Prober: rp})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.Close)
	la, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	app := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})}
	go app.Serve(la)
	t.Cleanup(func() { app.Close() })
	port := la.Addr().(*net.TCPAddr).Port
	d := register(t, g, "race", port, sessA, "/w/a")
	gw := httptest.NewServer(g.PublicHandler())
	t.Cleanup(gw.Close)
	cookie := signIn(t, g, d)

	var conns, closed, requests atomic.Int32
	other := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { requests.Add(1) }),
		ConnState: func(_ net.Conn, s http.ConnState) {
			switch s {
			case http.StateNew:
				conns.Add(1)
			case http.StateClosed:
				closed.Add(1)
			}
		},
	}
	t.Cleanup(func() { other.Close() })
	var swapErr error
	rp.swap = func() {
		la.Close()
		lb, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(port))
		if err != nil {
			swapErr = err
			return
		}
		go other.Serve(lb)
	}
	rp.armed.Store(true)
	res := via(t, gw, "GET", demoHost(d.ID), "/", "Cookie", cookieHeader(cookie))
	if swapErr != nil {
		t.Skipf("port %d was taken before the test could listen on it again: %v", port, swapErr)
	}
	must(t, res.StatusCode == http.StatusServiceUnavailable, "connection to the new socket: %d", res.StatusCode)
	for deadline := time.Now().Add(2 * time.Second); (conns.Load() == 0 || closed.Load() < conns.Load()) && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	must(t, conns.Load() == 1 && closed.Load() == 1 && requests.Load() == 0,
		"the new socket: %d connections, %d closed, %d requests", conns.Load(), closed.Load(), requests.Load())
	must(t, listDemos(t, g)[0].Status == StatusOffline, "demo still running")
}

// TestPinnedListenerOnThisMachine: a demo of a real app, pinned to its real socket, goes
// offline and fails closed when the port is listened on anew.
func TestPinnedListenerOnThisMachine(t *testing.T) {
	g, err := New(Options{Site: "https://" + testSite})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.Close)
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("old")) }))
	port := upstreamPort(t, app)
	d := register(t, g, "real", port, sessA, "/w/a")
	gw := httptest.NewServer(g.PublicHandler())
	t.Cleanup(gw.Close)
	cookie := signIn(t, g, d)
	res := via(t, gw, "GET", demoHost(d.ID), "/", "Cookie", cookieHeader(cookie))
	must(t, res.StatusCode == http.StatusOK, "running demo: %d", res.StatusCode)

	app.Close()
	var hits atomic.Int32
	l, err := net.Listen("tcp4", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Skipf("port %d was taken before the test could listen on it again: %v", port, err)
	}
	other := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) })}
	go other.Serve(l)
	t.Cleanup(func() { other.Close() })

	ds := listDemos(t, g)
	must(t, len(ds) == 1 && ds[0].Status == StatusOffline, "after the port was listened on anew: %+v", ds)
	res = via(t, gw, "GET", demoHost(d.ID), "/", "Cookie", cookieHeader(cookie))
	must(t, res.StatusCode == http.StatusServiceUnavailable && hits.Load() == 0, "replaced listener: %d, %d hits", res.StatusCode, hits.Load())
	// Registering the same app again pins the new socket under the same id and revokes old cookies.
	again := register(t, g, "real", port, sessA, "/w/a")
	must(t, again.ID == d.ID && again.Status == StatusRunning, "re-registration: %+v", again)
	res = via(t, gw, "GET", demoHost(d.ID), "/", "Cookie", cookieHeader(cookie))
	must(t, res.StatusCode != http.StatusOK && hits.Load() == 0, "previous cookie reached new app")
}
