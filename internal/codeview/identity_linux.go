//go:build linux

package codeview

import (
	"os"
	"runtime"
	"strconv"
	"syscall"
	"unsafe"
)

// statxTrap is the statx system call's number on this architecture (0: unknown here, so
// directories are told apart by inode alone). The standard library does not export it.
var statxTrap = map[string]uintptr{
	"amd64": 332, "386": 383, "arm": 397, "arm64": 291, "riscv64": 291, "loong64": 291,
	"ppc64": 383, "ppc64le": 383, "s390x": 379, "mips": 4366, "mipsle": 4366, "mips64": 5326, "mips64le": 5326,
}[runtime.GOARCH]

const (
	statxIno          = 0x100
	statxBtime        = 0x800
	atEmptyPath       = 0x1000
	atSymlinkNoFollow = 0x100
	atFDCWD           = -100
)

// statxBuf is struct statx: the same layout on every architecture.
type statxBuf struct {
	Mask       uint32
	Blksize    uint32
	Attributes uint64
	Nlink      uint32
	UID        uint32
	GID        uint32
	Mode       uint16
	_          uint16
	Ino        uint64
	Size       uint64
	Blocks     uint64
	AttrMask   uint64
	Atime      statxTime
	Btime      statxTime
	Ctime      statxTime
	Mtime      statxTime
	_          [128]byte
}

type statxTime struct {
	Sec  int64
	Nsec uint32
	_    int32
}

// identityOfFile identifies the open directory f: its inode and, where the file system
// records one, its birth time. A directory removed and created again at the same path often
// gets the same inode number back (ext4 hands it out again at once), never the same birth time.
func identityOfFile(f *os.File) (identity, error) {
	fi, err := f.Stat()
	if err != nil {
		return identity{}, err
	}
	id := identity{Dev: device(fi), Ino: inode(fi)}
	if statxTrap == 0 {
		return id, nil
	}
	rc, err := f.SyscallConn()
	if err != nil {
		return id, nil
	}
	empty := [1]byte{}
	_ = rc.Control(func(fd uintptr) {
		var st statxBuf
		_, _, errno := syscall.Syscall6(statxTrap, fd, uintptr(unsafe.Pointer(&empty[0])), atEmptyPath,
			statxIno|statxBtime, uintptr(unsafe.Pointer(&st)), 0)
		if errno == 0 && st.Mask&statxBtime != 0 && st.Ino == id.Ino {
			id.Birth = st.Btime.Sec*1e9 + int64(st.Btime.Nsec)
		}
	})
	return id, nil
}

// identityOfPath identifies the directory at path without following a final symlink.
func identityOfPath(path string) (identity, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return identity{}, err
	}
	id := identity{Dev: device(fi), Ino: inode(fi)}
	if statxTrap == 0 {
		return id, nil
	}
	p, err := syscall.BytePtrFromString(path)
	if err != nil {
		return identity{}, err
	}
	var st statxBuf
	fd := atFDCWD
	_, _, errno := syscall.Syscall6(statxTrap, uintptr(fd), uintptr(unsafe.Pointer(p)), atSymlinkNoFollow,
		statxIno|statxBtime, uintptr(unsafe.Pointer(&st)), 0)
	if errno == 0 && st.Mask&statxBtime != 0 && st.Ino == id.Ino {
		id.Birth = st.Btime.Sec*1e9 + int64(st.Btime.Nsec)
	}
	return id, nil
}

// openedPath is the path the kernel resolved for the open file f, all symlinks followed.
func openedPath(f *os.File) (string, bool) {
	rc, err := f.SyscallConn()
	if err != nil {
		return "", false
	}
	var p string
	var rerr error
	if err := rc.Control(func(fd uintptr) {
		p, rerr = os.Readlink("/proc/self/fd/" + strconv.Itoa(int(fd)))
	}); err != nil || rerr != nil {
		return "", false
	}
	return p, true
}
