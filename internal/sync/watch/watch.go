// Package watch is psync's change notification, behind an interface so that
// each platform can bring its own backend.
//
// On Linux the backend is inotify through fsnotify. Watches are per
// directory and not recursive: a Watcher reports what happens to the
// immediate entries of each directory added to it, and to the directory
// itself. Recursion, renames and overflow recovery are the caller's job
// (see internal/activity).
//
// fsnotify has no FSEvents backend; on macOS it uses kqueue, which needs a
// file descriptor per watched file. The macOS watcher is an open problem,
// and New uses fsnotify there only so that the daemon builds.
package watch

import (
	"errors"
	"fmt"
	"syscall"

	"github.com/fsnotify/fsnotify"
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

// EventBuffer is how many events New buffers between the backend and the
// caller. It is in addition to the kernel's own queue, and gives the
// caller slack before the kernel queue overflows.
const EventBuffer = 4096

// New returns the platform's watcher.
func New() (Watcher, error) {
	w, err := fsnotify.NewBufferedWatcher(EventBuffer)
	if err != nil {
		return nil, fmt.Errorf("create watcher: %w", err)
	}

	n := notifyWatcher{
		w:      w,
		events: make(chan Event),
		errors: make(chan error),
	}

	go n.run()

	return &n, nil
}

type notifyWatcher struct {
	w      *fsnotify.Watcher
	events chan Event
	errors chan error
}

func (n *notifyWatcher) run() {
	defer close(n.events)
	defer close(n.errors)

	evs, errs := n.w.Events, n.w.Errors

	for evs != nil || errs != nil {
		select {
		case ev, ok := <-evs:
			if !ok {
				evs = nil

				continue
			}

			op := convertOp(ev.Op)
			if op == 0 {
				continue
			}

			n.events <- Event{Path: ev.Name, Op: op}
		case err, ok := <-errs:
			if !ok {
				errs = nil

				continue
			}

			if errors.Is(err, fsnotify.ErrEventOverflow) {
				err = ErrOverflow
			}

			n.errors <- err
		}
	}
}

func convertOp(o fsnotify.Op) Op {
	var op Op

	if o.Has(fsnotify.Create) {
		op |= Create
	}

	if o.Has(fsnotify.Write) {
		op |= Write
	}

	if o.Has(fsnotify.Remove) {
		op |= Remove
	}

	if o.Has(fsnotify.Rename) {
		op |= Rename
	}

	if o.Has(fsnotify.Chmod) {
		op |= Chmod
	}

	return op
}

func (n *notifyWatcher) Add(dir string) error {
	err := n.w.Add(dir)
	if errors.Is(err, syscall.ENOSPC) {
		return fmt.Errorf("%w: %s: %w", ErrLimit, dir, err)
	}

	if err != nil {
		return fmt.Errorf("watch %s: %w", dir, err)
	}

	return nil
}

func (n *notifyWatcher) Remove(dir string) error {
	err := n.w.Remove(dir)
	if errors.Is(err, fsnotify.ErrNonExistentWatch) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("stop watching %s: %w", dir, err)
	}

	return nil
}

func (n *notifyWatcher) Events() <-chan Event { return n.events }
func (n *notifyWatcher) Errors() <-chan error { return n.errors }

// Close closes the backend. The channels close once run has drained it;
// a caller that stops reading before then must not block Close, so the
// remaining events are discarded.
func (n *notifyWatcher) Close() error {
	err := n.w.Close()

	go func() {
		for range n.events {
		}
	}()

	go func() {
		for range n.errors {
		}
	}()

	if err != nil {
		return fmt.Errorf("close watcher: %w", err)
	}

	return nil
}
