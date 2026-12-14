package treefs

import (
	"os"

	"golang.org/x/sys/unix"
)

func statFrom(st *unix.Stat_t) Stat {
	return Stat{
		Mode:    modeFrom(uint32(st.Mode)),
		Size:    st.Size,
		MtimeNS: st.Mtim.Nano(),
		CtimeNS: st.Ctim.Nano(),
		Inode:   st.Ino,
		Dev:     uint64(uint32(st.Dev)),
	}
}

func renameatx(from *Dir, fromName string, to *Dir, toName string, flags uint32) error {
	err := unix.RenameatxNp(from.fd(), fromName, to.fd(), toName, flags)
	if err != nil {
		return &os.LinkError{
			Op: "rename", Old: from.f.Name() + "/" + fromName,
			New: to.f.Name() + "/" + toName, Err: err,
		}
	}

	return nil
}

// Exchange atomically swaps two entries, so that neither path is ever
// missing. Both must exist. It is renameatx_np(RENAME_SWAP), darwin's
// renameat2(RENAME_EXCHANGE).
func Exchange(a *Dir, aName string, b *Dir, bName string) error {
	return renameatx(a, aName, b, bName, unix.RENAME_SWAP)
}

// RenameNoReplace moves an entry, failing with fs.ErrExist if the
// destination exists: renameatx_np(RENAME_EXCL).
func RenameNoReplace(from *Dir, fromName string, to *Dir, toName string) error {
	return renameatx(from, fromName, to, toName, unix.RENAME_EXCL)
}

// Syncfs is the barrier at the end of a batch. macOS has no syncfs(2), and
// fsync(2) there stops at the drive's cache: F_FULLFSYNC on any descriptor
// of the volume makes the drive flush that cache, which carries every file
// already fsynced to the platter. Files are fsynced one at a time as they
// are finished (SyncFile); this is the one expensive call per batch.
func (d *Dir) Syncfs() error {
	_, err := unix.FcntlInt(uintptr(d.fd()), unix.F_FULLFSYNC, 0)

	return d.pathErr("fcntl(F_FULLFSYNC)", ".", err)
}

// SyncFile writes a finished file's data out of the page cache, ahead of
// the batch's Syncfs. On macOS that barrier flushes only the drive, so every
// file has to have been written to it first.
func SyncFile(f *os.File) error {
	return f.Sync() //nolint:wrapcheck // a path error already
}

// SetMtime sets an entry's modification time, without following a
// symlink. Darwin has no UTIME_OMIT, so the access time is read and written
// back as it was.
func (d *Dir) SetMtime(name string, mtimeNS int64) error {
	var st unix.Stat_t

	err := unix.Fstatat(d.fd(), name, &st, unix.AT_SYMLINK_NOFOLLOW)
	if err != nil {
		return d.pathErr("stat", name, err)
	}

	ts := []unix.Timespec{st.Atim, unix.NsecToTimespec(mtimeNS)}

	return d.pathErr("utimens", name,
		unix.UtimesNanoAt(d.fd(), name, ts, unix.AT_SYMLINK_NOFOLLOW))
}
