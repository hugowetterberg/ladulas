//go:build !linux && !darwin

package scanner

import "io/fs"

// statOf extracts the stat fields the cheap scan compares. Outside Linux
// only size and mtime are known for now; the macOS port fills in the rest.
func statOf(info fs.FileInfo) fileStat {
	return fileStat{
		size:    info.Size(),
		mtimeNS: info.ModTime().UnixNano(),
		mode:    info.Mode(),
	}
}

const openFlags = 0
