package gitsync_test

import (
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/config"
	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	"github.com/hugowetterberg/ladulas/internal/sync/gitsync"
	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
	"github.com/hugowetterberg/ladulas/internal/sync/scanner"
)

const (
	folderID = "shared"
	project  = "proj"
)

// peer is a daemon with one parent folder, shared with the other peers of
// a test by its folder ID.
type peer struct {
	*daemontest.Instance

	t      testing.TB
	name   string
	root   string
	folder index.Folder
	git    gitsync.Options
	// peering tunes the peer service, such as its protocol range.
	peering peering.Options
}

// gitEnv isolates the test's git commands, and the daemons', from the
// configuration of whoever runs the tests: no global or system config, so
// no commit signing, hooks or templates of theirs.
func gitEnv(tb testing.TB) {
	tb.Helper()

	for k, v := range map[string]string{
		"GIT_CONFIG_GLOBAL":   "/dev/null",
		"GIT_CONFIG_NOSYSTEM": "1",
		"GIT_AUTHOR_NAME":     "Test",
		"GIT_AUTHOR_EMAIL":    "test@example.com",
		"GIT_COMMITTER_NAME":  "Test",
		"GIT_COMMITTER_EMAIL": "test@example.com",
	} {
		tb.Setenv(k, v)
	}
}

func startPeer(tb testing.TB, name string, opts gitsync.Options) *peer {
	tb.Helper()

	return startPeerWith(tb, name, opts, peering.Options{})
}

func startPeerWith(tb testing.TB, name string, opts gitsync.Options, peerOpts peering.Options) *peer {
	tb.Helper()

	gitEnv(tb)

	root := filepath.Join(tb.TempDir(), "tree-"+name)

	err := os.MkdirAll(root, 0o755)
	if err != nil {
		tb.Fatal(err)
	}

	p := peer{t: tb, name: name, root: root, git: opts, peering: peerOpts}
	p.start(daemontest.NewConfig(tb))

	return &p
}

func (p *peer) start(cfg config.Config) {
	p.t.Helper()

	level := slog.LevelInfo
	if os.Getenv("PSYNC_TEST_DEBUG") != "" {
		level = slog.LevelDebug
	}

	p.Instance = daemontest.Start(p.t, p.name,
		daemontest.WithGit(p.git),
		daemontest.WithPeering(p.peering),
		daemontest.WithLogLevel(level),
		daemontest.WithConfig(cfg))

	// A restart must come back on the same port: the other peers know
	// this one by its address.
	p.Config.PeerAddr = p.PeerAddr()

	err := scanner.PrepareFolder(p.root)
	if err != nil {
		p.t.Fatal(err)
	}

	p.folder, err = p.Daemon.Index().AddFolder(p.t.Context(), folderID, p.root)
	if err != nil {
		p.t.Fatal(err)
	}
}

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

// path is the absolute path of a slash-separated path in the project.
func (p *peer) path(rel string) string {
	return filepath.Join(p.root, project, filepath.FromSlash(rel))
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
	data, err := os.ReadFile(p.path(rel))
	if err != nil {
		return "<" + err.Error() + ">"
	}

	return string(data)
}

func (p *peer) exists(rel string) bool {
	_, err := os.Lstat(p.path(rel))

	return err == nil
}

// tryGit runs git in the peer's project, as its user would.
func (p *peer) tryGit(args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = p.path("")

	out, err := cmd.CombinedOutput()

	return strings.TrimSpace(string(out)), err
}

// run runs git in the peer's project and fails the test if git does.
func (p *peer) run(args ...string) string {
	p.t.Helper()

	out, err := p.tryGit(args...)
	if err != nil {
		p.t.Fatalf("%s: git %s: %v\n%s", p.name, strings.Join(args, " "), err, out)
	}

	return out
}

// rev resolves a revision, or returns an empty string.
func (p *peer) rev(name string) string {
	out, err := p.tryGit("rev-parse", "--verify", "--quiet", name)
	if err != nil {
		return ""
	}

	return out
}

// commit writes a file and commits it, at a committer time that is a
// number of seconds after a fixed point: the newer of two conflicting
// commits wins.
func (p *peer) commit(file, content, msg string, at int) string {
	p.t.Helper()

	p.write(file, content)
	p.run("add", file)

	date := time.Unix(1_800_000_000+int64(at), 0).UTC().Format(time.RFC3339)

	cmd := exec.Command("git", "commit", "-q", "-m", msg)
	cmd.Dir = p.path("")

	cmd.Env = append(os.Environ(), "GIT_COMMITTER_DATE="+date, "GIT_AUTHOR_DATE="+date)

	out, err := cmd.CombinedOutput()
	if err != nil {
		p.t.Fatalf("%s: git commit: %v\n%s", p.name, err, out)
	}

	return p.rev("HEAD")
}

// initRepo makes the project a repository with one commit.
func (p *peer) initRepo(extra ...string) string {
	p.t.Helper()

	err := os.MkdirAll(p.path(""), 0o755)
	if err != nil {
		p.t.Fatal(err)
	}

	p.run(append([]string{"init", "-q", "-b", "main"}, extra...)...)

	return p.commit("README", "one\n", "first", 0)
}

// refs lists every ref with its value, the stash excepted.
func (p *peer) refs() string {
	out, _ := p.tryGit("for-each-ref", "--format=%(refname) %(objectname) %(symref)")
	head, _ := p.tryGit("symbolic-ref", "-q", "HEAD")

	var keep []string

	for line := range strings.SplitSeq(out, "\n") {
		if !strings.HasPrefix(line, "refs/stash ") {
			keep = append(keep, line)
		}
	}

	return "HEAD -> " + head + "\n" + strings.Join(keep, "\n")
}

// stashes lists the stashes, newest first.
func (p *peer) stashes() string {
	out, _ := p.tryGit("stash", "list", "--format=%H %gs")

	return out
}

// scan runs the cheap scan over the parent folder and tells the engines
// about it, as the watcher will.
func (p *peer) scan() {
	p.t.Helper()

	_, err := p.Daemon.Scanner().ScanFolder(p.t.Context(), p.folder)
	if err != nil {
		p.t.Fatalf("%s: scan: %v", p.Name, err)
	}

	p.Daemon.Sync().Notify()
	p.Daemon.Git().Notify()
}

func pairAll(tb testing.TB, peers ...*peer) {
	tb.Helper()

	for i, a := range peers {
		for _, b := range peers[i+1:] {
			daemontest.Pair(tb, a.Instance, b.Instance)
		}
	}

	wake(peers...)
}

// wake has every peer contact the others and open its streams now.
func wake(peers ...*peer) {
	for _, p := range peers {
		p.Daemon.Peers().Wake()
		p.Daemon.Sync().Wake()
		p.Daemon.Git().Wake()
	}
}

// eventually scans every peer until cond holds.
func eventually(tb testing.TB, what string, peers []*peer, cond func() bool) {
	tb.Helper()

	deadline := time.Now().Add(30 * time.Second)

	wake(peers...)

	for {
		for _, p := range peers {
			p.scan()
		}

		if cond() {
			return
		}

		if time.Now().After(deadline) {
			tb.Fatalf("timed out waiting for %s\n%s", what, describe(peers...))
		}

		time.Sleep(40 * time.Millisecond)
	}
}

// sameRepo waits until the peers hold the same refs and stashes, with a
// working tree and an index that match HEAD, and checks that every
// repository is intact.
func sameRepo(tb testing.TB, peers ...*peer) {
	tb.Helper()

	first := peers[0]

	eventually(tb, "equal repositories", peers, func() bool {
		for _, p := range peers[1:] {
			if p.refs() != first.refs() || p.stashes() != first.stashes() {
				return false
			}
		}

		for _, p := range peers {
			status, err := p.tryGit("status", "--porcelain")
			if err != nil || status != "" {
				return false
			}
		}

		return true
	})

	for _, p := range peers {
		p.run("fsck", "--strict", "--no-dangling")
	}
}

// describe shows what the peers hold, for a failure message.
func describe(peers ...*peer) string {
	var b strings.Builder

	for _, p := range peers {
		status, _ := p.tryGit("status", "--porcelain")

		b.WriteString("--- " + p.name + "\n" + p.refs() + "\nstash:\n" + p.stashes() +
			"\nstatus:\n" + status + "\n")
	}

	return b.String()
}
