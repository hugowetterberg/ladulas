package scanner

import (
	"io/fs"
	"syscall"
)

// statOf extracts the stat fields the cheap scan compares.
func statOf(info fs.FileInfo) fileStat {
	st := fileStat{
		size:    info.Size(),
		mtimeNS: info.ModTime().UnixNano(),
		mode:    info.Mode(),
	}

	if sys, ok := info.Sys().(*syscall.Stat_t); ok {
		st.ctimeNS = sys.Ctim.Nano()
		st.inode = sys.Ino
		st.dev = sys.Dev
	}

	return st
}

// openFlags opens a file for hashing without following a symlink swapped in
// after the Lstat, and without blocking on a FIFO swapped in the same way.
const openFlags = syscall.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK
