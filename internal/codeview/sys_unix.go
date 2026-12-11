//go:build unix

package codeview

import (
	"os"
	"syscall"
)

// Open flags for reading: O_NONBLOCK so that opening a FIFO never waits for a writer, and
// O_DIRECTORY so that a directory open fails at once on anything else.
const (
	openFileFlags = os.O_RDONLY | syscall.O_NONBLOCK
	openDirFlags  = os.O_RDONLY | syscall.O_NONBLOCK | syscall.O_DIRECTORY
)

// lockFile takes an exclusive lock on f, waiting for any other process holding it.
func lockFile(f *os.File) error {
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if err != syscall.EINTR {
			return err
		}
	}
}

func inode(fi os.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Ino)
	}
	return 0
}

func device(fi os.FileInfo) uint64 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Dev)
	}
	return 0
}
