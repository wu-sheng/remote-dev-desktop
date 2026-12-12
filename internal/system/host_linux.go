//go:build linux

package system

import (
	"os"
	"syscall"
)

// statfs asks the kernel for a mounted filesystem's size and free space.
func statfs(path string) (fsSpace, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return fsSpace{}, err
	}
	unit := uint64(st.Frsize) // the block counts' unit; Bsize on kernels that leave it unset
	if unit == 0 {
		unit = uint64(st.Bsize)
	}
	return fsSpace{size: st.Blocks * unit, free: st.Bfree * unit, avail: st.Bavail * unit}, nil
}

// ownerOf is the user id owning a file: for /proc/<pid>, the process's effective user.
func ownerOf(fi os.FileInfo) (uint32, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return st.Uid, true
}
