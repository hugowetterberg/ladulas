//go:build !linux && !darwin

package activity

import (
	"io/fs"
	"os"
)

// echoStat is what echo suppression compares; see stat_linux.go. Without
// ctime and inode it is weaker here.
type echoStat struct {
	exists  bool
	size    int64
	mtimeNS int64
	mode    fs.FileMode
}

func lstatEcho(abs string) echoStat {
	info, err := os.Lstat(abs)
	if err != nil {
		return echoStat{}
	}

	return echoStat{
		exists:  true,
		size:    info.Size(),
		mtimeNS: info.ModTime().UnixNano(),
		mode:    info.Mode(),
	}
}
