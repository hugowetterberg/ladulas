package scanner

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// From linux/ioprio.h.
const (
	ioprioWhoProcess = 1
	ioprioClassShift = 13
	ioprioClassIdle  = 3
)

// setIdleIO puts the calling OS thread in the idle I/O scheduling class and
// returns a function that restores its previous priority. I/O priority is
// per thread (who=PROCESS with pid 0 means the calling thread), so the
// caller must have locked its goroutine to the thread. Only the BFQ and
// mq-deadline schedulers honour the class; under "none" it has no effect,
// and the scan's rate limit is the throttle that can be relied on.
func setIdleIO() (func() error, error) {
	old, _, errno := unix.Syscall(unix.SYS_IOPRIO_GET, ioprioWhoProcess, 0, 0)
	if errno != 0 {
		return nil, fmt.Errorf("ioprio_get: %w", errno)
	}

	err := ioprioSet(ioprioClassIdle << ioprioClassShift)
	if err != nil {
		return nil, err
	}

	return func() error { return ioprioSet(old) }, nil
}

func ioprioSet(prio uintptr) error {
	_, _, errno := unix.Syscall(unix.SYS_IOPRIO_SET, ioprioWhoProcess, 0, prio)
	if errno != 0 {
		return fmt.Errorf("ioprio_set: %w", errno)
	}

	return nil
}

// ioClass returns the I/O scheduling class of the calling thread.
func ioClass() (int, error) {
	prio, _, errno := unix.Syscall(unix.SYS_IOPRIO_GET, ioprioWhoProcess, 0, 0)
	if errno != 0 {
		return 0, fmt.Errorf("ioprio_get: %w", errno)
	}

	return int(prio >> ioprioClassShift), nil
}
