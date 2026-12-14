package logging

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// sendLarge hands journald an entry too large for a datagram, in a sealed
// memfd passed as the only content of one.
func (c *journalConn) sendLarge(b []byte) error {
	fd, err := unix.MemfdCreate("ladulas-sync-journal", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	if err != nil {
		return fmt.Errorf("create memfd for journald: %w", err)
	}

	f := os.NewFile(uintptr(fd), "ladulas-sync-journal")
	defer func() { _ = f.Close() }()

	_, err = f.Write(b)
	if err != nil {
		return fmt.Errorf("write memfd for journald: %w", err)
	}

	_, err = unix.FcntlInt(f.Fd(), unix.F_ADD_SEALS,
		unix.F_SEAL_SHRINK|unix.F_SEAL_GROW|unix.F_SEAL_WRITE|unix.F_SEAL_SEAL)
	if err != nil {
		return fmt.Errorf("seal memfd for journald: %w", err)
	}

	_, _, err = c.conn.WriteMsgUnix(nil, unix.UnixRights(int(f.Fd())), c.addr)
	if err != nil {
		return fmt.Errorf("pass memfd to journald: %w", err)
	}

	return nil
}
