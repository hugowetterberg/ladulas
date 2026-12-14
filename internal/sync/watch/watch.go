// Package watch is sync's change notification, behind an interface so that
// each platform can bring its own backend.
//
// Watches are per directory and not recursive: a Watcher reports what
// happens to the immediate entries of each directory added to it, and to
// the directory itself. Recursion, renames and overflow recovery are the
// caller's job (see internal/activity).
//
// On Linux the backend is inotify through fsnotify (notify.go). On macOS it
// is FSEvents (fsevents_darwin.go): fsnotify there is kqueue, which needs a
// file descriptor per watched *file* and runs out long before a tree of
// projects is watched. FSEvents watches a hierarchy with one stream, so a
// directory added under one already streamed costs nothing, and the events
// are filtered back down to the directories added. It needs cgo; a darwin
// build without it falls back to kqueue, which is only good for a small
// tree.
package watch

import (
	"errors"
)

// Op is a set of things that happened to a path.
type Op uint32

const (
	// Create is a new entry: created, or moved in from elsewhere.
	Create Op = 1 << iota
	// Write is a change of a file's content.
	Write
	// Remove is an entry that was deleted.
	Remove
	// Rename is an entry that was moved away, or a watched directory
	// that was itself moved.
	Rename
	// Chmod is a change of attributes: mode, ownership, timestamps.
	Chmod
)

// Has reports whether o includes every op in other.
func (o Op) Has(other Op) bool {
	return o&other == other
}

func (o Op) String() string {
	names := []string{"create", "write", "remove", "rename", "chmod"}

	var s string

	for i, n := range names {
		if o&(1<<i) != 0 {
			if s != "" {
				s += "|"
			}

			s += n
		}
	}

	if s == "" {
		return "none"
	}

	return s
}

// Event is something that happened to Path, an entry of a watched
// directory or a watched directory itself.
type Event struct {
	Path string
	Op   Op
}

var (
	// ErrOverflow is sent on Errors when events were lost because the
	// queue overflowed. Everything watched has to be rescanned.
	ErrOverflow = errors.New("watch: event queue overflowed")
	// ErrLimit is returned by Add when no more watches can be added:
	// inotify's ENOSPC, the per-user fs.inotify.max_user_watches being
	// used up.
	ErrLimit = errors.New("watch: watch limit reached")
)

// Watcher watches directories.
type Watcher interface {
	// Add watches a directory. Adding one that is already watched is a
	// no-op. A watch limit is reported as ErrLimit.
	Add(dir string) error
	// Remove stops watching a directory. Removing one that is not (or
	// no longer) watched is not an error.
	Remove(dir string) error
	// Events delivers events until the watcher is closed.
	Events() <-chan Event
	// Errors delivers errors, ErrOverflow among them, until the watcher
	// is closed.
	Errors() <-chan error
	// Close stops the watcher and closes both channels.
	Close() error
}
