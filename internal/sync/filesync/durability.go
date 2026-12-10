package filesync

import (
	"context"
	"sync"

	"github.com/hugowetterberg/ladulas/internal/sync/treefs"
)

// Durability makes what has been written to a filesystem survive a power
// loss. It is an interface because the primitive differs per platform:
// Linux has syncfs(2), macOS needs something else.
type Durability interface {
	// SyncFilesystem flushes the filesystem that holds dir. When it
	// returns, every write to that filesystem that completed before the
	// call is on disk.
	SyncFilesystem(dir *treefs.Dir) error
}

// Syncfs is the Linux durability primitive: one syncfs(2) per call, which
// flushes everything on the filesystem, other programs' dirty data
// included.
type Syncfs struct{}

// SyncFilesystem implements Durability.
func (Syncfs) SyncFilesystem(dir *treefs.Dir) error {
	return dir.Syncfs() //nolint:wrapcheck // a path error already
}

// durabilityQueue batches flushes: callers that ask for the same
// filesystem while a flush of it is running share the next one, so that
// many batches of applied files cost one syncfs rather than one each.
type durabilityQueue struct {
	d Durability

	mu sync.Mutex
	fs map[uint64]*fsQueue
	// wg counts the goroutines that are flushing.
	wg sync.WaitGroup
}

type fsQueue struct {
	// dir is the queue's own handle on the filesystem, so that a flush
	// never depends on a caller keeping its directory open.
	dir *treefs.Dir

	mu sync.Mutex
	// running is the flush in progress; next is the one that starts
	// when it is done, which is the first whose start is certain to
	// come after a write that has just completed.
	running *flush
	next    *flush
}

type flush struct {
	done chan struct{}
	err  error
}

func newDurabilityQueue(d Durability) *durabilityQueue {
	return &durabilityQueue{d: d, fs: make(map[uint64]*fsQueue)}
}

// Sync returns once a flush of dir's filesystem that started after the
// call has completed. dev identifies the filesystem.
func (q *durabilityQueue) Sync(ctx context.Context, dev uint64, dir *treefs.Dir) error {
	q.mu.Lock()

	fq := q.fs[dev]
	if fq == nil {
		own, err := dir.OpenDir("", false)
		if err != nil {
			q.mu.Unlock()

			return err //nolint:wrapcheck // a path error already
		}

		fq = &fsQueue{dir: own}
		q.fs[dev] = fq
	}

	q.mu.Unlock()

	fq.mu.Lock()

	var wait *flush

	switch {
	case fq.running == nil:
		wait = &flush{done: make(chan struct{})}
		fq.running = wait

		q.wg.Go(func() { q.run(fq, wait) })
	case fq.next != nil:
		wait = fq.next
	default:
		wait = &flush{done: make(chan struct{})}
		fq.next = wait
	}

	fq.mu.Unlock()

	select {
	case <-wait.done:
		return wait.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// run performs f, then the flush that queued up behind it, if any.
func (q *durabilityQueue) run(fq *fsQueue, f *flush) {
	for f != nil {
		f.err = q.d.SyncFilesystem(fq.dir)
		close(f.done)

		fq.mu.Lock()
		f = fq.next
		fq.running = f
		fq.next = nil
		fq.mu.Unlock()
	}
}

// Close waits for the flushes in progress and releases the queue's
// directory handles. Nothing may call Sync any more.
func (q *durabilityQueue) Close() {
	q.wg.Wait()

	q.mu.Lock()
	defer q.mu.Unlock()

	for dev, fq := range q.fs {
		_ = fq.dir.Close()

		delete(q.fs, dev)
	}
}
