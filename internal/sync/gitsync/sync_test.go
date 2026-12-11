package gitsync_test

import (
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/gitsync"
	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
)

// pair starts two paired peers, the first with a repository of one
// commit that the second has received.
func pair(t *testing.T) (a, b *peer) {
	t.Helper()

	a = startPeer(t, "a", gitsync.Options{})
	b = startPeer(t, "b", gitsync.Options{})

	a.initRepo()
	pairAll(t, a, b)
	sameRepo(t, a, b)

	return a, b
}

// packRefs makes every ref of a peer's repository a packed one.
func packRefs(p *peer) {
	p.t.Helper()

	p.run("pack-refs", "--all")

	if p.exists(".git/refs/heads/main") {
		p.t.Fatalf("%s: main is still a loose ref", p.name)
	}
}

// storage runs a test against loose refs and against packed refs: pack is
// called after every step that leaves new refs behind.
func storage(t *testing.T, fn func(t *testing.T, pack func(peers ...*peer))) {
	t.Helper()

	t.Run("loose", func(t *testing.T) {
		fn(t, func(...*peer) {})
	})

	t.Run("packed", func(t *testing.T) {
		fn(t, func(peers ...*peer) {
			for _, p := range peers {
				packRefs(p)
			}
		})
	})
}

func TestCommitsBranchesAndStashesTravel(t *testing.T) {
	//nolint:thelper // the test's own body, which storage runs under t.Run; not a helper.
	storage(t, func(t *testing.T, pack func(...*peer)) {
		a, b := pair(t)
		pack(a, b)

		// The receiver's repository came about without a clone.
		if got := b.read("README"); got != "one\n" {
			t.Fatalf("b's README: %q", got)
		}

		// A commit on the checked-out branch.
		second := a.commit("README", "two\n", "second", 10)
		sameRepo(t, a, b)

		if b.rev("main") != second {
			t.Fatalf("b's main is %s, want %s", b.rev("main"), second)
		}

		pack(a, b)

		// A new branch, checked out, with a commit; and a tag.
		a.run("checkout", "-q", "-b", "topic")
		topic := a.commit("topic.txt", "topic\n", "on topic", 20)
		a.run("tag", "v1")
		sameRepo(t, a, b)

		if b.rev("topic") != topic || b.rev("v1") != topic {
			t.Fatalf("b: topic %s, v1 %s, want %s", b.rev("topic"), b.rev("v1"), topic)
		}

		if head := b.run("symbolic-ref", "HEAD"); head != "refs/heads/topic" {
			t.Fatalf("b's HEAD is %s", head)
		}

		pack(a, b)

		// The other way: the receiver commits, on the branch it was
		// given.
		third := b.commit("topic.txt", "more\n", "from b", 30)
		sameRepo(t, a, b)

		if a.rev("topic") != third {
			t.Fatalf("a's topic is %s, want %s", a.rev("topic"), third)
		}

		// A branch reset to an older commit is not a conflict: only
		// one machine moved it.
		a.run("checkout", "-q", "main")
		a.run("branch", "-f", "topic", topic)
		sameRepo(t, a, b)

		if b.rev("topic") != topic {
			t.Fatalf("b's topic was not reset: %s", b.rev("topic"))
		}

		pack(a, b)

		// A deleted branch stays deleted, also where it was packed.
		a.run("branch", "-D", "topic")
		a.run("tag", "-d", "v1")
		sameRepo(t, a, b)

		if b.rev("topic") != "" || b.rev("v1") != "" {
			t.Fatalf("deleted refs are back on b:\n%s", b.refs())
		}

		if n := len(conflictRefs(b)) + len(conflictRefs(a)); n != 0 {
			t.Fatalf("%d conflict refs after changes made on one machine at a time", n)
		}
	})
}

func conflictRefs(p *peer) []string {
	out, _ := p.tryGit("for-each-ref", "--format=%(refname)", gitsync.ConflictPrefix)
	if out == "" {
		return nil
	}

	return strings.Split(out, "\n")
}

func TestStashesFollow(t *testing.T) {
	//nolint:thelper // the test's own body, which storage runs under t.Run; not a helper.
	storage(t, func(t *testing.T, pack func(...*peer)) {
		a, b := pair(t)

		a.write("README", "stashed on a\n")
		a.run("stash", "push", "-q", "-m", "from a")
		pack(a)
		sameRepo(t, a, b)

		if !strings.Contains(b.stashes(), "from a") {
			t.Fatalf("b has no stash from a:\n%s", b.stashes())
		}

		// A stash made on each machine while the other is away: the
		// reflogs are merged, and both machines list both.
		diverge(a, b, func() {
			a.write("README", "second on a\n")
			a.run("stash", "push", "-q", "-m", "second from a")
		}, func() {
			b.write("README", "stashed on b\n")
			b.run("stash", "push", "-q", "-m", "from b")
			pack(b)
		})
		sameRepo(t, a, b)

		for _, p := range []*peer{a, b} {
			list := p.stashes()

			for _, want := range []string{"from a", "second from a", "from b"} {
				if !strings.Contains(list, want) {
					t.Fatalf("%s lacks stash %q:\n%s", p.name, want, list)
				}
			}

			if n := len(strings.Split(list, "\n")); n != 3 {
				t.Fatalf("%s has %d stashes, want 3:\n%s", p.name, n, list)
			}
		}

		// A stash from the other machine can be applied.
		list := strings.Split(b.run("stash", "list", "--format=%gd %gs"), "\n")

		i := slices.IndexFunc(list, func(l string) bool { return strings.HasSuffix(l, "second from a") })
		if i < 0 {
			t.Fatalf("no such stash in %q", list)
		}

		name, _, _ := strings.Cut(list[i], " ")
		b.run("stash", "apply", "-q", name)

		if got := b.read("README"); got != "second on a\n" {
			t.Fatalf("applied stash gave %q", got)
		}

		b.run("checkout", "-q", "--", "README")

		// Dropping a stash drops it everywhere, rather than the union
		// bringing it back.
		b.run("stash", "drop", "-q", "stash@{1}")
		sameRepo(t, a, b)

		if n := len(strings.Split(a.stashes(), "\n")); n != 2 {
			t.Fatalf("a has %d stashes after b dropped one:\n%s", n, a.stashes())
		}

		a.run("stash", "clear")
		sameRepo(t, a, b)

		if b.stashes() != "" || b.rev("refs/stash") != "" {
			t.Fatalf("b still has stashes:\n%s", b.stashes())
		}
	})
}

func TestConcurrentCommitsGiveConflictRef(t *testing.T) {
	//nolint:thelper // the test's own body, which storage runs under t.Run; not a helper.
	storage(t, func(t *testing.T, pack func(...*peer)) {
		a, b := pair(t)
		pack(a, b)

		var onA, onB string

		diverge(a, b, func() {
			onA = a.commit("README", "from a\n", "a's commit", 200)
		}, func() {
			onB = b.commit("README", "from b\n", "b's commit", 100)
			pack(b)
		})
		sameRepo(t, a, b)

		// The newer commit wins on both machines; the loser is kept
		// under the name of the machine that made it.
		loser := gitsync.ConflictPrefix + gitsync.RefPeer(b.ID()) + "/main"

		for _, p := range []*peer{a, b} {
			if p.rev("main") != onA {
				t.Errorf("%s: main is %s, want the winner %s", p.name, p.rev("main"), onA)
			}

			if p.rev(loser) != onB {
				t.Errorf("%s: %s is %q, want the loser %s", p.name, loser, p.rev(loser), onB)
			}

			if got := conflictRefs(p); !slices.Equal(got, []string{loser}) {
				t.Errorf("%s: conflict refs %v", p.name, got)
			}

			if got := p.read("README"); got != "from a\n" {
				t.Errorf("%s: README is %q", p.name, got)
			}

			// The losing commit shows in git log --all.
			if log := p.run("log", "--all", "--format=%H"); !strings.Contains(log, onB) {
				t.Errorf("%s: the losing commit is not in git log --all", p.name)
			}

			conflicts, err := p.Daemon.Git().Conflicts(t.Context())
			if err != nil {
				t.Fatal(err)
			}

			if len(conflicts) != 1 || conflicts[0].Peer != b.ID() ||
				conflicts[0].Ref != "main" || conflicts[0].OID != onB {
				t.Errorf("%s: listed conflicts: %+v", p.name, conflicts)
			}
		}

		// Resolving it is an ordinary merge, and deleting the ref.
		b.run("merge", "-q", "-s", "ours", "-m", "merge b's commit", loser)
		b.run("update-ref", "-d", loser)
		sameRepo(t, a, b)

		if len(conflictRefs(a)) != 0 || a.rev("main") != b.rev("main") {
			t.Fatalf("the resolution did not reach a:\n%s", describe(a, b))
		}
	})
}

func TestSameMoveAndFastForwardConverge(t *testing.T) {
	a, b := pair(t)

	tip := a.commit("README", "two\n", "second", 10)
	sameRepo(t, a, b)

	// Both machines make the same branch at the same commit, and one of
	// them moves another branch ahead of where the other put it.
	base := a.rev("main~1")

	diverge(a, b, func() {
		a.run("branch", "same", tip)
		a.run("branch", "ahead", tip)
	}, func() {
		b.run("branch", "same", tip)
		b.run("branch", "ahead", base)
	})
	sameRepo(t, a, b)

	for _, p := range []*peer{a, b} {
		if p.rev("same") != tip || p.rev("ahead") != tip {
			t.Errorf("%s: same %s, ahead %s, want %s", p.name, p.rev("same"), p.rev("ahead"), tip)
		}

		if got := conflictRefs(p); len(got) != 0 {
			t.Errorf("%s: conflict refs %v", p.name, got)
		}
	}
}

func TestGCOnEitherSideBreaksNothing(t *testing.T) {
	a, b := pair(t)

	gc := func(p *peer) {
		p.t.Helper()
		p.run("gc", "-q", "--prune=now")
		p.run("reflog", "expire", "--expire=now", "--all")
		p.run("gc", "-q", "--prune=now")
	}

	for i := range 3 {
		a.commit("README", strings.Repeat("a\n", i+2), "from a", 10+i*10)
		sameRepo(t, a, b)
		gc(b)

		b.commit("other.txt", strings.Repeat("b\n", i+2), "from b", 15+i*10)
		sameRepo(t, a, b)
		gc(a)
	}

	// A branch that goes away on one side, with its commits pruned
	// there, while the other still has them.
	a.run("checkout", "-q", "-b", "short-lived")
	gone := a.commit("gone.txt", "gone\n", "short-lived", 100)
	sameRepo(t, a, b)

	a.run("checkout", "-q", "main")
	a.run("branch", "-D", "short-lived")
	gc(a)
	sameRepo(t, a, b)

	if _, err := a.tryGit("cat-file", "-e", gone); err == nil {
		t.Fatal("a's gc did not prune the deleted branch")
	}

	// Nothing gc did was replicated: the receiver prunes when its own
	// gc runs.
	if _, err := b.tryGit("cat-file", "-e", gone); err != nil {
		t.Fatal("b lost objects to a's gc")
	}

	gc(b)

	final := a.commit("README", "final\n", "final", 200)
	sameRepo(t, a, b)

	if b.rev("main") != final {
		t.Fatalf("b's main is %s, want %s", b.rev("main"), final)
	}
}

func TestStatusOnReceiverCausesNoTraffic(t *testing.T) {
	a, b := pair(t)

	a.commit("README", "two\n", "second", 10)
	sameRepo(t, a, b)

	// Let the echoes of the sync itself die down.
	settle := func() {
		for range 10 {
			a.scan()
			b.scan()
			time.Sleep(50 * time.Millisecond)
		}
	}

	settle()

	type counters struct {
		refsRead, packsServed, rounds, packs, updates int64
		filesSent, filesReceived                      int64
	}

	count := func(p *peer) counters {
		g := p.Daemon.Git().Stats()
		f := p.Daemon.Sync().Stats()

		return counters{
			refsRead: g.RefsRead.Load(), packsServed: g.PacksServed.Load(),
			rounds: g.Rounds.Load(), packs: g.PacksFetched.Load(),
			updates:   g.RefUpdates.Load(),
			filesSent: f.FilesSent.Load(), filesReceived: f.FilesReceived.Load(),
		}
	}

	beforeA, beforeB := count(a), count(b)
	index := b.read(".git/index")

	// git status refreshes the index: touching a file makes it rewrite
	// the stat data.
	now := time.Now().Add(time.Hour)

	err := os.Chtimes(b.path("README"), now, now)
	if err != nil {
		t.Fatal(err)
	}

	if status := b.run("status", "--porcelain"); status != "" {
		t.Fatalf("status: %s", status)
	}

	if b.read(".git/index") == index {
		t.Fatal("git status did not rewrite the index; the test proves nothing")
	}

	settle()

	if got := count(a); got != beforeA {
		t.Errorf("a's counters moved: %+v, were %+v", got, beforeA)
	}

	if got := count(b); got != beforeB {
		t.Errorf("b's counters moved: %+v, were %+v", got, beforeB)
	}

	// The index is each machine's own.
	if a.read(".git/index") == b.read(".git/index") {
		t.Error("the index file was replicated")
	}
}

func TestIndexIsRebuiltWhenBranchMoves(t *testing.T) {
	a, b := pair(t)

	// Something staged on the receiver, and its index locked, as while
	// a git command of the user's runs.
	b.write("staged.txt", "staged on b\n")
	b.run("add", "staged.txt")

	lock := b.path(".git/index.lock")

	err := os.WriteFile(lock, nil, 0o644)
	if err != nil {
		t.Fatal(err)
	}

	tip := a.commit("README", "two\n", "second", 10)

	eventually(t, "b's main to move", []*peer{a, b}, func() bool {
		return b.rev("main") == tip && b.read("README") == "two\n"
	})

	// The ref moved; the index could not follow yet.
	time.Sleep(300 * time.Millisecond)

	if out := b.run("diff", "--cached", "--name-only"); !strings.Contains(out, "README") {
		t.Fatalf("the index was rebuilt in spite of its lock: %q", out)
	}

	rebuilds := b.Daemon.Git().Stats().IndexRebuilds.Load()

	err = os.Remove(lock)
	if err != nil {
		t.Fatal(err)
	}

	// Rebuilt from HEAD: nothing staged, the peer's commit not shown as
	// a pending revert, and what was staged here discarded from the
	// index, though the file stays.
	eventually(t, "b's index to be rebuilt", []*peer{b}, func() bool {
		return b.Daemon.Git().Stats().IndexRebuilds.Load() > rebuilds
	})

	if out := b.run("diff", "--cached", "--name-only"); out != "" {
		t.Fatalf("staged after the rebuild: %q", out)
	}

	if out := b.run("status", "--porcelain"); out != "?? staged.txt" {
		t.Fatalf("status after the rebuild: %q", out)
	}
}

func TestIndexRebuildSurvivesRestart(t *testing.T) {
	a, b := pair(t)

	lock := b.path(".git/index.lock")

	err := os.WriteFile(lock, nil, 0o644)
	if err != nil {
		t.Fatal(err)
	}

	tip := a.commit("README", "two\n", "second", 10)

	eventually(t, "b's main to move", []*peer{a, b}, func() bool {
		return b.rev("main") == tip && b.read("README") == "two\n"
	})

	// The daemon goes down between the ref update and the rebuild.
	b.stop()

	err = os.Remove(lock)
	if err != nil {
		t.Fatal(err)
	}

	b.resume()

	eventually(t, "b's index to be rebuilt after the restart", []*peer{b}, func() bool {
		out, err := b.tryGit("status", "--porcelain")

		return err == nil && out == ""
	})
}

func TestStaleLockIsReportedNotRemoved(t *testing.T) {
	opts := gitsync.Options{StaleLockAge: time.Minute}

	a := startPeer(t, "a", gitsync.Options{})
	b := startPeer(t, "b", opts)

	first := a.initRepo()
	pairAll(t, a, b)
	sameRepo(t, a, b)

	// A lock left behind by a git that died, on the ref the peer is
	// about to move.
	lock := b.path(".git/refs/heads/main.lock")

	err := os.MkdirAll(filepath.Dir(lock), 0o755)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(lock, nil, 0o644)
	if err != nil {
		t.Fatal(err)
	}

	// A lock younger than the timeout is not stale.
	stale, err := b.Daemon.Git().StaleLocks(t.Context())
	if err != nil || len(stale) != 0 {
		t.Fatalf("fresh lock reported: %+v, %v", stale, err)
	}

	old := time.Now().Add(-time.Hour)

	err = os.Chtimes(lock, old, old)
	if err != nil {
		t.Fatal(err)
	}

	tip := a.commit("README", "two\n", "second", 10)

	// The update does not get through, and the lock is left alone.
	for range 15 {
		a.scan()
		b.scan()
		time.Sleep(50 * time.Millisecond)
	}

	if b.rev("main") != first {
		t.Fatalf("b's main moved past a lock: %s", b.rev("main"))
	}

	if !b.exists(".git/refs/heads/main.lock") {
		t.Fatal("ladulas-sync removed a lock it does not own")
	}

	stale, err = b.Daemon.Git().StaleLocks(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if len(stale) != 1 || stale[0].Path != "refs/heads/main.lock" ||
		stale[0].Project != project || stale[0].Age < 50*time.Minute {
		t.Fatalf("stale locks: %+v", stale)
	}

	// Once the user has removed it, the update goes through.
	err = os.Remove(lock)
	if err != nil {
		t.Fatal(err)
	}

	sameRepo(t, a, b)

	if b.rev("main") != tip {
		t.Fatalf("b's main is %s, want %s", b.rev("main"), tip)
	}
}

func TestReftableIsReportedAsUnsupported(t *testing.T) {
	a := startPeer(t, "a", gitsync.Options{})
	b := startPeer(t, "b", gitsync.Options{})

	a.initRepo("--ref-format=reftable")
	pairAll(t, a, b)

	peers := []*peer{a, b}

	eventually(t, "the repository to be reported", peers, func() bool {
		return len(a.Daemon.Git().Unsupported()) == 1 && b.read("README") == "one\n"
	})

	got := a.Daemon.Git().Unsupported()[0]
	if got.Project != project || got.GitDir != ".git" || got.Unsupported != gitsync.UnsupportedReftable {
		t.Fatalf("reported: %+v", got)
	}

	// Nothing of it is replicated: the receiver gets the working tree,
	// and no repository.
	for range 10 {
		a.scan()
		b.scan()
		time.Sleep(50 * time.Millisecond)
	}

	if b.exists(".git/HEAD") || b.exists(".git/objects") || b.exists(".git/reftable") {
		t.Fatal("a reftable repository was replicated")
	}

	if n := b.Daemon.Git().Stats().PacksFetched.Load(); n != 0 {
		t.Fatalf("b fetched %d packs", n)
	}

	a.run("fsck")
}

func TestConfigHooksAndInfoAreSyncedAsFiles(t *testing.T) {
	a, b := pair(t)

	a.run("config", "user.name", "Somebody Else")
	a.write(".git/hooks/pre-commit", "#!/bin/sh\nexit 0\n")

	err := os.Chmod(a.path(".git/hooks/pre-commit"), 0o755)
	if err != nil {
		t.Fatal(err)
	}

	a.write(".git/info/exclude", "*.tmp\n")
	a.write(".git/description", "a description\n")

	eventually(t, "config, hooks and info on b", []*peer{a, b}, func() bool {
		info, err := os.Stat(b.path(".git/hooks/pre-commit"))

		return err == nil && info.Mode()&0o100 != 0 &&
			b.read(".git/config") == a.read(".git/config") &&
			b.read(".git/info/exclude") == "*.tmp\n" &&
			b.read(".git/description") == "a description\n"
	})

	if name := b.run("config", "user.name"); name != "Somebody Else" {
		t.Fatalf("b's user.name: %q", name)
	}

	// The reflogs of HEAD and of branches are each machine's own.
	if a.read(".git/logs/HEAD") == b.read(".git/logs/HEAD") {
		t.Error("the HEAD reflog was replicated")
	}

	sameRepo(t, a, b)
}

func TestDeletedGitDirectoryGoesToTrashAsAUnit(t *testing.T) {
	a, b := pair(t)

	err := os.RemoveAll(a.path(".git"))
	if err != nil {
		t.Fatal(err)
	}

	// The trash record is committed after the rename.
	eventually(t, "b's .git to go", []*peer{a, b}, func() bool {
		items, err := b.Daemon.Sync().Trash(t.Context())

		return !b.exists(".git") && err == nil && len(items) > 0
	})

	// The working tree stays, and the repository is in the trash in
	// one piece, intact.
	if b.read("README") != "one\n" {
		t.Fatal("b lost its working tree")
	}

	items, err := b.Daemon.Sync().Trash(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	if len(items) != 1 || items[0].Path != ".git" || items[0].Reason != "deleted-git" {
		t.Fatalf("b's trash: %+v", items)
	}

	trashed := filepath.Join(b.root, ".ladulas-sync", "trash", items[0].ID)

	for _, name := range []string{"HEAD", "objects", "refs", "config"} {
		if _, err := os.Stat(filepath.Join(trashed, name)); err != nil {
			t.Errorf("trashed repository lacks %s: %v", name, err)
		}
	}

	// It does not come back by itself, on either side.
	for range 10 {
		a.scan()
		b.scan()
		time.Sleep(50 * time.Millisecond)
	}

	if a.exists(".git") || b.exists(".git") {
		t.Fatal("the deleted repository came back")
	}

	// Restored from the trash, it is a repository again, and syncs.
	err = b.Daemon.Sync().RestoreTrash(t.Context(), items[0].ID)
	if err != nil {
		t.Fatal(err)
	}

	sameRepo(t, a, b)
}

func TestNestedRepository(t *testing.T) {
	a := startPeer(t, "a", gitsync.Options{})
	b := startPeer(t, "b", gitsync.Options{})

	// A repository in a subdirectory of the project, and none at its
	// root.
	a.write("README", "outer\n")
	a.write("vendor/lib/code.txt", "inner\n")

	git := func(p *peer, args ...string) string {
		p.t.Helper()

		return p.run(append([]string{"-C", "vendor/lib"}, args...)...)
	}

	git(a, "init", "-q", "-b", "main")
	git(a, "add", "code.txt")
	git(a, "commit", "-q", "-m", "inner")

	pairAll(t, a, b)

	eventually(t, "the nested repository on b", []*peer{a, b}, func() bool {
		if !b.exists("vendor/lib/.git/HEAD") {
			return false
		}

		out, err := b.tryGit("-C", "vendor/lib", "status", "--porcelain")
		if err != nil || out != "" {
			return false
		}

		head, err := b.tryGit("-C", "vendor/lib", "rev-parse", "HEAD")

		return err == nil && head == git(a, "rev-parse", "HEAD")
	})

	if b.exists(".git") {
		t.Fatal("b got a repository at the project root")
	}
}

func TestDetachedHeadFollows(t *testing.T) {
	a, b := pair(t)

	first := a.rev("HEAD")
	a.commit("README", "two\n", "second", 10)
	sameRepo(t, a, b)

	a.run("checkout", "-q", "--detach", first)
	sameRepo(t, a, b)

	if _, err := b.tryGit("symbolic-ref", "-q", "HEAD"); err == nil {
		t.Fatal("b's HEAD is not detached")
	}

	if b.rev("HEAD") != first || b.read("README") != "one\n" {
		t.Fatalf("b's HEAD is %s with README %q", b.rev("HEAD"), b.read("README"))
	}

	a.run("checkout", "-q", "main")
	sameRepo(t, a, b)

	if head := b.run("symbolic-ref", "HEAD"); head != "refs/heads/main" {
		t.Fatalf("b's HEAD is %s", head)
	}
}

func TestThreePeersConverge(t *testing.T) {
	a := startPeer(t, "a", gitsync.Options{})
	b := startPeer(t, "b", gitsync.Options{})
	c := startPeer(t, "c", gitsync.Options{})

	a.initRepo()
	pairAll(t, a, b, c)
	sameRepo(t, a, b, c)

	// Three machines commit on main at once: one commit stays on main
	// everywhere, and the other two are kept on every machine.
	var commits [3]string

	a.stop()
	b.stop()

	commits[2] = c.commit("c.txt", "c\n", "c's commit", 100)
	c.scan()
	c.stop()

	b.resume()
	commits[1] = b.commit("b.txt", "b\n", "b's commit", 200)
	b.scan()
	b.stop()

	a.resume()
	commits[0] = a.commit("a.txt", "a\n", "a's commit", 300)
	a.scan()

	b.resume()
	c.resume()

	// The working trees are merged by file sync: the files of all three
	// commits are there, so only the winner's are tracked.
	peers := []*peer{a, b, c}

	eventually(t, "equal refs on three peers", peers, func() bool {
		return a.rev("main") == commits[0] && b.refs() == a.refs() && c.refs() == a.refs() &&
			len(conflictRefs(a)) >= 2
	})

	for _, p := range peers {
		p.run("fsck", "--strict", "--no-dangling")

		for _, f := range []string{"a.txt", "b.txt", "c.txt"} {
			if !p.exists(f) {
				t.Errorf("%s lacks %s", p.name, f)
			}
		}
	}

	for _, p := range peers {
		if p.rev("main") != commits[0] {
			t.Errorf("%s: main is %s, want the newest commit %s", p.name, p.rev("main"), commits[0])
		}

		log := p.run("log", "--all", "--format=%H")

		for _, oid := range commits {
			if !strings.Contains(log, oid) {
				t.Errorf("%s lost commit %s", p.name, oid)
			}
		}
	}
}

func TestPacksAreThin(t *testing.T) {
	a, b := pair(t)

	// A file that does not compress, committed and synced.
	big := make([]byte, 256<<10)

	rng := rand.New(rand.NewPCG(1, 2))
	for i := range big {
		big[i] = byte(rng.Uint32())
	}

	err := os.WriteFile(a.path("big.bin"), big, 0o644)
	if err != nil {
		t.Fatal(err)
	}

	a.run("add", "big.bin")
	a.commit("README", "two\n", "with a big file", 10)
	sameRepo(t, a, b)

	stats := b.Daemon.Git().Stats()
	before := stats.PackBytes.Load()

	if before < int64(len(big)) {
		t.Fatalf("the first packs were %d bytes, less than the file in them", before)
	}

	// A small change next to it: the pack holds the new commit, not the
	// history the receiver has. And a full repack on the sender sends
	// nothing at all.
	a.commit("README", "three\n", "small", 20)
	sameRepo(t, a, b)

	if got := stats.PackBytes.Load() - before; got > 4096 {
		t.Fatalf("a one-line commit took a pack of %d bytes", got)
	}

	packs := stats.PacksFetched.Load()

	a.run("repack", "-a", "-d", "-f", "-q")
	a.run("pack-refs", "--all")

	for range 10 {
		a.scan()
		b.scan()
		time.Sleep(50 * time.Millisecond)
	}

	if got := stats.PacksFetched.Load(); got != packs {
		t.Fatalf("a repack on the sender made the receiver fetch %d packs", got-packs)
	}
}

func TestOlderProtocolGetsNoGitSync(t *testing.T) {
	a := startPeer(t, "a", gitsync.Options{})
	b := startPeerWith(t, "b", gitsync.Options{}, peering.Options{
		Protocols: peering.ProtocolRange{Min: 1, Max: gitsync.MinProtocol - 1},
	})

	a.initRepo()
	pairAll(t, a, b)

	eventually(t, "the working tree on b", []*peer{a, b}, func() bool {
		return b.read("README") == "one\n"
	})

	for range 10 {
		a.scan()
		b.scan()
		time.Sleep(50 * time.Millisecond)
	}

	if b.exists(".git/HEAD") {
		t.Fatal("a peer that speaks an older protocol got a repository")
	}

	if n := a.Daemon.Git().Stats().RefsRead.Load(); n != 0 {
		t.Fatalf("a answered %d ref reads", n)
	}
}

// A parent folder that is not there, as on an unmounted disk, makes every
// repository in it look deleted. It is taken for unavailable instead: what
// the peers agreed on for the repository is kept, so that the next round
// after the disk is back merges against it rather than starting from
// nothing.
func TestUnavailableFolderKeepsRefBase(t *testing.T) {
	a, b := pair(t)

	bases := func(p *peer) int {
		var n int

		err := p.Daemon.DB().QueryRowContext(t.Context(),
			`SELECT count(*) FROM git_ref_base`).Scan(&n)
		if err != nil {
			t.Fatal(err)
		}

		return n
	}

	eventually(t, "a ref base on both", []*peer{a, b}, func() bool {
		return bases(a) > 0 && bases(b) > 0
	})

	// The disk goes away: the mount point is an empty directory.
	err := os.Rename(a.root, a.root+".away")
	if err != nil {
		t.Fatal(err)
	}

	err = os.Mkdir(a.root, 0o755)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		_ = os.Remove(a.root)
		_ = os.Rename(a.root+".away", a.root)
	})

	// Make a look at the repository again, as a retry of an earlier
	// failed look would: an index change under .git does.
	proj, err := a.Daemon.Index().Project(t.Context(), a.folder.ID, project)
	if err != nil {
		t.Fatal(err)
	}

	err = a.Daemon.Index().Apply(t.Context(), proj.ID, []index.Change{{
		Entry: index.Entry{
			Path: ".git/HEAD", Kind: index.File, Hash: []byte("changed"),
			IndexedNS: time.Now().UnixNano(),
		},
		ContentChanged: true,
	}})
	if err != nil {
		t.Fatal(err)
	}

	a.Daemon.Git().Notify()

	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if bases(a) == 0 || bases(b) == 0 {
			t.Fatalf("the ref base was dropped while a's folder was away: a=%d b=%d", bases(a), bases(b))
		}

		time.Sleep(20 * time.Millisecond)
	}
}

// A paused project's repositories exchange no refs or objects either way,
// and catch up once the project resumes.
func TestPausedProjectIsNotReplicated(t *testing.T) {
	a, b := pair(t)
	peers := []*peer{a, b}

	err := b.Daemon.Sync().Pause(t.Context(), folderID, project)
	if err != nil {
		t.Fatal(err)
	}

	eventually(t, "the paused repository to be reported", peers, func() bool {
		repos := b.Daemon.Git().Repos()

		return len(repos) == 1 && repos[0].Unsupported == gitsync.UnsupportedPaused
	})

	before := b.rev("main")
	second := a.commit("README", "two\n", "second", 10)

	// A ref only, so that the working trees do not diverge.
	b.run("tag", "on-b")

	for range 10 {
		a.scan()
		b.scan()
		wake(a, b)
		time.Sleep(50 * time.Millisecond)
	}

	if b.rev("main") != before {
		t.Fatalf("b's main moved to %s while the project was paused", b.rev("main"))
	}

	if a.rev("on-b") != "" {
		t.Fatal("b's tag reached a while the project was paused")
	}

	err = b.Daemon.Sync().Resume(t.Context(), folderID, project)
	if err != nil {
		t.Fatal(err)
	}

	sameRepo(t, a, b)

	if b.rev("main") != second || a.rev("on-b") != before {
		t.Fatalf("after the resume: b's main %s, want %s; a's on-b %s, want %s",
			b.rev("main"), second, a.rev("on-b"), before)
	}
}
