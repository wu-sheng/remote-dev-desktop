//go:build !linux

package codeview

import "os"

// identityOfFile identifies the open directory f by its inode, where the system has one.
func identityOfFile(f *os.File) (identity, error) {
	fi, err := f.Stat()
	if err != nil {
		return identity{}, err
	}
	return identity{Dev: device(fi), Ino: inode(fi)}, nil
}

// identityOfPath identifies the directory at path without following a final symlink.
func identityOfPath(path string) (identity, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return identity{}, err
	}
	return identity{Dev: device(fi), Ino: inode(fi)}, nil
}

// openedPath is not known here: the check that uses it is skipped.
func openedPath(*os.File) (string, bool) { return "", false }
