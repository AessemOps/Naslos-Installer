//go:build !unix && !windows

package state

// processAlive conservatively assumes the PID is alive on unknown platforms so
// Lock falls back to the 24-hour staleness window.
func processAlive(pid int) bool {
	return pid > 0
}
