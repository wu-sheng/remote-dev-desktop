//go:build !linux

package main

import (
	"errors"
	"io/fs"
	"net"
)

var errUnsupported = errors.New("file-gateway needs Linux")

func peerUID(net.Conn) (int, error) { return 0, errUnsupported }

func ownedByMe(fs.FileInfo) bool { return false }

func lockFile(string) (func(), error) { return nil, errUnsupported }
