//go:build !linux

package scanner

// setIdleIO is a no-op outside Linux. On macOS the counterpart is
// setiopolicy_np(IOPOL_THROTTLE) for the scanning thread, which x/sys/unix
// does not expose; a scan there competes with other I/O at normal priority.
func setIdleIO() (func() error, error) {
	return func() error { return nil }, nil
}
