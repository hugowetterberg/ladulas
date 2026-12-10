//go:build !linux

package treefs

import (
	"errors"

	"golang.org/x/sys/unix"
)

// errUnsupported marks what has no implementation off Linux yet: macOS
// needs renamex_np(RENAME_SWAP) and its own durability primitive.
var errUnsupported = errors.ErrUnsupported

func statFrom(st *unix.Stat_t) Stat {
	return Stat{
		Mode:    modeFrom(uint32(st.Mode)),
		Size:    st.Size,
		MtimeNS: st.Mtimespec.Nano(),
		CtimeNS: st.Ctimespec.Nano(),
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
