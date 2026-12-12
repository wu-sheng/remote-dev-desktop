//go:build !unix

package demos

import "errors"

// The gateway's control socket is a Unix socket.
func checkSocket(string) error { return errors.New("the demo gateway needs a Unix system") }

func isOffline(error) bool { return false }
