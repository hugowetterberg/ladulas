package filesync_test

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/treefs"
	"lukechampine.com/blake3"
)

func tombstones(p *peer) int {
	return p.count(`SELECT count(*) FROM entry WHERE deleted = 1`)
}

// A tombstone is kept until every peer has made the deletion durable, and
// forgetting a peer releases the tombstones waiting for it.
func TestTombstoneRelease(t *testing.T) {
	a := startPeer(t, "a", filesync.Options{})
	b := startPeer(t, "b", filesync.Options{})
	c := startPeer(t, "c", filesync.Options{})

	a.write("proj/one.txt", "one")
	a.write("proj/two.txt", "two")

	pairAll(t, a, b, c)
	converge(t, a, b, c)

	// With every peer connected, a deletion is acknowledged as durable
	// by all, and its tombstone goes everywhere.
	a.remove("proj/one.txt")
	converge(t, a, b, c)

	for _, p := range []*peer{a, b, c} {
		eventually(t, "tombstone release on "+p.Name, func() bool {
			return tombstones(p) == 0
		})
	}

	// With c away, the tombstone waits for it on a and on b.
	c.stop()

	a.remove("proj/two.txt")
	converge(t, a, b)

	never(t, "a tombstone was released while a peer had not seen it", func() bool {
		return tombstones(a) == 0 || tombstones(b) == 0
	})

	// c comes back, still holding the file. The tombstone deletes it
	// there, rather than c's copy bringing it back, and is then released.
	c.resume()
	converge(t, a, b, c)

	if c.exists("proj/two.txt") || a.exists("proj/two.txt") {
		t.Error("the deleted file is still there, or came back")
	}

	for _, p := range []*peer{a, b, c} {
		eventually(t, "tombstone release on "+p.Name, func() bool {
			return tombstones(p) == 0
		})
	}

	// c goes away for good. Forgetting it releases what waited for it.
	c.stop()

	a.write("proj/three.txt", "three")
	converge(t, a, b)

	a.remove("proj/three.txt")
	converge(t, a, b)

	if tombstones(a) != 1 || tombstones(b) != 1 {
		t.Fatalf("tombstones: a=%d b=%d, want 1 each", tombstones(a), tombstones(b))
	}

	for _, p := range []*peer{a, b} {
		_, err := p.Client.Peers.ForgetPeer(t.Context(), &localv1.ForgetPeerRequest{Id: c.ID()})
		must(t, err)

		eventually(t, "tombstone release on "+p.Name+" after forgetting c", func() bool {
			return tombstones(p) == 0
		})
	}
}

// Three peers, changes made on all of them at once, one of them away for
// part of it.
func TestThreePeers(t *testing.T) {
	a := startPeer(t, "a", filesync.Options{})
	b := startPeer(t, "b", filesync.Options{})
	c := startPeer(t, "c", filesync.Options{})

	manyFiles(a, "alpha", 120, 300)
	manyFiles(b, "beta", 120, 300)
	manyFiles(c, "gamma", 120, 300)

	pairAll(t, a, b, c)

	tree := converge(t, a, b, c)
	if len(tree) < 360 {
		t.Fatalf("converged tree has %d entries", len(tree))
	}

	c.stop()

	a.write("alpha/d00/f00000.txt", "changed on a while c was away")
	b.remove("beta/d01")
	b.write("beta/new/file.txt", "new on b")

	converge(t, a, b)

	c.resume()
	c.write("gamma/d02/f00002.txt", "changed on c after it came back")

	converge(t, a, b, c)

	if got := c.read("alpha/d00/f00000.txt"); got != "changed on a while c was away" {
		t.Errorf("c has %q", got)
	}

	if c.exists("beta/d01") {
		t.Error("b's deletion did not reach c")
	}

	for _, p := range []*peer{a, b, c} {
		conflicts, err := p.Daemon.Sync().Conflicts(t.Context(), true)
		must(t, err)

		if len(conflicts) != 0 {
			t.Errorf("conflicts on %s: %+v", p.Name, conflicts)
		}
	}
}

// Trees that are already identical on both machines are merged by hash:
// nothing is transferred, and nothing conflicts. A file that differs is an
// ordinary conflict.
func TestIdenticalTreesNeedNoTransfer(t *testing.T) {
	a := startPeer(t, "a", filesync.Options{})
	b := startPeer(t, "b", filesync.Options{})

	old := time.Now().Add(-48 * time.Hour).Truncate(time.Second)

	for _, p := range []*peer{a, b} {
		manyFiles(p, "proj", 200, 500)
		p.write("proj/differs.txt", "content on "+p.Name)
		setMtime(t, p.path("proj/differs.txt"), old)
	}

	// b's version of the one differing file is the newer one.
	setMtime(t, b.path("proj/differs.txt"), old.Add(time.Minute))

	// Same content, but the two copies were written at different times.
	for i := range 200 {
		rel := fmt.Sprintf("proj/d%02d/f%05d.txt", i%50, i)
		setMtime(t, a.path(rel), old)
		setMtime(t, b.path(rel), old.Add(time.Duration(i)*time.Second))
	}

	a.scan()
	b.scan()

	pairAll(t, a, b)

	eventually(t, "the differing file to be settled", func() bool {
		a.Daemon.Sync().Notify()
		b.Daemon.Sync().Notify()

		return a.read("proj/differs.txt") == "content on b" &&
			a.settled(t.Context()) && b.settled(t.Context())
	})

	for _, p := range []*peer{a, b} {
		st := p.Daemon.Sync().Stats()

		if n := st.FilesReceived.Load(); n > 1 {
			t.Errorf("%s received %d files; only the differing one needed a transfer", p.Name, n)
		}

		if items, _ := p.Daemon.Sync().Trash(t.Context()); len(items) != 0 {
			t.Errorf("trash on %s: %+v", p.Name, items)
		}
	}

	conflicts, err := a.Daemon.Sync().Conflicts(t.Context(), false)
	must(t, err)

	if len(conflicts) != 1 || conflicts[0].Path != "differs.txt" {
		t.Errorf("conflicts on a = %+v, want the one differing file", conflicts)
	}

	// Each machine keeps its own mtime for identical content: nothing
	// was rewritten.
	info, err := os.Stat(a.path("proj/d01/f00001.txt"))
	must(t, err)

	if !info.ModTime().Equal(old) {
		t.Errorf("an identical file was touched on a: mtime %v", info.ModTime())
	}
}

func randomBytes(seed uint64, n int) []byte {
	r := rand.New(rand.NewPCG(seed, seed))
	buf := make([]byte, n)

	for i := range buf {
		buf[i] = byte(r.UintN(256))
	}

	return buf
}

// Small limits, so that a 3 MiB file is a large one of about 190 chunks.
var chunked = filesync.Options{
	SmallFileLimit: 256 << 10,
	Chunking:       filesync.ChunkParams{Min: 4 << 10, Avg: 16 << 10, Max: 64 << 10},
}

// A large file is transferred in content-defined chunks. A change resends
// only the chunks that changed; the rest is taken from the old local
// version.
func TestLargeFileSendsOnlyChangedChunks(t *testing.T) {
	a := startPeer(t, "a", chunked)
	b := startPeer(t, "b", chunked)

	const size = 3 << 20

	data := randomBytes(1, size)
	a.write("proj/big.bin", string(data))
	a.write("proj/small.txt", "small")

	pairAll(t, a, b)
	converge(t, a, b)

	if !bytes.Equal([]byte(b.read("proj/big.bin")), data) {
		t.Fatal("the large file differs on b")
	}

	st := b.Daemon.Sync().Stats()

	first := st.BytesReceived.Load()
	if first < size {
		t.Fatalf("b received %d bytes for a %d byte file", first, size)
	}

	if n := a.count(`SELECT count(*) FROM file_chunk`); n < 50 {
		t.Errorf("chunk index on a has %d chunks", n)
	}

	// Insert in the middle, which shifts everything after it, and
	// overwrite a few bytes near the end.
	edited := slices3(data[:size/2], []byte("inserted in the middle"), data[size/2:])
	copy(edited[len(edited)-5000:], "changed near the end")

	a.write("proj/big.bin", string(edited))
	converge(t, a, b)

	if !bytes.Equal([]byte(b.read("proj/big.bin")), edited) {
		t.Fatal("the edited large file differs on b")
	}

	second := st.BytesReceived.Load() - first
	reused := st.BytesReused.Load()

	t.Logf("first transfer %d bytes; after the edit %d bytes transferred, %d reused", first, second, reused)

	if second > size/8 {
		t.Errorf("the edit transferred %d bytes of a %d byte file", second, size)
	}

	if reused < size*3/4 {
		t.Errorf("only %d bytes were reused from the old version", reused)
	}

	// The old version went to the trash like that of any file.
	items, err := b.Daemon.Sync().Trash(t.Context())
	must(t, err)

	if len(items) != 1 || items[0].Path != "big.bin" || items[0].Size != size {
		t.Errorf("trash on b = %+v", items)
	}
}

func slices3(parts ...[]byte) []byte {
	return bytes.Join(parts, nil)
}

// An interrupted transfer of a large file resumes: the chunks that
// arrived before stay in the temporary file named after the content hash,
// and are not asked for again.
func TestLargeFileTransferResumes(t *testing.T) {
	a := startPeer(t, "a", chunked)
	b := startPeer(t, "b", chunked)

	const size = 2 << 20

	data := randomBytes(2, size)
	a.write("proj/big.bin", string(data))

	// What an interrupted transfer leaves: the first 60% of the file.
	sum := blake3.Sum256(data)
	partial := filepath.Join(b.root, ".psync", "tmp", "partial-"+hex.EncodeToString(sum[:]))

	must(t, os.MkdirAll(filepath.Dir(partial), 0o700))
	must(t, os.WriteFile(partial, data[:size*6/10], 0o644))

	// A restart must not throw it away.
	b.restart()

	if _, err := os.Stat(partial); err != nil {
		t.Fatalf("the partial file did not survive a restart: %v", err)
	}

	pairAll(t, a, b)
	converge(t, a, b)

	if !bytes.Equal([]byte(b.read("proj/big.bin")), data) {
		t.Fatal("the large file differs on b")
	}

	st := b.Daemon.Sync().Stats()

	t.Logf("resumed %d bytes, transferred %d bytes", st.BytesResumed.Load(), st.BytesReceived.Load())

	if st.BytesResumed.Load() < size/2 {
		t.Errorf("resumed only %d bytes", st.BytesResumed.Load())
	}

	if st.BytesReceived.Load() > size/2 {
		t.Errorf("transferred %d bytes of a file that was 60%% there", st.BytesReceived.Load())
	}

	if left := b.psyncFiles("tmp"); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
}

// A peer that opts out of a project keeps nothing of it and is sent
// nothing; the others keep theirs. The local copy goes to the trash as a
// unit, and opting back in restores it and merges it by hash.
func TestOptOut(t *testing.T) {
	a := startPeer(t, "a", filesync.Options{})
	b := startPeer(t, "b", filesync.Options{})

	a.write("keep/file.txt", "kept on both")
	a.write("big/one.txt", "one")
	a.write("big/two.txt", "two")
	a.write("big/sub/three.txt", "three")

	pairAll(t, a, b)
	converge(t, a, b)

	must(t, b.Daemon.Sync().OptOut(t.Context(), folderID, "big"))

	if b.exists("big") {
		t.Fatal("the opted-out project is still in b's tree")
	}

	items, err := b.Daemon.Sync().Trash(t.Context())
	must(t, err)

	if len(items) != 1 || items[0].Project != "big" || items[0].Path != "" ||
		items[0].Reason != "opt-out" {
		t.Fatalf("trash on b = %+v, want the project as one item", items)
	}

	if _, err := os.Stat(b.path(".psync/trash/" + items[0].ID + "/sub/three.txt")); err != nil {
		t.Errorf("the project was not moved to the trash as a unit: %v", err)
	}

	// Changes on a keep flowing for the other project, and stay away
	// from b for this one. b's opt-out deletes nothing on a.
	a.write("big/four.txt", "four")
	a.write("keep/file.txt", "kept on both, changed")
	a.remove("big/one.txt")

	connect(a, b)

	eventually(t, "the other project to sync", func() bool {
		a.scan()
		b.scan()

		return b.read("keep/file.txt") == "kept on both, changed"
	})

	// a does not wait for a peer that opted out.
	status, err := a.Daemon.Sync().WaitInSync(t.Context(), folderID, "big")
	must(t, err)

	for _, ps := range status {
		if ps.Shares {
			t.Errorf("b still counts as taking part in the project: %+v", ps)
		}
	}

	never(t, "the opted-out project reached b, or b's opt-out deleted it on a", func() bool {
		return b.exists("big") || !a.exists("big/two.txt") || !a.exists("big/sub/three.txt")
	})

	// With nobody else holding the project, a's tombstone has no one to
	// wait for.
	eventually(t, "a's tombstone to be released", func() bool {
		return tombstones(a) == 0
	})

	// Opting back in restores the copy from the trash and merges: what
	// is identical is in sync as it is, a's new file arrives, and the
	// file a deleted meanwhile comes back, as after a first sync.
	must(t, b.Daemon.Sync().OptIn(t.Context(), folderID, "big"))

	tree := converge(t, a, b)

	for _, want := range []string{"big/one.txt", "big/two.txt", "big/sub/three.txt", "big/four.txt"} {
		if _, ok := tree[want]; !ok {
			t.Errorf("%s is missing after opting back in", want)
		}
	}

	if n := b.Daemon.Sync().Stats().FilesReceived.Load(); n > 8 {
		t.Errorf("b received %d files; the restored copy should have been merged by hash", n)
	}

	items, err = b.Daemon.Sync().Trash(t.Context())
	must(t, err)

	for _, it := range items {
		if it.Project == "big" {
			t.Errorf("trash on b after opting back in still holds %+v", it)
		}
	}
}

// When a peer deletes a directory, content in it that is ignored locally
// goes with it, into the trash, so that the directory can go. Content
// that is merely not scanned yet keeps the directory alive.
func TestDirectoryDeleteTakesIgnoredContent(t *testing.T) {
	a := startPeer(t, "a", filesync.Options{})
	b := startPeer(t, "b", filesync.Options{})

	a.write("proj/app/main.js", "main")
	a.write("proj/app/lib/util.js", "util")
	a.write("proj/docs/guide.md", "guide")
	a.write("proj/readme", "readme")

	pairAll(t, a, b)
	converge(t, a, b)

	// Ignored by the built-in defaults, so never synced, and only on b.
	b.write("proj/app/node_modules/dep/index.js", "a dependency")
	// Not ignored, and not scanned before the deletion arrives.
	b.write("proj/docs/draft.md", "a draft written a moment ago")

	a.remove("proj/app")
	a.remove("proj/docs")
	a.scan()

	var unit *filesync.TrashItem

	eventually(t, "the directory with ignored content to go on b", func() bool {
		items, err := b.Daemon.Sync().Trash(t.Context())
		must(t, err)

		for i, it := range items {
			if it.Path == "app" {
				unit = &items[i]
			}
		}

		return unit != nil
	})

	if b.exists("proj/app") {
		t.Error("the directory is still in b's tree")
	}

	if unit.Reason != "deleted-with-directory" {
		t.Fatalf("trash item for the directory = %+v", unit)
	}

	kept := b.path(".psync/trash/" + unit.ID + "/node_modules/dep/index.js")

	data, err := os.ReadFile(kept)
	must(t, err)

	if string(data) != "a dependency" {
		t.Errorf("ignored content in the trash = %q", data)
	}

	// The draft beats the deletion of its directory, and reaches a.
	tree := converge(t, a, b)

	if _, ok := tree["proj/docs/draft.md"]; !ok {
		t.Errorf("the unscanned file was lost with its directory: %v", tree)
	}

	if _, ok := tree["proj/docs/guide.md"]; ok {
		t.Errorf("a file a deleted survived: %v", tree)
	}
}

// countingDurability counts flushes.
type countingDurability struct {
	calls atomic.Int64
}

func (c *countingDurability) SyncFilesystem(dir *treefs.Dir) error {
	c.calls.Add(1)

	return filesync.Syncfs{}.SyncFilesystem(dir)
}

func filesFromEnv(def int) int {
	var n int

	_, err := fmt.Sscanf(os.Getenv("PSYNC_BENCH_FILES"), "%d", &n)
	if err != nil || n <= 0 {
		return def
	}

	return n
}

// Many small files between two peers: they converge, the filesystem is
// flushed once per batch rather than once per file, and the throughput is
// reported. PSYNC_BENCH_FILES sets the number of files.
func TestManySmallFilesThroughput(t *testing.T) {
	const size = 2048

	n := filesFromEnv(3000)

	flushes := &countingDurability{}

	a := startPeer(t, "a", filesync.Options{})
	b := startPeer(t, "b", filesync.Options{Durability: flushes})

	manyFiles(a, "proj", n, size)
	a.scan()

	start := time.Now()

	pairAll(t, a, b)

	eventually(t, "b to have every file", func() bool {
		return b.Daemon.Sync().Stats().FilesReceived.Load() >= int64(n)
	})

	applied := time.Since(start)

	status, err := a.Daemon.Sync().WaitInSync(t.Context(), folderID, "proj")
	must(t, err)

	inSync := time.Since(start)

	for _, ps := range status {
		if !ps.InSync {
			t.Errorf("a does not see b in sync: %+v", ps)
		}
	}

	eventually(t, "b's syncfs to be acknowledged", func() bool {
		status, err := a.Daemon.Sync().SyncStatus(t.Context(), folderID, "proj")

		return err == nil && len(status) == 1 && status[0].Durable >= status[0].Target
	})

	durable := time.Since(start)

	tree := converge(t, a, b)
	if len(tree) < n {
		t.Fatalf("converged tree has %d entries, want at least %d", len(tree), n)
	}

	calls := flushes.calls.Load()
	if calls == 0 || calls > int64(n/100+10) {
		t.Errorf("%d syncfs calls for %d files: flushes are not batched", calls, n)
	}

	rate := func(d time.Duration) string {
		return fmt.Sprintf("%.0f files/s, %.1f MiB/s",
			float64(n)/d.Seconds(), float64(n*size)/d.Seconds()/(1<<20))
	}

	t.Logf("%d files of %d bytes, pairing included", n, size)
	t.Logf("  received and verified: %v (%s)", applied.Round(time.Millisecond), rate(applied))
	t.Logf("  in sync (applied):     %v (%s)", inSync.Round(time.Millisecond), rate(inSync))
	t.Logf("  durable (syncfs):      %v (%s)", durable.Round(time.Millisecond), rate(durable))
	t.Logf("  syncfs calls:          %d", calls)
}

// A machine loses its state database and keeps its identity. That is a
// first sync again: identical files are in sync as they are, and a file
// that differs is a conflict decided by mtime. In particular, the
// machine's version counters must not start over, or its new edits would
// look older than what the peers hold, and be overwritten silently.
func TestLostDatabaseIsAFirstSync(t *testing.T) {
	a := startPeer(t, "a", filesync.Options{})
	b := startPeer(t, "b", filesync.Options{})

	manyFiles(a, "proj", 40, 200)
	a.write("proj/doc.txt", "base")

	pairAll(t, a, b)
	converge(t, a, b)

	// Several rounds of edits on b, so that its counter in the file's
	// version is well above where a new database would start counting.
	for i := range 3 {
		b.write("proj/doc.txt", fmt.Sprintf("edit %d on b", i))
		converge(t, a, b)
	}

	b.stop()

	for _, suffix := range []string{"", "-wal", "-shm"} {
		err := os.Remove(b.Config.DatabasePath() + suffix)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}

	b.write("proj/doc.txt", "edited on b after it lost its database")
	b.resume()
	b.scan()

	// The peer rows went with the database: a asks to pair again.
	eventually(t, "a's pairing request on b", func() bool {
		a.Daemon.Peers().Wake()

		_, err := b.Client.Peers.AcceptPeer(t.Context(), &localv1.AcceptPeerRequest{Id: a.ID()})

		return err == nil
	})

	received := b.Daemon.Sync().Stats().FilesReceived.Load()

	converge(t, a, b)

	for _, p := range []*peer{a, b} {
		if got := p.read("proj/doc.txt"); got != "edited on b after it lost its database" {
			t.Errorf("%s has %q: the edit was overwritten", p.Name, got)
		}
	}

	if n := b.Daemon.Sync().Stats().FilesReceived.Load() - received; n != 0 {
		t.Errorf("b received %d files for a tree it already had", n)
	}

	// a's version lost a real conflict, and is kept.
	conflicts, err := a.Daemon.Sync().Conflicts(t.Context(), false)
	must(t, err)

	if len(conflicts) != 1 || conflicts[0].Path != "doc.txt" || !conflicts[0].Stored {
		t.Errorf("conflicts on a = %+v", conflicts)
	}
}
