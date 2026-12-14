//go:build !linux && !darwin

package treefs

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// errUnsupported marks what has no implementation off Linux and macOS.
var errUnsupported = errors.ErrUnsupported

func statFrom(st *unix.Stat_t) Stat {
	return Stat{
		Mode:    modeFrom(uint32(st.Mode)),
		Size:    st.Size,
		MtimeNS: st.Mtim.Nano(),
		CtimeNS: st.Ctim.Nano(),
		Inode:   st.Ino,
		Dev:     uint64(st.Dev),
	}
}

// Exchange atomically swaps two entries.
func Exchange(_ *Dir, _ string, _ *Dir, _ string) error {
	return errUnsupported
}

// RenameNoReplace moves an entry, failing if the destination exists.
func RenameNoReplace(_ *Dir, _ string, _ *Dir, _ string) error {
	return errUnsupported
}

// Syncfs flushes the filesystem holding the directory.
func (d *Dir) Syncfs() error {
	return errUnsupported
}

// SyncFile does nothing where nothing can be applied anyway.
func SyncFile(_ *os.File) error {
	return nil
}

// SetMtime sets an entry's modification time, without following a
// symlink.
func (d *Dir) SetMtime(name string, mtimeNS int64) error {
	return setMtimeOmitAtime(d, name, mtimeNS)
}
