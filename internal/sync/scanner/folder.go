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

// ErrFolderNotPrepared is returned when a parent folder has no state
// directory (pathsafe.StateDir, or psync's pathsafe.LegacyStateDir).
// Scanning such a folder could be scanning an unmounted disk or a moved
// tree, and would turn every indexed path into a tombstone, so the scan is
// refused instead.
var ErrFolderNotPrepared = errors.New("parent folder has no " + pathsafe.StateDir + " directory")

// clockFile is touched at the start of every project scan, so that the
// racy-timestamp rule compares file mtimes against a timestamp taken from the
// filesystem's own clock rather than the wall clock.
const clockFile = "clock"

// PrepareFolder creates a parent folder's state directory, mode 0700, or
// tightens the mode of the one it has, under either name. It holds
// temporary files, conflict losers and the trash, deleted secrets included.
// The directory is also the marker that tells a scan the folder is really
// there.
func PrepareFolder(parent string) error {
	name := pathsafe.FolderStateDir(parent)
	if name == "" {
		name = pathsafe.StateDir
	}

	dir := filepath.Join(parent, name)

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

// StateDirMove is what MoveLegacyStateDir found in one parent folder.
type StateDirMove int

const (
	// StateDirCurrent: the folder has its state directory under
	// pathsafe.StateDir and no other.
	StateDirCurrent StateDirMove = iota
	// StateDirMoved: psync's directory was renamed to pathsafe.StateDir.
	StateDirMoved
	// StateDirBoth: both names are there. pathsafe.StateDir is used, and
	// what is under psync's name — conflicts and trash an older build
	// kept after the folder was migrated — is left for a person.
	StateDirBoth
	// StateDirAbsent: the folder has neither name, as when its disk is
	// not mounted. Nothing is renamed; a .psync that comes back with the
	// disk is used as it is until the next migrate.
	StateDirAbsent
)

// MoveLegacyStateDir renames a parent folder's state directory from
// psync's name to pathsafe.StateDir (decision BN). It is a rename within
// the folder, so the conflicts and trash in it stay where the database
// expects them relative to the directory. It never merges: where both
// names are there it changes nothing. Run it only with the daemon stopped,
// as `ladulasd sync migrate` does.
func MoveLegacyStateDir(parent string) (StateDirMove, error) {
	isDir := func(name string) (bool, error) {
		info, err := os.Lstat(filepath.Join(parent, name))
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}

		if err != nil {
			return false, fmt.Errorf("inspect %s: %w", name, err)
		}

		return info.IsDir(), nil
	}

	legacy, err := isDir(pathsafe.LegacyStateDir)
	if err != nil {
		return StateDirCurrent, err
	}

	current, err := isDir(pathsafe.StateDir)
	if err != nil {
		return StateDirCurrent, err
	}

	switch {
	case !legacy && !current:
		return StateDirAbsent, nil
	case !legacy:
		return StateDirCurrent, nil
	case current:
		return StateDirBoth, nil
	}

	// A file under the new name would be replaced by the rename and an
	// empty directory too, so the name must be free.
	_, err = os.Lstat(filepath.Join(parent, pathsafe.StateDir))
	if !errors.Is(err, fs.ErrNotExist) {
		return StateDirCurrent, fmt.Errorf("%s is in the way of renaming %s",
			pathsafe.StateDir, pathsafe.LegacyStateDir)
	}

	err = os.Rename(filepath.Join(parent, pathsafe.LegacyStateDir), filepath.Join(parent, pathsafe.StateDir))
	if err != nil {
		return StateDirCurrent, fmt.Errorf("rename %s: %w", pathsafe.LegacyStateDir, err)
	}

	return StateDirMoved, nil
}

// checkPrepared returns the name of the folder's state directory, or
// ErrFolderNotPrepared.
func checkPrepared(parent *os.Root) (string, error) {
	var lerr error

	name := pathsafe.ChooseStateDir(func(name string) bool {
		info, err := parent.Lstat(name)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			lerr = err
		}

		return err == nil && info.IsDir()
	})

	if name != "" {
		return name, nil
	}

	if lerr != nil {
		return "", fmt.Errorf("inspect the state directory: %w", lerr)
	}

	return "", ErrFolderNotPrepared
}

// fsClock returns the current time as the filesystem holding the parent
// folder sees it: the mtime of a file just written in its state directory,
// stateDir. Filesystems stamp files from a coarse clock that can lag the
// wall clock by a tick, so a wall-clock timestamp could fall after the
// mtime of a write it preceded. It falls back to the wall clock if the file
// cannot be written.
func fsClock(parent *os.Root, stateDir string) time.Time {
	name := stateDir + "/" + clockFile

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
