//go:build !unix

package memory

import "errors"

func checkSocket(string) error { return errors.New("the shared memory service needs a Unix system") }

func isOffline(error) bool { return false }
