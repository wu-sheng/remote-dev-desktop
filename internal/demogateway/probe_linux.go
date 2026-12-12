//go:build linux

package demogateway

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// SystemProber reads listeners from /proc/self/net/tcp{,6} and finds their processes
// through /proc/<pid>/fd, with this user's own rights.
func SystemProber() Prober { return procProber{root: "/proc"} }

type procProber struct{ root string }

// maxTableLines bounds one reading of a socket table (about 10 MiB of text); a bigger
// table fails the check rather than costing more.
const maxTableLines = 1 << 16

func (p procProber) Listeners(port int) ([]Socket, error) {
	ls, _, _, err := p.read(port, netip.AddrPort{})
	return ls, err
}

func (p procProber) Accepted(port int, client netip.AddrPort) ([]Socket, Socket, bool, error) {
	return p.read(port, client)
}

// read streams the IPv4 and IPv6 tables once, line by line, in constant memory.
func (p procProber) read(port int, client netip.AddrPort) (ls []Socket, srv Socket, found bool, err error) {
	for _, name := range []string{"tcp", "tcp6"} {
		f, err := os.Open(filepath.Join(p.root, "self", "net", name))
		if err != nil {
			if name == "tcp6" && errors.Is(err, fs.ErrNotExist) { // IPv6 disabled
				continue
			}
			return nil, Socket{}, false, err
		}
		l, s, ok, err := scanTable(f, port, client)
		f.Close()
		if err != nil {
			return nil, Socket{}, false, err
		}
		ls = append(ls, l...)
		if ok && !found {
			srv, found = s, true
		}
	}
	return ls, srv, found, nil
}

// scanTable reads a /proc/net/tcp or tcp6 table: the sockets listening on port and, when
// client is set, the server's end of the connection from client to port:
//
//	sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
//	 0: 0100007F:1F90 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1001        0 12345 ...
//
// That end is listed from the handshake on, owned by the listener's user until accepted and
// by the accepting process's user after; its state is SYN_RECV (03) or ESTABLISHED (01).
func scanTable(r io.Reader, port int, client netip.AddrPort) (ls []Socket, srv Socket, found bool, err error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 512), 4096)
	for n := 0; sc.Scan(); n++ {
		if n == 0 { // the header
			continue
		}
		if n > maxTableLines {
			return nil, Socket{}, false, errors.New("the socket table is too large to check")
		}
		f := strings.Fields(sc.Text())
		if len(f) < 10 {
			continue
		}
		listen := f[3] == "0A" // TCP_LISTEN
		if !listen && (!client.IsValid() || (f[3] != "01" && f[3] != "03")) {
			continue
		}
		addr, p, ok := parseProcAddr(f[1])
		if !ok {
			return nil, Socket{}, false, errors.New("unexpected address in the socket table")
		}
		if p != port {
			continue
		}
		uid, err1 := strconv.ParseUint(f[7], 10, 32)
		ino, err2 := strconv.ParseUint(f[9], 10, 64)
		if err1 != nil || err2 != nil {
			return nil, Socket{}, false, errors.New("unexpected owner or inode in the socket table")
		}
		s := Socket{Addr: addr, UID: uint32(uid), Inode: ino}
		if listen {
			ls = append(ls, s)
			continue
		}
		raddr, rport, ok := parseProcAddr(f[2])
		if !ok {
			return nil, Socket{}, false, errors.New("unexpected address in the socket table")
		}
		if !found && raddr.Unmap() == client.Addr() && rport == int(client.Port()) {
			srv, found = s, true
		}
	}
	return ls, srv, found, sc.Err()
}

// parseProcAddr reads "0100007F:1F90": the address as 32-bit words the kernel prints in
// host byte order, then the port.
func parseProcAddr(s string) (netip.Addr, int, bool) {
	a, ps, ok := strings.Cut(s, ":")
	if !ok || len(ps) != 4 {
		return netip.Addr{}, 0, false
	}
	port, err := strconv.ParseUint(ps, 16, 16)
	if err != nil {
		return netip.Addr{}, 0, false
	}
	raw, err := hex.DecodeString(a)
	if err != nil || (len(raw) != 4 && len(raw) != 16) {
		return netip.Addr{}, 0, false
	}
	b := make([]byte, len(raw))
	for i := 0; i < len(raw); i += 4 {
		binary.NativeEndian.PutUint32(b[i:], binary.BigEndian.Uint32(raw[i:]))
	}
	addr, _ := netip.AddrFromSlice(b)
	return addr, int(port), true
}

func (p procProber) Program(inode uint64) (string, error) {
	want := "socket:[" + strconv.FormatUint(inode, 10) + "]"
	pids, err := os.ReadDir(p.root)
	if err != nil {
		return "", err
	}
	for _, e := range pids {
		pid := e.Name()
		if pid == "" || strings.Trim(pid, "0123456789") != "" {
			continue
		}
		dir := filepath.Join(p.root, pid, "fd")
		fds, err := os.ReadDir(dir) // another user's process, or gone: not readable
		if err != nil {
			continue
		}
		for _, fd := range fds {
			if l, err := os.Readlink(filepath.Join(dir, fd.Name())); err == nil && l == want {
				return programName(filepath.Join(p.root, pid)), nil
			}
		}
	}
	return "", errors.New("no process of this user holds the socket")
}

// programName is the base name of a process's executable, or its comm when the executable
// cannot be read.
func programName(dir string) string {
	if exe, err := os.Readlink(filepath.Join(dir, "exe")); err == nil {
		return filepath.Base(strings.TrimSuffix(exe, " (deleted)"))
	}
	comm, _ := os.ReadFile(filepath.Join(dir, "comm"))
	return strings.TrimSpace(string(comm))
}

// ownedByMe reports whether this user owns the file.
func ownedByMe(fi fs.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && st.Uid == uint32(os.Getuid())
}

// peerUID is the user on the other end of a Unix socket connection.
func peerUID(c net.Conn) (uint32, error) {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return 0, errors.New("not a Unix socket")
	}
	rc, err := uc.SyscallConn()
	if err != nil {
		return 0, err
	}
	var cred *syscall.Ucred
	var cerr error
	if err := rc.Control(func(fd uintptr) {
		cred, cerr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return 0, err
	}
	if cerr != nil {
		return 0, cerr
	}
	return cred.Uid, nil
}
