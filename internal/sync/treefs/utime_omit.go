//go:build !darwin

package treefs

import "golang.org/x/sys/unix"

// setMtimeOmitAtime sets the modification time and leaves the access time
// alone with UTIME_OMIT, which darwin lacks (see treefs_darwin.go).
func setMtimeOmitAtime(d *Dir, name string, mtimeNS int64) error {
	ts := []unix.Timespec{
		{Nsec: unix.UTIME_OMIT},
		unix.NsecToTimespec(mtimeNS),
	}

	return d.pathErr("utimens", name,
		unix.UtimesNanoAt(d.fd(), name, ts, unix.AT_SYMLINK_NOFOLLOW))
}
