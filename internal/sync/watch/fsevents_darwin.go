//go:build darwin && cgo

package watch

import (
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsevents"
)

// EventBuffer is how many events New buffers between the backend and the
// caller.
const EventBuffer = 4096

// Unlimited says the backend has no per-directory watch budget worth
// rationing: an FSEvents stream covers a hierarchy, and a directory added
// below one already streamed costs nothing.
const Unlimited = true

// latency is how long FSEvents gathers events before handing them over.
// The caller settles events itself (activity's Settle), so this only bounds
// how late the first of them is.
const latency = 50 * time.Millisecond

// New returns the platform's watcher: an FSEvents stream over the roots of
// what has been added, filtered back to the directories added.
func New() (Watcher, error) {
	return &fseventsWatcher{
		dirs:   make(map[string]string),
		events: make(chan Event, EventBuffer),
		errors: make(chan error, 16),
		closed: make(chan struct{}),
	}, nil
}

type fseventsWatcher struct {
	mu sync.Mutex
	// dirs maps each added directory's canonical path — what FSEvents
	// reports, /private/tmp for /tmp — to the path it was added as.
	dirs map[string]string
	// roots are the canonical paths the stream covers.
	roots []string
	es    *fsevents.EventStream
	stop  chan struct{}
	// lastID is where a restarted stream resumes, so that nothing between
	// the old stream and the new one is lost.
	lastID uint64

	events chan Event
	errors chan error
	closed chan struct{}
	once   sync.Once
	pumps  sync.WaitGroup
}

func canonical(dir string) string {
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return filepath.Clean(dir)
	}

	return real
}

// Add watches a directory: it is remembered, and the stream is restarted
// only when the directory is outside every root it covers.
func (w *fseventsWatcher) Add(dir string) error {
	dir = filepath.Clean(dir)
	real := canonical(dir)

	w.mu.Lock()
	defer w.mu.Unlock()

	select {
	case <-w.closed:
		return fmt.Errorf("watch %s: the watcher is closed", dir)
	default:
	}

	w.dirs[real] = dir

	for _, root := range w.roots {
		if within(real, root) {
			return nil
		}
	}

	roots := []string{real}

	for _, root := range w.roots {
		if !within(root, real) {
			roots = append(roots, root)
		}
	}

	return w.restart(roots)
}

// Remove stops reporting a directory. The stream keeps its roots: a root
// with nothing added below it only produces events that are filtered out.
func (w *fseventsWatcher) Remove(dir string) error {
	real := canonical(filepath.Clean(dir))

	w.mu.Lock()
	defer w.mu.Unlock()

	delete(w.dirs, real)

	return nil
}

func within(p, root string) bool {
	return p == root || strings.HasPrefix(p, root+"/")
}

// restart replaces the stream with one over roots, resuming from the last
// event the old one delivered. Callers hold the lock.
func (w *fseventsWatcher) restart(roots []string) error {
	if w.es != nil {
		w.es.Stop()
		close(w.stop)

		if w.es.EventID != 0 {
			w.lastID = w.es.EventID
		}
	}

	es := &fsevents.EventStream{
		Paths:   roots,
		Latency: latency,
		Flags:   fsevents.FileEvents | fsevents.NoDefer,
		Events:  make(chan []fsevents.Event, 64),
	}

	// The first stream starts at "now". A restart resumes where the old
	// stream stopped, so that nothing in between is lost; resuming makes
	// FSEvents replay its log from that point first, which is why the first
	// stream does not start from an event ID too — under load the replay
	// held live events back for seconds.
	if w.lastID != 0 {
		es.Resume = true
		es.EventID = w.lastID
	}

	err := es.Start()
	if err != nil {
		return fmt.Errorf("start an FSEvents stream over %v: %w", roots, err)
	}

	stop := make(chan struct{})

	w.es, w.stop, w.roots = es, stop, roots

	w.pumps.Add(1)

	go w.pump(es.Events, stop)

	return nil
}

func (w *fseventsWatcher) pump(in <-chan []fsevents.Event, stop <-chan struct{}) {
	defer w.pumps.Done()

	for {
		select {
		case <-stop:
			return
		case batch, ok := <-in:
			if !ok {
				return
			}

			for _, ev := range batch {
				w.deliver(ev)
			}
		}
	}
}

const dropped = fsevents.MustScanSubDirs | fsevents.UserDropped | fsevents.KernelDropped

func (w *fseventsWatcher) deliver(ev fsevents.Event) {
	if ev.Flags&dropped != 0 {
		w.send(nil, ErrOverflow)

		return
	}

	op := convertFlags(ev.Flags)
	if op == 0 {
		return
	}

	p := "/" + strings.TrimPrefix(ev.Path, "/")

	w.mu.Lock()
	parent, ok := w.dirs[filepath.Dir(p)]
	w.mu.Unlock()

	if !ok {
		return
	}

	w.send(&Event{Path: filepath.Join(parent, filepath.Base(p)), Op: op}, nil)
}

func (w *fseventsWatcher) send(ev *Event, err error) {
	if ev != nil {
		select {
		case w.events <- *ev:
		case <-w.closed:
		}

		return
	}

	select {
	case w.errors <- err:
	case <-w.closed:
	}
}

// convertFlags maps what FSEvents says happened to an item onto the ops the
// caller knows. FSEvents coalesces, so one event can carry several; the
// caller stats the path whatever the ops say.
func convertFlags(f fsevents.EventFlags) Op {
	var op Op

	if f&fsevents.ItemCreated != 0 {
		op |= Create
	}

	if f&fsevents.ItemModified != 0 {
		op |= Write
	}

	if f&fsevents.ItemRemoved != 0 {
		op |= Remove
	}

	if f&fsevents.ItemRenamed != 0 {
		op |= Rename
	}

	if f&(fsevents.ItemInodeMetaMod|fsevents.ItemChangeOwner|fsevents.ItemXattrMod) != 0 {
		op |= Chmod
	}

	return op
}

func (w *fseventsWatcher) Events() <-chan Event { return w.events }
func (w *fseventsWatcher) Errors() <-chan error { return w.errors }

// Close stops the stream and closes both channels.
func (w *fseventsWatcher) Close() error {
	w.once.Do(func() {
		w.mu.Lock()

		close(w.closed)

		if w.es != nil {
			w.es.Stop()
			close(w.stop)
		}

		w.mu.Unlock()

		w.pumps.Wait()

		close(w.events)
		close(w.errors)
	})

	return nil
}
