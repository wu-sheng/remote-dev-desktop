//go:build unix

package demos

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// checkSocket makes sure the control socket is the gateway's: a socket owned by this user, in
// a directory of this user's that nobody else can write. A missing socket is ErrOffline.
func checkSocket(path string) error {
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return ErrOffline
	}
	if err != nil {
		return fmt.Errorf("the demo gateway's socket %s cannot be read", path)
	}
	uid := uint32(os.Getuid())
	if fi.Mode().Type() != fs.ModeSocket {
		return fmt.Errorf("%s is not the demo gateway's socket: it is not a socket", path)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || st.Uid != uid {
		return fmt.Errorf("%s is not the demo gateway's socket: another user owns it", path)
	}
	di, err := os.Lstat(filepath.Dir(path))
	if err != nil || !di.IsDir() {
		return fmt.Errorf("the demo gateway's socket directory %s is not a directory", filepath.Dir(path))
	}
	if st, ok := di.Sys().(*syscall.Stat_t); !ok || st.Uid != uid || di.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("the demo gateway's socket directory %s is not private: another user owns it or can write to it", filepath.Dir(path))
	}
	return nil
}

// isOffline tells a gateway that is not running (nothing listens on its socket, or the socket
// went away meanwhile) from other failures.
func isOffline(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ENOENT)
}
