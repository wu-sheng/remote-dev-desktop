//go:build !linux

package demogateway

import (
	"errors"
	"io/fs"
	"net"
	"net/netip"
)

var errUnsupported = errors.New("listener checks need Linux's /proc")

// SystemProber fails closed off Linux: no listener can be checked, so none is published.
func SystemProber() Prober { return noProber{} }

type noProber struct{}

func (noProber) Listeners(int) ([]Socket, error) { return nil, errUnsupported }
func (noProber) Program(uint64) (string, error)  { return "", errUnsupported }
func (noProber) Accepted(int, netip.AddrPort) ([]Socket, Socket, bool, error) {
	return nil, Socket{}, false, errUnsupported
}

// peerUID cannot be read here: the socket's mode and its private directory guard it.
func peerUID(net.Conn) (uint32, error) { return 0, errUnsupported }

// ownedByMe cannot tell here, so no directory passes.
func ownedByMe(fs.FileInfo) bool { return false }
