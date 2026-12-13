package filesync_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/activity"
	"github.com/hugowetterberg/ladulas/internal/sync/config"
	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
	"github.com/hugowetterberg/ladulas/internal/sync/githold"
	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/scanner"
)

const folderID = "shared"

// peer is a daemon with one parent folder, shared with the other peers of
// a test by its folder ID.
type peer struct {
	*daemontest.Instance

	t      testing.TB
	name   string
	root   string
	folder index.Folder
	sync   filesync.Options
	act    activity.Options
	// scanOpts tune the daemon's scanner, after the test defaults.
	scanOpts []scanner.Option
	// holds answers the daemon's git holds, when set.
	holds githold.Decider
	// extra are further daemon options, after the harness's.
	extra []daemontest.Option
}

// startPeer starts a daemon with an empty parent folder.
func startPeer(tb testing.TB, name string, opts filesync.Options) *peer {
	tb.Helper()

	return startPeerAt(tb, name, filepath.Join(tb.TempDir(), "tree-"+name), opts)
}

// startPeerAt starts a daemon whose parent folder is root, which may hold
// a tree already.
func startPeerAt(
	tb testing.TB, name, root string, opts filesync.Options, scanOpts ...scanner.Option,
) *peer {
	tb.Helper()

	err := os.MkdirAll(root, 0o755)
	if err != nil {
		tb.Fatal(err)
	}

	p := peer{t: tb, name: name, root: root, sync: opts, scanOpts: scanOpts}
	p.start(daemontest.NewConfig(tb))

	return &p
}

func (p *peer) start(cfg config.Config) {
	p.t.Helper()

	p.Instance = daemontest.Start(p.t, p.name, append([]daemontest.Option{
		daemontest.WithHolds(p.holds),
		daemontest.WithSync(p.sync),
		daemontest.WithActivity(p.act),
		daemontest.WithScanner(p.scanOpts...),
		daemontest.WithLogLevel(logLevel()),
		daemontest.WithConfig(cfg),
	}, p.extra...)...)

	err := scanner.PrepareFolder(p.root)
	if err != nil {
		p.t.Fatal(err)
	}

	p.folder, err = p.Daemon.Index().AddFolder(p.t.Context(), folderID, p.root)
	if err != nil {
		p.t.Fatal(err)
	}
}

// restart stops the daemon and starts it again on the same state, as
// after a crash or a reboot.
func (p *peer) restart() {
	p.t.Helper()

	cfg := p.Config

	err := p.Stop()
	if err != nil {
		p.t.Fatal(err)
	}

	p.start(cfg)
}

// stop stops the daemon; resume starts it again on the same state.
func (p *peer) stop() {
	p.t.Helper()

	err := p.Stop()
	if err != nil {
		p.t.Fatal(err)
	}
}

func (p *peer) resume() {
	p.t.Helper()

	p.start(p.Config)
}

// diverge makes changes on a and on b that neither peer has seen of the
// other when they meet again: each is scanned while the other is down.
func diverge(a, b *peer, onA, onB func()) {
	a.t.Helper()

	a.stop()
	onB()
	b.scan()
	b.stop()

	a.resume()
	onA()
	a.scan()

	b.resume()
}

// path is the absolute path of a slash-separated path in the parent
// folder.
func (p *peer) path(rel string) string {
	return filepath.Join(p.root, filepath.FromSlash(rel))
}

func (p *peer) write(rel, content string) {
	p.t.Helper()

	err := os.MkdirAll(filepath.Dir(p.path(rel)), 0o755)
	if err != nil {
		p.t.Fatal(err)
	}

	err = os.WriteFile(p.path(rel), []byte(content), 0o644)
	if err != nil {
		p.t.Fatal(err)
	}
}

func (p *peer) read(rel string) string {
	p.t.Helper()

	data, err := os.ReadFile(p.path(rel))
	if err != nil {
		p.t.Fatal(err)
	}

	return string(data)
}

func (p *peer) exists(rel string) bool {
	_, err := os.Lstat(p.path(rel))

	return err == nil
}

func (p *peer) remove(rel string) {
	p.t.Helper()

	err := os.RemoveAll(p.path(rel))
	if err != nil {
		p.t.Fatal(err)
	}
}

// scan runs the cheap scan over the parent folder and tells the sync
// engine about it, as the watcher will.
func (p *peer) scan() {
	p.t.Helper()

	_, err := p.Daemon.Scanner().ScanFolder(p.t.Context(), p.folder)
	if err != nil {
		p.t.Fatalf("%s: scan: %v", p.Name, err)
	}

	p.Daemon.Sync().Notify()
}

// tree describes everything in the parent folder outside .ladulas-sync: for
// every path its kind, and the digest of a file with its exec bit or the
// target of a symlink.
func (p *peer) tree() map[string]string {
	p.t.Helper()

	out := make(map[string]string)

	// A file sync renames or removes while the walk is under way is left
	// out, as it is not there: the callers compare trees until they agree,
	// and a tree read mid-change is only one that does not yet.
	gone := func(err error) bool {
		return errors.Is(err, fs.ErrNotExist)
	}

	err := filepath.WalkDir(p.root, func(path string, d fs.DirEntry, err error) error {
		if gone(err) {
			return nil
		}

		if err != nil {
			return err
		}

		rel, _ := filepath.Rel(p.root, path)
		rel = filepath.ToSlash(rel)

		if rel == "." {
			return nil
		}

		if rel == ".ladulas-sync" {
			return filepath.SkipDir
		}

		switch {
		case d.IsDir():
			out[rel] = "dir"
		case d.Type() == fs.ModeSymlink:
			target, err := os.Readlink(path)
			if gone(err) {
				return nil
			}

			if err != nil {
				return err
			}

			out[rel] = "link " + target
		default:
			data, err := os.ReadFile(path)
			if gone(err) {
				return nil
			}

			if err != nil {
				return err
			}

			info, err := d.Info()
			if gone(err) {
				return nil
			}

			if err != nil {
				return err
			}

			sum := sha256.Sum256(data)
			out[rel] = fmt.Sprintf("file %s exec=%v mtime=%d",
				hex.EncodeToString(sum[:8]), info.Mode()&0o100 != 0, info.ModTime().UnixNano())
		}

		return nil
	})
	if err != nil {
		p.t.Fatal(err)
	}

	return out
}

// pairAll pairs every peer with every other.
func pairAll(tb testing.TB, peers ...*peer) {
	tb.Helper()

	for i, a := range peers {
		for _, b := range peers[i+1:] {
			daemontest.Pair(tb, a.Instance, b.Instance)
		}
	}

	connect(peers...)
}

// connect has every peer contact the others and open its sync streams
// now, rather than at the next interval.
func connect(peers ...*peer) {
	for _, p := range peers {
		p.Daemon.Peers().Wake()
		p.Daemon.Sync().Wake()
	}
}

func eventually(tb testing.TB, what string, cond func() bool) {
	tb.Helper()

	deadline := time.Now().Add(30 * time.Second)

	for !cond() {
		if time.Now().After(deadline) {
			tb.Fatalf("timed out waiting for %s", what)
		}

		time.Sleep(20 * time.Millisecond)
	}
}

// settled reports whether a peer has nothing left to tell any peer it is
// connected to, for every project, and every such peer has committed what
// it applied.
func (p *peer) settled(ctx context.Context) bool {
	projects, err := p.Daemon.Index().Projects(ctx, p.folder.ID)
	if err != nil {
		return false
	}

	for _, proj := range projects {
		out, err := p.Daemon.Sync().OptedOut(ctx, folderID, proj.Name)
		if err != nil || out {
			continue
		}

		status, err := p.Daemon.Sync().SyncStatus(ctx, folderID, proj.Name)
		if err != nil {
			return false
		}

		// In sync is the peer having applied everything, with the files in
		// place. The durable watermark comes after the transaction that
		// records the apply's trash, conflicts and index rows, which the
		// tests read.
		for _, ps := range status {
			if ps.Connected && ps.Shares && (!ps.InSync || ps.Durable < ps.Target) {
				return false
			}
		}
	}

	return true
}

// converge scans every peer and waits until all of them hold the same
// tree and have nothing left to send. It returns that tree.
func converge(tb testing.TB, peers ...*peer) map[string]string {
	tb.Helper()

	return convergeExcept(tb, nil, peers...)
}

// convergeExcept is converge, with the paths skip reports left out of
// the comparison.
func convergeExcept(tb testing.TB, skip func(rel string) bool, peers ...*peer) map[string]string {
	tb.Helper()

	tree := func(p *peer) map[string]string {
		out := p.tree()
		if skip != nil {
			maps.DeleteFunc(out, func(rel, _ string) bool { return skip(rel) })
		}

		return out
	}

	connect(peers...)

	var last string

	deadline := time.Now().Add(convergeTimeout)

	for {
		for _, p := range peers {
			p.scan()
		}

		same := true
		first := tree(peers[0])

		for _, p := range peers[1:] {
			other := tree(p)
			if !maps.Equal(first, other) {
				same = false
				last = diff(peers[0].Name, first, p.Name, other)
			}
		}

		if same {
			settled := true

			for _, p := range peers {
				settled = settled && p.settled(tb.Context())
			}

			if settled {
				return first
			}

			last = "trees are equal, but a peer still has something to send"
		}

		if time.Now().After(deadline) {
			tb.Fatalf("peers did not converge: %s", last)
		}

		time.Sleep(30 * time.Millisecond)
	}
}

func diff(an string, a map[string]string, bn string, b map[string]string) string {
	var out []string

	for _, k := range slices.Sorted(maps.Keys(a)) {
		if b[k] != a[k] {
			out = append(out, fmt.Sprintf("%s: %s has %q, %s has %q", k, an, a[k], bn, b[k]))
		}
	}

	for _, k := range slices.Sorted(maps.Keys(b)) {
		if _, ok := a[k]; !ok {
			out = append(out, fmt.Sprintf("%s: only %s has %q", k, bn, b[k]))
		}
	}

	if len(out) > 8 {
		out = append(out[:8], fmt.Sprintf("and %d more", len(out)-8))
	}

	return strings.Join(out, "; ")
}

// stateFiles lists the names in a directory under the parent folder's
// .ladulas-sync.
func (p *peer) stateFiles(dir string) []string {
	entries, err := os.ReadDir(filepath.Join(p.root, ".ladulas-sync", dir))
	if err != nil {
		return nil
	}

	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}

	return names
}

// convergeTimeout bounds converge.
const convergeTimeout = 20 * time.Second

// logLevel is info, or debug with LADULAS_SYNC_TEST_DEBUG set.
func logLevel() slog.Level {
	if os.Getenv("LADULAS_SYNC_TEST_DEBUG") != "" {
		return slog.LevelDebug
	}

	return slog.LevelInfo
}
