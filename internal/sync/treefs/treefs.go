// Package treefs does file operations relative to open directories, never
// following a symlink, for the code that writes a peer's files into a tree.
//
// os.Root keeps a path inside its root, but it follows symlinks that stay
// inside, and it has no rename with flags. Applying a file needs
// renameat2(RENAME_EXCHANGE), so this package works on directory file
// descriptors: a directory is reached one component at a time with
// O_NOFOLLOW, and every operation names a single entry of an open
// directory.
package treefs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// ErrNotDir is returned when a component of a path is not a directory, a
// symlink included.
var ErrNotDir = errors.New("not a directory")

// Stat is the part of a stat ladulas-sync records.
type Stat struct {
	Mode    fs.FileMode
	Size    int64
	MtimeNS int64
	CtimeNS int64
	Inode   uint64
	Dev     uint64
}

// IsDir reports whether the entry is a directory.
func (s Stat) IsDir() bool { return s.Mode.IsDir() }

// Dir is an open directory.
type Dir struct {
	f *os.File
}

const dirFlags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC

// Open opens a directory by its path, following symlinks: it is how a
// parent folder, whose path the user chose, is opened.
func Open(path string) (*Dir, error) {
	fd, err := retry(func() (int, error) { return unix.Open(path, dirFlags, 0) })
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}

	return &Dir{f: os.NewFile(uintptr(fd), path)}, nil
}

func retry(fn func() (int, error)) (int, error) {
	for {
		fd, err := fn()
		if !errors.Is(err, unix.EINTR) {
			return fd, err
		}
	}
}

// Close closes the directory.
func (d *Dir) Close() error {
	err := d.f.Close()
	if err != nil {
		return fmt.Errorf("close directory %s: %w", d.f.Name(), err)
	}

	return nil
}

// Name is the path the directory was opened with, for messages.
func (d *Dir) Name() string { return d.f.Name() }

func (d *Dir) fd() int { return int(d.f.Fd()) }

func (d *Dir) pathErr(op, name string, err error) error {
	if err == nil {
		return nil
	}

	return &fs.PathError{Op: op, Path: d.f.Name() + "/" + name, Err: err}
}

// OpenDir opens the directory at the slash-separated rel, "" being d
// itself. No component may be a symlink. With create, missing directories
// are made, mode 0755. The caller closes the result.
func (d *Dir) OpenDir(rel string, create bool) (*Dir, error) {
	cur, err := d.openAt(".")
	if err != nil {
		return nil, err
	}

	if rel == "" {
		return cur, nil
	}

	for name := range strings.SplitSeq(rel, "/") {
		if create {
			err := unix.Mkdirat(cur.fd(), name, 0o755)
			if err != nil && !errors.Is(err, unix.EEXIST) {
				_ = cur.Close()

				return nil, cur.pathErr("mkdir", name, err)
			}
		}

		next, err := cur.openAt(name)
		_ = cur.Close()

		if err != nil {
			return nil, err
		}

		cur = next
	}

	return cur, nil
}

func (d *Dir) openAt(name string) (*Dir, error) {
	fd, err := retry(func() (int, error) {
		return unix.Openat(d.fd(), name, dirFlags|unix.O_NOFOLLOW, 0)
	})
	if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
		return nil, d.pathErr("open", name, ErrNotDir)
	}

	if err != nil {
		return nil, d.pathErr("open", name, err)
	}

	return &Dir{f: os.NewFile(uintptr(fd), d.f.Name()+"/"+name)}, nil
}

// Lstat stats an entry of the directory without following a symlink.
func (d *Dir) Lstat(name string) (Stat, error) {
	var st unix.Stat_t

	err := unix.Fstatat(d.fd(), name, &st, unix.AT_SYMLINK_NOFOLLOW)
	if err != nil {
		return Stat{}, d.pathErr("lstat", name, err)
	}

	return statFrom(&st), nil
}

// FileStat stats an open file.
func FileStat(f *os.File) (Stat, error) {
	var st unix.Stat_t

	err := unix.Fstat(int(f.Fd()), &st)
	if err != nil {
		return Stat{}, &fs.PathError{Op: "fstat", Path: f.Name(), Err: err}
	}

	return statFrom(&st), nil
}

func modeFrom(m uint32) fs.FileMode {
	mode := fs.FileMode(m & 0o777)

	switch m & unix.S_IFMT {
	case unix.S_IFDIR:
		mode |= fs.ModeDir
	case unix.S_IFLNK:
		mode |= fs.ModeSymlink
	case unix.S_IFREG:
	case unix.S_IFIFO:
		mode |= fs.ModeNamedPipe
	case unix.S_IFSOCK:
		mode |= fs.ModeSocket
	case unix.S_IFCHR:
		mode |= fs.ModeDevice | fs.ModeCharDevice
	case unix.S_IFBLK:
		mode |= fs.ModeDevice
	default:
		mode |= fs.ModeIrregular
	}

	return mode
}

// Mkdir makes a directory.
func (d *Dir) Mkdir(name string, perm fs.FileMode) error {
	return d.pathErr("mkdir", name, unix.Mkdirat(d.fd(), name, uint32(perm.Perm())))
}

// Create makes a new file for writing; it fails if the name exists.
func (d *Dir) Create(name string, perm fs.FileMode) (*os.File, error) {
	return d.open(name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, perm)
}

// OpenFile opens a file for reading. It does not follow a symlink, and
// does not block on a FIFO.
func (d *Dir) OpenFile(name string) (*os.File, error) {
	return d.open(name, unix.O_RDONLY|unix.O_NONBLOCK, 0)
}

// OpenReadWrite opens a file for reading and writing, creating it if it
// does not exist.
func (d *Dir) OpenReadWrite(name string, perm fs.FileMode) (*os.File, error) {
	return d.open(name, unix.O_RDWR|unix.O_CREAT, perm)
}

func (d *Dir) open(name string, flags int, perm fs.FileMode) (*os.File, error) {
	fd, err := retry(func() (int, error) {
		return unix.Openat(d.fd(), name,
			flags|unix.O_NOFOLLOW|unix.O_CLOEXEC, uint32(perm.Perm()))
	})
	if err != nil {
		return nil, d.pathErr("open", name, err)
	}

	return os.NewFile(uintptr(fd), d.f.Name()+"/"+name), nil
}

// Symlink makes a symlink.
func (d *Dir) Symlink(target, name string) error {
	return d.pathErr("symlink", name, unix.Symlinkat(target, d.fd(), name))
}

// Readlink reads a symlink's target.
func (d *Dir) Readlink(name string) (string, error) {
	for size := 256; ; size *= 2 {
		buf := make([]byte, size)

		n, err := unix.Readlinkat(d.fd(), name, buf)
		if err != nil {
			return "", d.pathErr("readlink", name, err)
		}

		if n < size {
			return string(buf[:n]), nil
		}
	}
}

// Remove removes a file or symlink.
func (d *Dir) Remove(name string) error {
	return d.pathErr("remove", name, unix.Unlinkat(d.fd(), name, 0))
}

// Rmdir removes an empty directory.
func (d *Dir) Rmdir(name string) error {
	return d.pathErr("rmdir", name, unix.Unlinkat(d.fd(), name, unix.AT_REMOVEDIR))
}

// RemoveAll removes an entry and, for a directory, everything in it. A
// missing entry is not an error.
func (d *Dir) RemoveAll(name string) error {
	err := unix.Unlinkat(d.fd(), name, 0)
	if err == nil || errors.Is(err, unix.ENOENT) {
		return nil
	}

	sub, openErr := d.openAt(name)
	if openErr != nil {
		return d.pathErr("remove", name, err)
	}

	names, readErr := sub.ReadNames()
	if readErr != nil {
		_ = sub.Close()

		return readErr
	}

	var errs []error

	for _, n := range names {
		errs = append(errs, sub.RemoveAll(n))
	}

	_ = sub.Close()

	err = unix.Unlinkat(d.fd(), name, unix.AT_REMOVEDIR)
	if err != nil && !errors.Is(err, unix.ENOENT) {
		errs = append(errs, d.pathErr("rmdir", name, err))
	}

	return errors.Join(errs...)
}

// ReadNames lists the names in the directory.
func (d *Dir) ReadNames() ([]string, error) {
	// A fresh descriptor, so that the read offset of d is left alone.
	fresh, err := d.openAt(".")
	if err != nil {
		return nil, err
	}

	defer func() { _ = fresh.Close() }()

	names, err := fresh.f.Readdirnames(-1)
	if err != nil {
		return nil, fmt.Errorf("read directory %s: %w", d.f.Name(), err)
	}

	return names, nil
}

// SetMtime sets an entry's modification time, without following a
// symlink.
func (d *Dir) SetMtime(name string, mtimeNS int64) error {
	ts := []unix.Timespec{
		{Nsec: unix.UTIME_OMIT},
		unix.NsecToTimespec(mtimeNS),
	}

	return d.pathErr("utimens", name,
		unix.UtimesNanoAt(d.fd(), name, ts, unix.AT_SYMLINK_NOFOLLOW))
}

// Chmod sets the permission bits of a file that is not a symlink.
func (d *Dir) Chmod(name string, perm fs.FileMode) error {
	return d.pathErr("chmod", name, unix.Fchmodat(d.fd(), name, uint32(perm.Perm()), 0))
}

// Rename moves an entry, replacing whatever is at the destination.
func Rename(from *Dir, fromName string, to *Dir, toName string) error {
	err := unix.Renameat(from.fd(), fromName, to.fd(), toName)
	if err != nil {
		return &os.LinkError{
			Op: "rename", Old: from.f.Name() + "/" + fromName,
			New: to.f.Name() + "/" + toName, Err: err,
		}
	}

	return nil
}
