package demogateway

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"time"
)

// Socket is one listening TCP socket on this machine.
type Socket struct {
	Addr  netip.Addr // the address it is bound to; from the IPv6 table, ::ffff:127.0.0.1 stays IPv6
	UID   uint32     // its owner
	Inode uint64     // its identity: a new socket gets a new inode
}

// Prober reads this machine's listening sockets.
type Prober interface {
	// Listeners reports every TCP socket listening on port, in this network namespace.
	Listeners(port int) ([]Socket, error)
	// Program names the executable of a process holding the socket with inode, such as
	// "aoe"; an error when no process of this user holds it.
	Program(inode uint64) (string, error)
	// Accepted reads, at one time, the listeners on port and the server's end of the
	// connection from client to 127.0.0.1:port; found is false while that is not listed.
	Accepted(port int, client netip.AddrPort) (listeners []Socket, server Socket, found bool, err error)
}

// platformPrograms are the platform's own servers and the agent CLIs: their listeners are
// never a demo, on whatever port they are.
var platformPrograms = map[string]bool{
	"aoe": true, "desktop-server": true, "demo-gateway": true, "haproxy": true,
	"claude": true, "codex": true, "kiro-cli": true, "kiro-cli-chat": true, "agy": true,
}

var loopback = netip.AddrFrom4([4]byte{127, 0, 0, 1})

// checkTarget checks that port can be a demo: an unprivileged port that is not the
// platform's, with exactly one listener on 127.0.0.1, an IPv4 socket owned by this user and
// not held by a platform program, or owned by root on a port the operator allowed
// (RootPorts). It returns that listener, which the demo is then pinned to.
func (g *Gateway) checkTarget(port int) (Socket, error) {
	if port < 1024 || port > 65535 {
		return Socket{}, fmt.Errorf("port %d: want an unprivileged port, 1024 to 65535", port)
	}
	if g.reserved[port] {
		return Socket{}, fmt.Errorf("port %d is the platform's own; it cannot be a demo", port)
	}
	socks, err := g.probe.Listeners(port)
	if err != nil {
		return Socket{}, fmt.Errorf("cannot read this machine's listeners: %w", err)
	}
	var loop []Socket
	var elsewhere []string
	for _, s := range socks {
		if s.Addr.Unmap() == loopback {
			loop = append(loop, s)
		} else {
			elsewhere = append(elsewhere, s.Addr.String())
		}
	}
	switch {
	case len(loop) == 0 && len(elsewhere) > 0:
		return Socket{}, fmt.Errorf("port %d listens on %s, not 127.0.0.1: bind the app to 127.0.0.1", port, strings.Join(elsewhere, ", "))
	case len(loop) == 0:
		return Socket{}, fmt.Errorf("nothing listens on 127.0.0.1:%d: start the app first", port)
	case len(loop) > 1:
		return Socket{}, fmt.Errorf("%d sockets listen on 127.0.0.1:%d; a demo needs exactly one", len(loop), port)
	}
	s := loop[0]
	if !s.Addr.Is4() {
		return Socket{}, fmt.Errorf("port %d listens on %s, an IPv6 socket: bind the app to 127.0.0.1", port, s.Addr)
	}
	switch {
	case s.UID == g.uid:
	case s.UID == 0 && g.rootPorts[port]:
		// Allowed by the operator, such as docker-proxy publishing a container's port. Its
		// process is root's and cannot be read without root; the socket is pinned all the same.
		return s, nil
	case s.UID == 0:
		return Socket{}, fmt.Errorf("127.0.0.1:%d belongs to root; the operator can allow root's listener on it with DEMO_ROOT_PORTS", port)
	default:
		return Socket{}, fmt.Errorf("127.0.0.1:%d belongs to another user", port)
	}
	prog, err := g.probe.Program(s.Inode)
	if err != nil {
		return Socket{}, fmt.Errorf("cannot find the process listening on 127.0.0.1:%d", port)
	}
	if platformPrograms[prog] {
		return Socket{}, fmt.Errorf("127.0.0.1:%d is %s, part of the platform; it cannot be a demo", port, prog)
	}
	return s, nil
}

// errOffline: the listener a demo was pinned to is no longer the one on its port.
var errOffline = errors.New("the demo's listener is gone or was replaced")

// listening reports whether pin is still the only listener on 127.0.0.1:port, IPv4 or
// IPv4-mapped. A socket opened anew on the port, even by the same app, is not: the demo
// fails closed.
func (g *Gateway) listening(port int, pin Socket) bool {
	socks, err := g.probe.Listeners(port)
	return err == nil && onlyPin(socks, pin)
}

// Reading again for a connection the table does not show yet: at most connectChecks
// readings, connectPause apart.
const (
	connectChecks = 3
	connectPause  = 2 * time.Millisecond
)

// connectedToPin checks a new connection to the demo's port before any byte of a request
// goes over it: the server's end of this very connection is listed, IPv4 and owned by the
// pinned listener's user, and in the same reading the pin is still the only listener on
// 127.0.0.1:port. With the check before connecting, this closes the race of a port that
// changed hands while connecting. A connection not listed yet is looked for again; any
// mismatch fails at once. What it cannot tell apart is a socket of the pin's own user
// that joined the port with SO_REUSEPORT and left again within the connect.
func (g *Gateway) connectedToPin(c net.Conn, port int, pin Socket) bool {
	ta, ok := c.LocalAddr().(*net.TCPAddr)
	if !ok {
		return false
	}
	ap := ta.AddrPort()
	client := netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
	for i := 0; i < connectChecks; i++ {
		if i > 0 {
			time.Sleep(connectPause)
		}
		ls, srv, found, err := g.probe.Accepted(port, client)
		if err != nil || !onlyPin(ls, pin) {
			return false
		}
		if found {
			return srv.Addr == loopback && srv.UID == pin.UID
		}
	}
	return false
}

// onlyPin: pin is the only listener on 127.0.0.1 among socks, IPv4 or IPv4-mapped.
func onlyPin(socks []Socket, pin Socket) bool {
	found := false
	for _, s := range socks {
		if s.Addr.Unmap() != loopback {
			continue
		}
		if s != pin || found {
			return false
		}
		found = true
	}
	return found
}
