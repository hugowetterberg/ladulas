//go:build !linux

package scanner

// setIdleIO is a no-op outside Linux for now.
func setIdleIO() (func() error, error) {
	return func() error { return nil }, nil
}

func ioClass() (int, error) { return 0, nil }
