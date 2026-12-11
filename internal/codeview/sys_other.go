//go:build !unix

package codeview

import "os"

const (
	openFileFlags = os.O_RDONLY
	openDirFlags  = os.O_RDONLY
)

// lockFile has no portable equivalent here; registry writers are not serialized.
func lockFile(*os.File) error { return nil }

func inode(os.FileInfo) uint64 { return 0 }

func device(os.FileInfo) uint64 { return 0 }
