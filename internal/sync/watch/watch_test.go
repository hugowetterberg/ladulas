package watch_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/watch"
)

func TestEvents(t *testing.T) {
	w, err := watch.New()
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = w.Close() }()

	dir := t.TempDir()

	err = w.Add(dir)
	if err != nil {
		t.Fatal(err)
	}

	// An FSEvents stream registers with fseventsd asynchronously, so a write
	// made the instant Add returns can come before the stream sees anything.
	// Activity watches a directory first and scans it after, which covers
	// the gap; this test only wants to see an event delivered.
	if runtime.GOOS == "darwin" {
		time.Sleep(200 * time.Millisecond)
	}

	err = os.WriteFile(filepath.Join(dir, "f"), []byte("x"), 0o644)
	if err != nil {
		t.Fatal(err)
	}

	select {
	case ev := <-w.Events():
		if ev.Path != filepath.Join(dir, "f") || !ev.Op.Has(watch.Create) {
			t.Errorf("event %s %s", ev.Path, ev.Op)
		}
	case err := <-w.Errors():
		t.Fatal(err)
	case <-time.After(30 * time.Second):
		// Long, because fseventsd works through a backlog first: right after
		// TestOverflow has written its tens of thousands of files, it holds
		// new events back for seconds.
		t.Fatal("no event")
	}

	// Removing twice, or something never watched, is not an error.
	for range 2 {
		err = w.Remove(dir)
		if err != nil {
			t.Errorf("remove: %v", err)
		}
	}
}

// A real overflow of the kernel's event queue is reported as ErrOverflow.
func TestOverflow(t *testing.T) {
	if testing.Short() {
		t.Skip("creates tens of thousands of files")
	}

	queued := 16384

	b, err := os.ReadFile("/proc/sys/fs/inotify/max_queued_events")
	if err == nil {
		_, _ = fmt.Sscan(string(b), &queued)
	}

	if queued > 100000 {
		t.Skipf("max_queued_events is %d", queued)
	}

	w, err := watch.New()
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = w.Close() }()

	dir := t.TempDir()

	err = w.Add(dir)
	if err != nil {
		t.Fatal(err)
	}

	// Nobody reads while the events pile up: past the kernel queue and
	// the watcher's own buffer.
	for i := range queued + watch.EventBuffer + 1000 {
		f, err := os.Create(filepath.Join(dir, fmt.Sprint(i)))
		if err != nil {
			t.Fatal(err)
		}

		_ = f.Close()
	}

	timeout := time.After(30 * time.Second)

	for {
		select {
		case <-w.Events():
		case err := <-w.Errors():
			if errors.Is(err, watch.ErrOverflow) {
				return
			}

			t.Fatalf("error %v, want ErrOverflow", err)
		case <-timeout:
			t.Fatal("no overflow reported")
		}
	}
}
