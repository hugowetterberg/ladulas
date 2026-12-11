package filesync_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// TestTransferLog: what file sync moves is recorded on both sides, by
// direction, with the bytes that crossed the wire: a change to a large
// file counts the chunks that changed, not the file.
func TestTransferLog(t *testing.T) {
	a := startPeer(t, "a", chunked)
	b := startPeer(t, "b", chunked)

	const size = 3 << 20

	data := randomBytes(7, size)
	a.write("proj/big.bin", string(data))
	a.write("proj/small.txt", "small")

	pairAll(t, a, b)
	converge(t, a, b)

	activity := func(p *peer, dir localv1.ActivityDirection) (bytes, files int64) {
		res, err := p.Client.Status.GetSyncActivity(t.Context(), &localv1.GetSyncActivityRequest{
			Window: localv1.ActivityWindow_ACTIVITY_WINDOW_HOUR, Direction: dir,
		})
		must(t, err)

		if n := len(res.GetIntervals()); n != 12 || res.GetStepSeconds() != 300 {
			t.Fatalf("%d intervals of %d s", n, res.GetStepSeconds())
		}

		for _, in := range res.GetIntervals() {
			for _, pa := range in.GetProjects() {
				if pa.GetProject() != "proj" {
					t.Errorf("activity in project %q", pa.GetProject())
				}

				bytes += pa.GetBytes()
				files += pa.GetFiles()
			}
		}

		return bytes, files
	}

	in, out := localv1.ActivityDirection_ACTIVITY_DIRECTION_INCOMING, localv1.ActivityDirection_ACTIVITY_DIRECTION_OUTGOING

	// Recorded every couple of seconds.
	eventually(t, "both sides recorded the first sync", func() bool {
		got, _ := activity(b, in)
		sent, _ := activity(a, out)

		return got >= size && sent >= size
	})

	if got, files := activity(b, in); got != size+5 || files != 2 {
		t.Errorf("b received %d bytes in %d files, want %d in 2", got, files, size+5)
	}

	if got, _ := activity(b, out); got != 0 {
		t.Errorf("b sent %d bytes", got)
	}

	if got, _ := activity(a, in); got != 0 {
		t.Errorf("a received %d bytes", got)
	}

	// A small change in the middle of the large file moves a few chunks.
	before, _ := activity(b, in)

	changed := append([]byte{}, data...)
	copy(changed[size/2:], "a change in the middle of the file")
	a.write("proj/big.bin", string(changed))
	a.scan()
	converge(t, a, b)

	var delta int64

	eventually(t, "b recorded the change", func() bool {
		after, _ := activity(b, in)
		delta = after - before

		return delta > 0
	})

	if delta > size/8 {
		t.Errorf("the change moved %d bytes of a %d byte file", delta, size)
	}

	reconcile := func(p *peer, dir localv1.ActivityDirection) *localv1.ReconcileTime {
		res, err := p.Client.Status.GetSyncActivity(t.Context(), &localv1.GetSyncActivityRequest{Direction: dir})
		must(t, err)

		if n := len(res.GetReconcile().GetMinuteMs()); n != 60 {
			t.Fatalf("%d minutes in the sparkline", n)
		}

		return res.GetReconcile()
	}

	// a, which made the change, times how long it took to reach b, and
	// tells b, which keeps it as incoming. The sample is in this minute's
	// bar, or the last one's if the minute turned since.
	recent := func(rt *localv1.ReconcileTime) bool {
		m := rt.GetMinuteMs()

		return m[59] >= 0 || m[58] >= 0
	}

	eventually(t, "a has an outgoing time to reconcile", func() bool {
		rt := reconcile(a, out)

		return rt.GetSamples() > 0 && recent(rt) && rt.GetLast() != nil
	})

	eventually(t, "b has an incoming time to reconcile", func() bool {
		rt := reconcile(b, in)

		return rt.GetSamples() > 0 && recent(rt)
	})

	if rt := reconcile(a, in); rt.GetSamples() != 0 {
		t.Errorf("a has incoming samples: %v", rt)
	}

	if rt := reconcile(b, out); rt.GetSamples() != 0 {
		t.Errorf("b has outgoing samples: %v", rt)
	}

	// Both ways is the two together, weighted by the changes.
	if got, want := reconcile(b, localv1.ActivityDirection_ACTIVITY_DIRECTION_UNSPECIFIED).GetSamples(),
		reconcile(b, in).GetSamples(); got != want {
		t.Errorf("b both ways has %d samples, incoming %d", got, want)
	}

	// Kept in the database: a restart keeps the hour.
	a.restart()

	res, err := a.Client.Status.GetSyncActivity(t.Context(), &localv1.GetSyncActivityRequest{})
	must(t, err)

	if m := res.GetReconcile().GetMinuteMs(); m[59] < 0 && m[58] < 0 {
		t.Errorf("the time to reconcile is gone after a restart: %v", res.GetReconcile())
	}

	if res, err := b.Client.Status.GetSyncActivity(t.Context(), &localv1.GetSyncActivityRequest{
		FolderId: "nope",
	}); err != nil || res.GetReconcile().GetSamples() != 0 {
		t.Errorf("reconcile time of a folder that is not there: %v, %v", res.GetReconcile(), err)
	}

	// The list of what moved, both ways by default.
	list, err := b.Client.Status.ListTransfers(t.Context(), &localv1.ListTransfersRequest{
		From: timestamppb.New(time.Now().Add(-time.Hour)), To: timestamppb.New(time.Now().Add(time.Minute)),
	})
	must(t, err)

	paths := map[string]bool{}

	for _, tr := range list.GetTransfers() {
		if tr.GetSent() || tr.GetPeerId() != a.ID() || tr.GetFolderId() == "" {
			t.Errorf("transfer %v", tr)
		}

		paths[tr.GetPath()] = true
	}

	if !paths["big.bin"] || !paths["small.txt"] || len(paths) != 2 {
		t.Errorf("transfers on b: %v", list.GetTransfers())
	}

	if first := list.GetTransfers()[0]; first.GetPath() != "big.bin" {
		t.Errorf("the most bytes are not first: %v", first)
	}
}

// The time to reconcile counts only the changes that were sent. The
// inside of a repository is synced by git sync, not as files: an
// IndexUpdate's range covers its entries without sending them, and they
// are not counted as changes that reached the peer.
func TestReconcileCountsOnlySentChanges(t *testing.T) {
	a := startPeer(t, "a", filesync.Options{})
	b := startPeer(t, "b", filesync.Options{})

	notGit := func(rel string) bool { return strings.HasPrefix(rel, "proj/.git/") }

	a.write("proj/.git/HEAD", "ref: refs/heads/main\n")
	a.write("proj/readme", "readme")

	pairAll(t, a, b)
	convergeExcept(t, notGit, a, b)

	changes := func(p *peer, dir string) int {
		return p.count(`SELECT coalesce(sum(changes), 0) FROM reconcile_sample WHERE direction = '` + dir + `'`)
	}

	// One change of a's, timed on both sides.
	a.write("proj/readme", "readme 2")
	convergeExcept(t, notGit, a, b)

	eventually(t, "the change is timed", func() bool {
		return changes(a, "out") > 0 && changes(b, "in") > 0
	})

	out, in := changes(a, "out"), changes(b, "in")

	// Changes inside the repository only: nothing is sent.
	a.write("proj/.git/objects/ab/cdef", "object")
	a.write("proj/.git/refs/heads/main", "0123\n")
	a.write("proj/.git/index", "index")
	convergeExcept(t, notGit, a, b)

	if b.exists("proj/.git/objects/ab/cdef") {
		t.Fatal("the object was synced as a file")
	}

	// Samples reach the database within the transfer log's flush
	// interval, two seconds.
	time.Sleep(3 * time.Second)

	if changes(a, "out") != out || changes(b, "in") != in {
		t.Errorf("changes that were never sent were timed: a out %d -> %d, b in %d -> %d",
			out, changes(a, "out"), in, changes(b, "in"))
	}
}

// Many changes acknowledged at once are timed as they waited, not as the
// sum of their index times overflowing: until 2026-12-11 the times were
// summed as nanoseconds since the epoch, six of them overflowed int64,
// and the mean came out at about 97 years. A peer that still says so,
// and a row stored before the fix, must not break the activity query.
func TestReconcileTimesManyChanges(t *testing.T) {
	a := startPeer(t, "a", filesync.Options{})
	b := startPeer(t, "b", filesync.Options{})

	a.write("proj/readme", "readme")
	pairAll(t, a, b)
	converge(t, a, b)

	for i := range 50 {
		a.write(fmt.Sprintf("proj/file%02d", i), fmt.Sprintf("content %d", i))
	}

	a.scan()
	converge(t, a, b)

	timed := func(p *peer, dir string) int {
		return p.count(`SELECT count(*) FROM reconcile_sample WHERE direction = '` + dir + `' AND changes > 5`)
	}

	eventually(t, "the changes are timed on both sides", func() bool {
		return timed(a, "out") > 0 && timed(b, "in") > 0
	})

	for _, p := range []*peer{a, b} {
		if n := p.count(`SELECT count(*) FROM reconcile_sample WHERE latency_ns < 0 OR latency_ns > 3600000000000`); n != 0 {
			t.Errorf("%d samples were timed outside an hour", n)
		}
	}

	// What an older peer stored: the query skips it rather than fail.
	_, err := b.Daemon.DB().ExecContext(t.Context(), `
INSERT INTO reconcile_sample(project, latency_ns, at_ns, direction, peer, changes)
SELECT project, 3074458278031989430, at_ns, 'in', peer, 6 FROM reconcile_sample LIMIT 1`)
	must(t, err)

	res, err := b.Client.Status.GetSyncActivity(t.Context(), &localv1.GetSyncActivityRequest{})
	if err != nil {
		t.Fatalf("the activity query fails on a stored overflow: %v", err)
	}

	if ms := res.GetReconcile().GetCurrentMs(); ms > 3600*1000 {
		t.Errorf("the overflowed sample counted: current %d ms", ms)
	}
}
