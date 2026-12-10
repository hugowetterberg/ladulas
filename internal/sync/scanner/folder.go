package scanner

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
)

// ErrFolderNotPrepared is returned when a parent folder has no .psync
// directory. Scanning such a folder could be scanning an unmounted disk or a
// moved tree, and would turn every indexed path into a tombstone, so the scan
// is refused instead.
var ErrFolderNotPrepared = errors.New("parent folder has no .psync directory")

// clockFile is touched at the start of every project scan, so that the
// racy-timestamp rule compares file mtimes against a timestamp taken from the
// filesystem's own clock rather than the wall clock.
const clockFile = "clock"

// PrepareFolder creates a parent folder's .psync directory, mode 0700, or
// tightens the mode of an existing one. It holds temporary files, conflict
// losers and the trash, deleted secrets included. The directory is also the
// marker that tells a scan the folder is really there.
func PrepareFolder(parent string) error {
	dir := filepath.Join(parent, pathsafe.PsyncDir)

	err := os.Mkdir(dir, 0o700) //nolint:gosec // parent is a folder the user configured, not untrusted input
	if err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("create %s: %w", dir, err)
	}

	info, err := os.Lstat(dir) //nolint:gosec // parent is a folder the user configured, not untrusted input
	if err != nil {
		return fmt.Errorf("inspect %s: %w", dir, err)
	}

	if !info.IsDir() {
		return fmt.Errorf("%s exists and is not a directory", dir)
	}

	if info.Mode().Perm() != 0o700 {
		err := os.Chmod(dir, 0o700) //nolint:gosec // parent is a folder the user configured, not untrusted input
		if err != nil {
			return fmt.Errorf("restrict %s: %w", dir, err)
		}
	}

	return nil
}

func checkPrepared(parent *os.Root) error {
	info, err := parent.Lstat(pathsafe.PsyncDir)
	if errors.Is(err, fs.ErrNotExist) {
		return ErrFolderNotPrepared
	}

	if err != nil {
		return fmt.Errorf("inspect .psync: %w", err)
	}

	if !info.IsDir() {
		return fmt.Errorf("%w: .psync is not a directory", ErrFolderNotPrepared)
	}

	return nil
}

// fsClock returns the current time as the filesystem holding the parent
// folder sees it: the mtime of a file just written in .psync. Filesystems
// stamp files from a coarse clock that can lag the wall clock by a tick, so
// a wall-clock timestamp could fall after the mtime of a write it preceded.
// It falls back to the wall clock if the file cannot be written.
func fsClock(parent *os.Root) time.Time {
	name := pathsafe.PsyncDir + "/" + clockFile

	// Writing data, rather than only truncating, is what reliably moves
	// the mtime.
	err := parent.WriteFile(name,
		[]byte(time.Now().UTC().Format(time.RFC3339Nano)+"\n"), 0o600)
	if err == nil {
		info, err := parent.Lstat(name)
		if err == nil {
			return info.ModTime()
		}
	}

	return time.Now()
}
