// Package pathsafe validates the paths sync reads from a tree or receives
// from a peer, before any of them reaches the filesystem.
//
// Paths are slash-separated and relative to a project root. A peer sends
// paths, so they are untrusted: all tree I/O also goes through os.Root, and
// these checks are the first line, not the only one.
//
// Rejected are: empty paths and components, "." and "..", absolute paths,
// NUL bytes, invalid UTF-8, and any case or Unicode variant of ".git" other
// than ".git" itself (".GIT/hooks", ".gi\u200ct"), which a case-insensitive
// or normalising filesystem would resolve to the repository directory.
// Project names are single components and may not be one of the names the
// parent folder reserves (.ladulas-sync, .psync, .stfolder, .stversions).
package pathsafe

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// Reasons a path is rejected. Every error returned by this package wraps
// ErrUnsafe and one of the more specific errors.
var (
	ErrUnsafe        = errors.New("unsafe path")
	ErrEmpty         = errors.New("empty path or path component")
	ErrAbsolute      = errors.New("absolute path")
	ErrDotDot        = errors.New("'.' or '..' component")
	ErrNUL           = errors.New("NUL byte")
	ErrInvalidUTF8   = errors.New("invalid UTF-8")
	ErrGitVariant    = errors.New("case or Unicode variant of .git")
	ErrSeparator     = errors.New("separator in project name")
	ErrReserved      = errors.New("reserved name")
	ErrNotRegular    = errors.New("not a regular file, directory or symlink")
	ErrTrailingSlash = errors.New("trailing slash")
)

// StateDir is the per-parent-folder directory ladulas-sync keeps its
// temporary files, conflict losers and trash in. Its presence is also the
// marker that the folder is really there (FolderPresent).
const StateDir = ".ladulas-sync"

// LegacyStateDir is the same directory under the name psync gave it. A
// folder keeps it until `ladulasd sync migrate` renames it to StateDir, and
// until then it is used in StateDir's place (decision BN): a folder has
// one state directory at a time, never a trash in each.
const LegacyStateDir = ".psync"

// ChooseStateDir names a parent folder's state directory, given a way to
// ask whether one of its entries is a directory: StateDir when it is
// there, LegacyStateDir when only that is, and "" when neither is.
func ChooseStateDir(isDir func(name string) bool) string {
	for _, name := range []string{StateDir, LegacyStateDir} {
		if isDir(name) {
			return name
		}
	}

	return ""
}

// FolderStateDir is ChooseStateDir for the parent folder at parent.
func FolderStateDir(parent string) string {
	return ChooseStateDir(func(name string) bool {
		info, err := os.Lstat(filepath.Join(parent, name))

		return err == nil && info.IsDir()
	})
}

// FolderPresent reports whether the parent folder at parent holds its
// state directory, the marker that the folder is really there. An
// unmounted disk leaves an empty mount point, where every project looks
// deleted; a path missing from a folder without the marker says nothing
// about whether it was deleted.
func FolderPresent(parent string) bool {
	return FolderStateDir(parent) != ""
}

// ReservedProjectNames cannot be project names: the state directory under
// both its names, and Syncthing's folder marker and versions directory.
// psync's name stays reserved after the rename: a folder that was never
// migrated still has it, and a machine on an older build still uses it.
var ReservedProjectNames = []string{StateDir, LegacyStateDir, ".stfolder", ".stversions"}

type pathError struct {
	path   string
	reason error
}

func (e *pathError) Error() string {
	return fmt.Sprintf("unsafe path %q: %v", e.path, e.reason)
}

func (e *pathError) Is(target error) bool {
	return target == ErrUnsafe
}

func (e *pathError) Unwrap() error { return e.reason }

func reject(p string, reason error) error {
	return &pathError{path: p, reason: reason}
}

// CheckPath validates a slash-separated path relative to a project root.
func CheckPath(p string) error {
	if p == "" {
		return reject(p, ErrEmpty)
	}

	if strings.HasPrefix(p, "/") {
		return reject(p, ErrAbsolute)
	}

	if strings.HasSuffix(p, "/") {
		return reject(p, ErrTrailingSlash)
	}

	for c := range strings.SplitSeq(p, "/") {
		err := checkComponent(c)
		if err != nil {
			return reject(p, err)
		}
	}

	return nil
}

// CheckName validates a single path component, such as a directory entry
// read from the tree.
func CheckName(name string) error {
	if strings.Contains(name, "/") {
		return reject(name, ErrSeparator)
	}

	err := checkComponent(name)
	if err != nil {
		return reject(name, err)
	}

	return nil
}

func checkComponent(c string) error {
	switch {
	case c == "":
		return ErrEmpty
	case c == "." || c == "..":
		return ErrDotDot
	case strings.IndexByte(c, 0) >= 0:
		return ErrNUL
	case !utf8.ValidString(c):
		return ErrInvalidUTF8
	case c != ".git" && IsGitVariant(c):
		return ErrGitVariant
	}

	return nil
}

// CheckProjectName validates the name of a project, an immediate child of
// a parent folder.
func CheckProjectName(name string) error {
	if strings.Contains(name, "/") {
		return reject(name, ErrSeparator)
	}

	err := checkComponent(name)
	if err != nil {
		return reject(name, err)
	}

	// The reserved names are refused in every case and normalisation
	// variant too, so that a macOS peer cannot be handed a project that
	// lands on its state directory.
	key := FoldKey(name)
	for _, r := range ReservedProjectNames {
		if key == FoldKey(r) {
			return reject(name, ErrReserved)
		}
	}

	return nil
}

// CheckMode accepts the file types that are synced: regular files, directories
// and symlinks. Sockets, FIFOs and devices are refused.
func CheckMode(p string, mode fs.FileMode) error {
	t := mode.Type()
	if t == 0 || t == fs.ModeDir || t == fs.ModeSymlink {
		return nil
	}

	return reject(p, ErrNotRegular)
}

// IsGitVariant reports whether a path component would name the .git
// directory on a case-insensitive or normalising filesystem: it folds to
// ".git" once case is folded, the name is normalised, and the code points
// HFS+ ignores are removed. ".git" itself is a variant of itself.
func IsGitVariant(c string) bool {
	return FoldKey(stripIgnorable(c)) == ".git"
}

// FoldKey is the key under which two paths collide on a case-insensitive,
// normalisation-insensitive filesystem such as macOS's: the path in NFD,
// case-folded, then composed to NFC. The index stores it next to every
// path, so that such collisions can be found and refused by a peer that
// would lose one of them.
func FoldKey(p string) string {
	return norm.NFC.String(cases.Fold().String(norm.NFD.String(p)))
}

// stripIgnorable removes the code points that HFS+ ignores in file names,
// the same list git uses to catch ".git" spelt with invisible characters.
func stripIgnorable(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 0x200c && r <= 0x200f, // ZWNJ, ZWJ, LRM, RLM
			r >= 0x202a && r <= 0x202e, // directional embeddings
			r >= 0x206a && r <= 0x206f, // deprecated format characters
			r == 0xfeff:                // zero-width no-break space
			return -1
		}

		return r
	}, s)
}
