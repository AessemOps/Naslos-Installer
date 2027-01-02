//go:build unix

package state

import (
	"errors"
	"syscall"
)

// processAlive reports whether a process with the given PID exists.
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	if err == nil {
		return true
	}
	// EPERM means the process exists under another user; ESRCH means it is gone.
	return errors.Is(err, syscall.EPERM)
}
