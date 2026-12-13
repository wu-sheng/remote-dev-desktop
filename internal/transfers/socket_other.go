//go:build !unix

package transfers

import "os"

// The files service's socket is a Unix socket.
func checkSocket(string) error {
	return &socketError{"the file transfer service needs a Unix system"}
}

func isOffline(error) bool { return false }

const openFlags = os.O_RDONLY
