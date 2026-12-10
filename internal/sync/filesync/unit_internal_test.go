package filesync

import (
	"bytes"
	"context"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	peerv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/peer/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/treefs"
)

func TestVersionCompare(t *testing.T) {
	cases := []struct {
		name string
		a, b Version
		want Ordering
	}{
		{"both empty", Version{}, Version{}, Equal},
		{"same", Version{"a": 1, "b": 2}, Version{"a": 1, "b": 2}, Equal},
		{"ahead on one peer", Version{"a": 2}, Version{"a": 1}, Newer},
		{"behind on one peer", Version{"a": 1}, Version{"a": 2}, Older},
		{"knows another peer", Version{"a": 1, "b": 1}, Version{"a": 1}, Newer},
		{"missing a peer", Version{"a": 1}, Version{"a": 1, "b": 1}, Older},
		{"each has a change", Version{"a": 2, "b": 1}, Version{"a": 1, "b": 2}, Concurrent},
		{"disjoint peers", Version{"a": 1}, Version{"b": 1}, Concurrent},
		{"anything beats nothing", Version{"a": 1}, Version{}, Newer},
	}

	for _, c := range cases {
		if got := c.a.Compare(c.b); got != c.want {
			t.Errorf("%s: %v vs %v = %v, want %v", c.name, c.a, c.b, got, c.want)
		}
	}
}

func TestVersionMergeAndEncode(t *testing.T) {
	a := Version{"a": 3, "b": 1}
	b := Version{"b": 4, "c": 2}

	m := a.Merge(b)

	if m.Compare(a) != Newer || m.Compare(b) != Newer {
		t.Errorf("merge %v does not supersede both", m)
	}

	if !mapsEqual(m, b.Merge(a)) {
		t.Errorf("merge is not symmetric: %v vs %v", m, b.Merge(a))
	}

	if len(a) != 2 || a["b"] != 1 {
		t.Errorf("merge changed its receiver: %v", a)
	}

	bumped := a.With("a", 9)
	if bumped.Compare(a) != Newer || a["a"] != 3 {
		t.Errorf("With: %v from %v", bumped, a)
	}

	back, err := DecodeVersion(m.Encode())
	if err != nil || !mapsEqual(back, m) {
		t.Errorf("round trip of %v = %v, %v", m, back, err)
	}

	if m.Encode() != `{"a":3,"b":4,"c":2}` {
		t.Errorf("encoding is not stable: %s", m.Encode())
	}

	empty, err := DecodeVersion("")
	if err != nil || len(empty) != 0 {
		t.Errorf("empty version = %v, %v", empty, err)
	}

	_, err = DecodeVersion("{not json")
	if err == nil {
		t.Error("a malformed version was accepted")
	}
}

func mapsEqual(a, b Version) bool {
	return a.Compare(b) == Equal
}

// The conflict rule gives the same answer on both machines.
func TestRemoteWinsIsSymmetric(t *testing.T) {
	file := func(mtime int64, by string, hash byte) Entry {
		return Entry{Kind: index.File, MtimeNS: mtime, ModifiedBy: by, Hash: []byte{hash}}
	}

	deleted := Entry{Kind: index.File, Deleted: true, MtimeNS: 999, ModifiedBy: "Z"}
	dir := Entry{Kind: index.Dir, ModifiedBy: "A"}

	cases := []struct {
		name          string
		winner, loser Entry
	}{
		{"newer mtime", file(2, "A", 1), file(1, "B", 2)},
		{"one nanosecond newer", file(1_000_000_001, "A", 1), file(1_000_000_000, "B", 2)},
		{"equal mtime, higher peer ID", file(5, "B", 1), file(5, "A", 2)},
		{"an edit beats a newer delete", file(1, "A", 1), deleted},
		{"a directory beats a newer file", dir, file(100, "B", 1)},
		{"a directory beats a delete", dir, deleted},
		{"same peer and mtime, by content", file(5, "A", 2), file(5, "A", 1)},
	}

	for _, c := range cases {
		if !remoteWins(c.loser, c.winner) {
			t.Errorf("%s: the winner does not win as the remote version", c.name)
		}

		if remoteWins(c.winner, c.loser) {
			t.Errorf("%s: the loser wins as the remote version", c.name)
		}
	}
}

func testData(seed uint64, n int) []byte {
	r := rand.New(rand.NewPCG(seed, 7))
	buf := make([]byte, n)

	for i := range buf {
		buf[i] = byte(r.UintN(256))
	}

	return buf
}

func TestChunkListTilesTheContent(t *testing.T) {
	p := ChunkParams{Min: 1 << 10, Avg: 4 << 10, Max: 16 << 10}
	data := testData(1, 1<<20)

	chunks, sum, err := ChunkList(bytes.NewReader(data), p)
	if err != nil {
		t.Fatal(err)
	}

	whole, _, err := hashFile(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(sum, whole) {
		t.Error("the hash of the chunked content is not the file hash")
	}

	var offset int64

	for i, c := range chunks {
		if c.Offset != offset {
			t.Fatalf("chunk %d starts at %d, want %d", i, c.Offset, offset)
		}

		last := i == len(chunks)-1

		if c.Length > int64(p.Max) || (!last && c.Length < int64(p.Min)) {
			t.Errorf("chunk %d has length %d, outside %d..%d", i, c.Length, p.Min, p.Max)
		}

		if !chunkMatches(data[c.Offset:c.Offset+c.Length], c) {
			t.Errorf("chunk %d does not hash to its hash", i)
		}

		offset += c.Length
	}

	if offset != int64(len(data)) {
		t.Errorf("chunks cover %d of %d bytes", offset, len(data))
	}

	avg := len(data) / len(chunks)
	if avg < p.Avg/3 || avg > p.Avg*3 {
		t.Errorf("average chunk is %d bytes, want about %d", avg, p.Avg)
	}

	again, _, err := ChunkList(bytes.NewReader(data), p)
	if err != nil || len(again) != len(chunks) {
		t.Errorf("chunking is not deterministic: %d vs %d chunks", len(again), len(chunks))
	}
}

// An insertion shifts everything after it, and the chunk boundaries find
// their place again: that is what content-defined chunking is for.
func TestChunksSurviveAnInsertion(t *testing.T) {
	p := ChunkParams{Min: 1 << 10, Avg: 4 << 10, Max: 16 << 10}
	data := testData(2, 1<<20)

	edited := bytes.Join([][]byte{data[:300_000], []byte("something new"), data[300_000:]}, nil)

	before, _, err := ChunkList(bytes.NewReader(data), p)
	if err != nil {
		t.Fatal(err)
	}

	after, _, err := ChunkList(bytes.NewReader(edited), p)
	if err != nil {
		t.Fatal(err)
	}

	known := make(map[string]bool, len(before))
	for _, c := range before {
		known[string(c.Hash)] = true
	}

	var shared int64

	for _, c := range after {
		if known[string(c.Hash)] {
			shared += c.Length
		}
	}

	if shared < int64(len(data))*95/100 {
		t.Errorf("only %d of %d bytes are in chunks the old version has", shared, len(data))
	}
}

func TestChunkEdgeCases(t *testing.T) {
	chunks, _, err := ChunkList(bytes.NewReader(nil), DefaultChunkParams)
	if err != nil || len(chunks) != 0 {
		t.Errorf("empty content = %v, %v", chunks, err)
	}

	chunks, _, err = ChunkList(bytes.NewReader([]byte("tiny")), DefaultChunkParams)
	if err != nil || len(chunks) != 1 || chunks[0].Length != 4 {
		t.Errorf("tiny content = %v, %v", chunks, err)
	}

	_, _, err = ChunkList(bytes.NewReader([]byte("x")), ChunkParams{Min: 10, Avg: 5, Max: 20})
	if err == nil {
		t.Error("invalid parameters were accepted")
	}

	// Content with no boundaries in it is cut at the maximum.
	p := ChunkParams{Min: 1 << 10, Avg: 4 << 10, Max: 16 << 10}

	chunks, _, err = ChunkList(bytes.NewReader(make([]byte, 100<<10)), p)
	if err != nil {
		t.Fatal(err)
	}

	for _, c := range chunks {
		if c.Length > int64(p.Max) {
			t.Errorf("a chunk of zeroes is %d bytes long", c.Length)
		}
	}
}

// slowDurability counts flushes and takes its time over each.
type slowDurability struct {
	calls   atomic.Int64
	started chan struct{}
}

func (d *slowDurability) SyncFilesystem(*treefs.Dir) error {
	d.calls.Add(1)

	select {
	case d.started <- struct{}{}:
	default:
	}

	time.Sleep(20 * time.Millisecond)

	return nil
}

// Callers that ask for a flush while one is running share the next one:
// many batches cost few flushes, and none returns before a flush that
// started after its call.
func TestDurabilityQueueBatches(t *testing.T) {
	dir, err := treefs.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = dir.Close() }()

	d := &slowDurability{started: make(chan struct{}, 1)}
	q := newDurabilityQueue(d)

	defer q.Close()

	first := make(chan error, 1)

	go func() { first <- q.Sync(context.Background(), 1, dir) }()

	<-d.started

	// The first flush is running. These all need a later one.
	const callers = 20

	var wg sync.WaitGroup

	for range callers {
		wg.Go(func() {
			before := d.calls.Load()

			err := q.Sync(context.Background(), 1, dir)
			if err != nil {
				t.Error(err)
			}

			if d.calls.Load() <= before && before < 2 {
				t.Error("returned without a flush that started after the call")
			}
		})
	}

	wg.Wait()

	if err := <-first; err != nil {
		t.Fatal(err)
	}

	if n := d.calls.Load(); n < 2 || n > 4 {
		t.Errorf("%d flushes for %d callers, want them batched", n, callers+1)
	}

	// Another filesystem has a queue of its own.
	before := d.calls.Load()

	err = q.Sync(context.Background(), 2, dir)
	if err != nil || d.calls.Load() != before+1 {
		t.Errorf("flush of a second filesystem: %v, %d calls", err, d.calls.Load()-before)
	}
}

func TestEntryFromProtoRejectsMalformed(t *testing.T) {
	good := entryToProto(Entry{
		Path: "a/b", Kind: index.File, Hash: make([]byte, hashSize), Size: 3,
		Version: Version{"A": 1}, ModifiedBy: "A",
	})

	_, err := entryFromProto(good)
	if err != nil {
		t.Fatalf("a good entry was rejected: %v", err)
	}

	short := entryToProto(Entry{
		Path: "a", Kind: index.File, Hash: []byte{1, 2}, Version: Version{"A": 1}, ModifiedBy: "A",
	})
	noVersion := entryToProto(Entry{
		Path: "a", Kind: index.Dir, ModifiedBy: "A",
	})
	noAuthor := entryToProto(Entry{
		Path: "a", Kind: index.Dir, Version: Version{"A": 1},
	})
	noTarget := entryToProto(Entry{
		Path: "a", Kind: index.Symlink, Version: Version{"A": 1}, ModifiedBy: "A",
	})
	noKind := entryToProto(Entry{
		Path: "a", Version: Version{"A": 1}, ModifiedBy: "A",
	})

	for name, p := range map[string]*peerv1.Entry{
		"short hash": short, "no version": noVersion, "no author": noAuthor,
		"symlink without target": noTarget, "no kind": noKind,
	} {
		_, err := entryFromProto(p)
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}

	// A tombstone carries no content, whatever the peer put there.
	tomb := entryToProto(Entry{
		Path: "a", Kind: index.File, Deleted: true, Hash: []byte{1},
		Version: Version{"A": 1}, ModifiedBy: "A",
	})

	e, err := entryFromProto(tomb)
	if err != nil || e.Hash != nil || !e.Deleted {
		t.Errorf("tombstone = %+v, %v", e, err)
	}
}

func TestGitLocal(t *testing.T) {
	cases := []struct {
		path  string
		kind  index.Kind
		local bool
	}{
		{"src/main.go", index.File, false},
		{"gitignore", index.File, false},
		{".gitignore", index.File, false},
		// The directory itself is an entry: it comes and goes with the
		// repository. A .git file points outside the tree.
		{".git", index.Dir, false},
		{"sub/.git", index.Dir, false},
		{".git", index.File, true},
		{".git", index.Symlink, true},
		// Synced as files.
		{".git/config", index.File, false},
		{".git/description", index.File, false},
		{".git/hooks", index.Dir, false},
		{".git/hooks/pre-commit", index.File, false},
		{".git/info", index.Dir, false},
		{".git/info/exclude", index.File, false},
		{"sub/dir/.git/hooks/pre-push", index.File, false},
		// Git sync's, or local to the machine.
		{".git/HEAD", index.File, true},
		{".git/index", index.File, true},
		{".git/packed-refs", index.File, true},
		{".git/refs", index.Dir, true},
		{".git/refs/heads/main", index.File, true},
		{".git/objects/ab/cdef", index.File, true},
		{".git/objects/pack/pack-1.pack", index.File, true},
		{".git/logs/HEAD", index.File, true},
		{".git/logs/refs/stash", index.File, true},
		{".git/ORIG_HEAD", index.File, true},
		{".git/COMMIT_EDITMSG", index.File, true},
		{".git/modules/sub/config", index.File, true},
		{".git/worktrees/x/HEAD", index.File, true},
		{".git/config.lock", index.File, true},
		{".git/hooks/pre-commit.lock", index.File, true},
		{".git/config", index.Dir, true},
		{".git/config/x", index.File, true},
		{".git/hooks/.git/config", index.File, true},
	}

	for _, c := range cases {
		if got := gitLocal(c.path, c.kind); got != c.local {
			t.Errorf("gitLocal(%q, %s) = %v, want %v", c.path, c.kind, got, c.local)
		}
	}
}
