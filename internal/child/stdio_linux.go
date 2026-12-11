//go:build linux

package child

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// takeStdio moves the channel off file descriptors 0 and 1, and points them
// at /dev/null and standard error. The channel is the only thing that may
// write to the pipe the parent reads: a stray fmt.Println, or a program the
// child runs that inherits standard output, would otherwise land in the
// middle of a frame and take the channel down.
func takeStdio() (*os.File, *os.File, error) {
	in, err := unix.Dup(0)
	if err != nil {
		return nil, nil, fmt.Errorf("take standard input: %w", err)
	}

	out, err := unix.Dup(1)
	if err != nil {
		_ = unix.Close(in)

		return nil, nil, fmt.Errorf("take standard output: %w", err)
	}

	unix.CloseOnExec(in)
	unix.CloseOnExec(out)

	null, err := unix.Open(os.DevNull, unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("open %s: %w", os.DevNull, err)
	}

	err = unix.Dup3(null, 0, 0)
	_ = unix.Close(null)

	if err != nil {
		return nil, nil, fmt.Errorf("replace standard input: %w", err)
	}

	if err := unix.Dup3(2, 1, 0); err != nil {
		return nil, nil, fmt.Errorf("replace standard output: %w", err)
	}

	return os.NewFile(uintptr(in), "channel-in"), os.NewFile(uintptr(out), "channel-out"), nil
}
