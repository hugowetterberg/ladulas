// Package watchtest wraps a real watcher so that tests can provoke what a
// machine rarely does on demand: running out of inotify watches, and the
// event queue overflowing.
package watchtest

import (
	"fmt"
	"sync"
	"syscall"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/watch"
)

// Faulty is a watcher that passes everything through to a real one, but
// can refuse watches past a limit and inject errors.
type Faulty struct {
	inner  watch.Watcher
	events chan watch.Event
	errs   chan error
	done   chan struct{}

	mu      sync.Mutex
	limit   int
	drop    bool
	watched map[string]bool
	once    sync.Once
	// last is when an event last came through.
	last time.Time
}

// SinceLast is how long ago an event last came through, so that a test can
// wait for a backend that delivers late — FSEvents batches, and under load
// holds events back — to have said everything it is going to.
func (f *Faulty) SinceLast() time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.last.IsZero() {
		return time.Duration(1<<63 - 1)
	}

	return time.Since(f.last)
}

// New wraps inner. With no limit set, Add passes straight through.
func New(inner watch.Watcher) *Faulty {
	f := Faulty{
		inner:   inner,
		events:  make(chan watch.Event),
		errs:    make(chan error),
		done:    make(chan struct{}),
		limit:   -1,
		watched: make(map[string]bool),
	}

	go func() {
		defer close(f.errs)

		for err := range inner.Errors() {
			select {
			case f.errs <- err:
			case <-f.done:
				return
			}
		}
	}()

	go func() {
		defer close(f.events)

		for ev := range inner.Events() {
			f.mu.Lock()
			drop := f.drop
			f.mu.Unlock()

			if drop {
				continue
			}

			f.mu.Lock()
			f.last = time.Now()
			f.mu.Unlock()

			select {
			case f.events <- ev:
			case <-f.done:
				return
			}
		}
	}()

	return &f
}

// Drop makes the wrapper discard events while on, as a kernel queue
// overflow does. Turning it off does not report the loss; Inject
// watch.ErrOverflow for that.
func (f *Faulty) Drop(on bool) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.drop = on
}

// SetLimit makes Add fail as inotify does with ENOSPC once n directories
// are watched through this wrapper. A negative n removes the limit.
func (f *Faulty) SetLimit(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.limit = n
}

// Watched is how many directories are watched through this wrapper.
func (f *Faulty) Watched() int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return len(f.watched)
}

// IsWatched reports whether dir is watched through this wrapper.
func (f *Faulty) IsWatched(dir string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.watched[dir]
}

// Inject delivers err on Errors, as if the backend had reported it;
// watch.ErrOverflow simulates a queue overflow.
func (f *Faulty) Inject(err error) {
	select {
	case f.errs <- err:
	case <-f.done:
	}
}

func (f *Faulty) Add(dir string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if !f.watched[dir] && f.limit >= 0 && len(f.watched) >= f.limit {
		return fmt.Errorf("%w: %s: %w", watch.ErrLimit, dir, syscall.ENOSPC)
	}

	err := f.inner.Add(dir)
	if err != nil {
		return err //nolint:wrapcheck // Faulty passes the wrapped watcher's errors on as they are.
	}

	f.watched[dir] = true

	return nil
}

func (f *Faulty) Remove(dir string) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	delete(f.watched, dir)

	return f.inner.Remove(dir) //nolint:wrapcheck // Faulty passes the wrapped watcher's errors on as they are.
}

func (f *Faulty) Events() <-chan watch.Event { return f.events }
func (f *Faulty) Errors() <-chan error       { return f.errs }

func (f *Faulty) Close() error {
	f.once.Do(func() { close(f.done) })

	return f.inner.Close() //nolint:wrapcheck // Faulty passes the wrapped watcher's errors on as they are.
}
