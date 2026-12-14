package activity

import (
	"io/fs"
	"os"
	"syscall"
)

// echoStat is what echo suppression compares; see stat_linux.go.
type echoStat struct {
	exists  bool
	size    int64
	mtimeNS int64
	ctimeNS int64
	inode   uint64
	mode    fs.FileMode
}

func lstatEcho(abs string) echoStat {
	info, err := os.Lstat(abs)
	if err != nil {
		return echoStat{}
	}

	st := echoStat{
		exists:  true,
		size:    info.Size(),
		mtimeNS: info.ModTime().UnixNano(),
		mode:    info.Mode(),
	}

	if sys, ok := info.Sys().(*syscall.Stat_t); ok {
		st.ctimeNS = sys.Ctimespec.Nano()
		st.inode = sys.Ino
	}

	return st
}
