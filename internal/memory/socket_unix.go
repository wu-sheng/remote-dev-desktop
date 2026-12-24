//go:build unix

package memory

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// checkSocket makes sure the path is a socket that only root or this user could have put there.
// The service runs as an account of its own, so the socket's owner is not this user.
func checkSocket(path string) error {
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return ErrOffline
	}
	if err != nil {
		return errors.New("the shared memory service's socket cannot be read")
	}
	if fi.Mode().Type() != fs.ModeSocket {
		return errors.New("the shared memory service's socket path is not a socket")
	}
	di, err := os.Lstat(filepath.Dir(path))
	if err != nil || !di.IsDir() {
		return errors.New("the shared memory service's socket directory is not a directory")
	}
	st, ok := di.Sys().(*syscall.Stat_t)
	if !ok || st.Uid != 0 && st.Uid != uint32(os.Getuid()) || di.Mode().Perm()&0o022 != 0 {
		return errors.New("the shared memory service's socket directory can be written by others")
	}
	return nil
}

func isOffline(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ENOENT)
}
