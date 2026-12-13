//go:build unix

package transfers

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// checkSocket makes sure the socket is the files service's: a socket owned by this user, in a
// directory of this user's that nobody else can write. A missing socket is ErrOffline.
func checkSocket(path string) error {
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return ErrOffline
	}
	if err != nil {
		return &socketError{"the file transfer service's socket cannot be read"}
	}
	uid := uint32(os.Getuid())
	if fi.Mode().Type() != fs.ModeSocket {
		return &socketError{"the file transfer service's socket path is not a socket"}
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || st.Uid != uid {
		return &socketError{"the file transfer service's socket belongs to another user"}
	}
	di, err := os.Lstat(filepath.Dir(path))
	if err != nil || !di.IsDir() {
		return &socketError{"the file transfer service's socket directory is not a directory"}
	}
	if st, ok := di.Sys().(*syscall.Stat_t); !ok || st.Uid != uid || di.Mode().Perm()&0o022 != 0 {
		return &socketError{"the file transfer service's socket directory is not private"}
	}
	return nil
}

// isOffline tells a service that is not running from other failures.
func isOffline(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ENOENT)
}

// openFlags open a source file without following a final symlink and without waiting on a
// FIFO or device.
const openFlags = os.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK
