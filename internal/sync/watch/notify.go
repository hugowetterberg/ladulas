//go:build !(darwin && cgo)

package watch

import (
	"errors"
	"fmt"
	"syscall"

	"github.com/fsnotify/fsnotify"
)

// EventBuffer is how many events New buffers between the backend and the
// caller. It is in addition to the kernel's own queue, and gives the
// caller slack before the kernel queue overflows.
const EventBuffer = 4096

// Unlimited says the backend has no per-directory watch budget worth
// rationing: inotify's is fs.inotify.max_user_watches.
const Unlimited = false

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
