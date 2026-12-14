package treefs

import (
	"os"

	"golang.org/x/sys/unix"
)

func statFrom(st *unix.Stat_t) Stat {
	return Stat{
		Mode:    modeFrom(st.Mode),
		Size:    st.Size,
		MtimeNS: st.Mtim.Nano(),
		CtimeNS: st.Ctim.Nano(),
		Inode:   st.Ino,
		Dev:     st.Dev,
	}
}

func renameat2(from *Dir, fromName string, to *Dir, toName string, flags uint) error {
	err := unix.Renameat2(from.fd(), fromName, to.fd(), toName, flags)
	if err != nil {
		return &os.LinkError{
			Op: "rename", Old: from.f.Name() + "/" + fromName,
			New: to.f.Name() + "/" + toName, Err: err,
		}
	}

	return nil
}

// Exchange atomically swaps two entries, so that neither path is ever
// missing. Both must exist.
func Exchange(a *Dir, aName string, b *Dir, bName string) error {
	return renameat2(a, aName, b, bName, unix.RENAME_EXCHANGE)
}

// RenameNoReplace moves an entry, failing with fs.ErrExist if the
// destination exists.
func RenameNoReplace(from *Dir, fromName string, to *Dir, toName string) error {
	return renameat2(from, fromName, to, toName, unix.RENAME_NOREPLACE)
}

// Syncfs flushes the filesystem holding the directory: every dirty page
// and all metadata on it, other programs' included.
func (d *Dir) Syncfs() error {
	return d.pathErr("syncfs", ".", unix.Syncfs(d.fd()))
}

// SyncFile does nothing on Linux: the batch's syncfs(2) writes every dirty
// page on the filesystem, so a file needs nothing of its own first.
func SyncFile(_ *os.File) error {
	return nil
}

// SetMtime sets an entry's modification time, without following a
// symlink.
func (d *Dir) SetMtime(name string, mtimeNS int64) error {
	return setMtimeOmitAtime(d, name, mtimeNS)
}
