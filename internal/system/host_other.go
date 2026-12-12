//go:build !linux

package system

import (
	"errors"
	"os"
)

// The module reads Linux's procfs and sysfs; elsewhere it builds, and reports every
// source as unavailable.

func statfs(string) (fsSpace, error) { return fsSpace{}, errors.New("statfs: not supported here") }

func ownerOf(os.FileInfo) (uint32, bool) { return 0, false }
