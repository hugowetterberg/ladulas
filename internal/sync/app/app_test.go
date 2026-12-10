package app_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/app"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
)

// TestInfo: the app reaches the workstation's daemon, and the headless
// peer's through it.
func TestInfo(t *testing.T) {
	targets(t, func(t *testing.T, _ *desk, m machine) { //nolint:thelper // A subtest body that targets runs in t.Run.
		info, err := m.session.Info(t.Context())
		must(t, err)

		if info.GetId() != m.ID() {
			t.Errorf("reached %s, want %s", info.GetId(), m.ID())
		}
	})
}

// TestTargets: the headless peer is offered as a target.
func TestTargets(t *testing.T) {
	d := newDesk(t)

	list, err := d.backend.Targets(t.Context())
	must(t, err)

	if len(list) != 2 || list[0].Target != app.Local || list[1].Target != app.Target(d.headless.ID()) ||
		list[1].Name != "headless" || !list[1].Connected {
		t.Errorf("targets = %+v", list)
	}
}

// TestPendingPeers: a pairing request is listed first, is approved only
// with a confirmation click, and admin is granted only locally.
func TestPendingPeers(t *testing.T) {
	targets(t, func(t *testing.T, _ *desk, m machine) { //nolint:thelper // A subtest body that targets runs in t.Run.
		ctx := t.Context()
		c := startPeer(t, "newcomer")

		// The newcomer adds the machine, which then has a pending
		// request.
		_, err := c.Client.Peers.AddPeer(ctx, &localv1.AddPeerRequest{
			Addresses: []string{m.PeerAddr()}, Id: m.ID(),
		})
		must(t, err)

		peers, self, err := m.session.Peers(ctx)
		must(t, err)

		if self != m.ID() || len(peers) != 2 || peers[0].GetId() != c.ID() ||
			peers[0].GetState() != localv1.PeerState_PEER_STATE_PENDING {
			t.Fatalf("peers of %s = %v", self, peers)
		}

		var ans answers

		_, err = m.session.AcceptPeer(ctx, peers[0], false, ans.no)
		if !errors.Is(err, app.ErrNotConfirmed) || len(ans.asked) != 1 ||
			!strings.Contains(ans.asked[0].Message, c.ID()) {
			t.Fatalf("declined accept: %v, asked %+v", err, ans.asked)
		}

		if !hasState(t, m.peer, c.ID(), localv1.PeerState_PEER_STATE_PENDING) {
			t.Fatal("declining approved the peer")
		}

		if m.session.Target().Remote() {
			_, err = m.session.AcceptPeer(ctx, peers[0], true, ans.yes)
			if !errors.Is(err, app.ErrLocalOnly) {
				t.Errorf("accept with admin on a peer: %v", err)
			}
		}

		p, err := m.session.AcceptPeer(ctx, peers[0], false, ans.yes)
		must(t, err)

		if p.GetState() != localv1.PeerState_PEER_STATE_PAIRED {
			t.Errorf("accepted peer is %v: %s", p.GetState(), p.GetLastError())
		}

		err = m.session.GrantAdmin(ctx, p, ans.yes)
		if m.session.Target().Remote() {
			if !errors.Is(err, app.ErrLocalOnly) {
				t.Errorf("grant admin on a peer: %v", err)
			}
		} else {
			must(t, err)

			if !hasAdmin(t, m.peer, c.ID()) {
				t.Error("no admin after granting it")
			}

			must(t, m.session.RevokeAdmin(ctx, c.ID()))

			if hasAdmin(t, m.peer, c.ID()) {
				t.Error("admin after revoking it")
			}
		}

		must(t, m.session.ForgetPeer(ctx, c.ID()))

		if hasState(t, m.peer, c.ID(), localv1.PeerState_PEER_STATE_PAIRED) {
			t.Fatal("forgotten peer still paired")
		}

		// Adding a peer by address: probe, show the fingerprint, pin it
		// on a click.
		probe, err := m.session.ProbePeer(ctx, []string{c.PeerAddr()})
		must(t, err)

		if probe.GetId() != c.ID() {
			t.Fatalf("probe found %s, want %s", probe.GetId(), c.ID())
		}

		ans.asked = nil

		_, err = m.session.AddPeer(ctx, []string{c.PeerAddr()}, probe.GetId(), false, ans.no)
		if !errors.Is(err, app.ErrNotConfirmed) {
			t.Errorf("declined add: %v", err)
		}

		_, err = m.session.AddPeer(ctx, []string{c.PeerAddr()}, probe.GetId(), false, ans.yes)
		must(t, err)

		if len(ans.asked) != 2 || !strings.Contains(ans.asked[1].Message, c.ID()) {
			t.Errorf("asked %+v", ans.asked)
		}

		if !hasState(t, m.peer, c.ID(), localv1.PeerState_PEER_STATE_REQUESTED) &&
			!hasState(t, m.peer, c.ID(), localv1.PeerState_PEER_STATE_PAIRED) {
			t.Error("added peer is not approved")
		}
	})
}

func hasState(t *testing.T, p *peer, id string, want localv1.PeerState) bool {
	t.Helper()

	res, err := p.Client.Peers.ListPeers(t.Context(), &localv1.ListPeersRequest{})
	must(t, err)

	for _, q := range res.GetPeers() {
		if q.GetId() == id {
			return q.GetState() == want
		}
	}

	return false
}

func hasAdmin(t *testing.T, p *peer, id string) bool {
	t.Helper()

	res, err := p.Client.Peers.ListPeers(t.Context(), &localv1.ListPeersRequest{})
	must(t, err)

	for _, q := range res.GetPeers() {
		if q.GetId() == id {
			return q.GetAdmin()
		}
	}

	return false
}

// TestConflicts: a conflict is listed, shown with a diff and resolved.
func TestConflicts(t *testing.T) {
	targets(t, func(t *testing.T, _ *desk, m machine) { //nolint:thelper // A subtest body that targets runs in t.Run.
		ctx := t.Context()

		makeConflict(t, m.peer, m.other)

		var list []*localv1.Conflict

		eventually(t, "the conflict is listed", func() bool {
			var err error

			list, err = m.session.Conflicts(ctx, false)
			must(t, err)

			return len(list) == 1
		})

		c := list[0]
		if c.GetPath() != "doc.txt" || !c.GetStored() || c.GetLoserPeer() != m.ID() || c.GetKind() != "file" {
			t.Errorf("conflict = %v", c)
		}

		detail, err := m.session.Conflict(ctx, c.GetId())
		must(t, err)

		if !strings.Contains(detail.GetDiff(), "-line 2 on "+m.other.name+"\n") ||
			!strings.Contains(detail.GetDiff(), "+line 2 on "+m.name+"\n") {
			t.Errorf("diff:\n%s", detail.GetDiff())
		}

		if detail.GetCurrentPath() != m.path("doc.txt") || !detail.GetCurrent().GetExists() ||
			!detail.GetLoser().GetExists() || detail.GetLoser().GetBlake3() == "" {
			t.Errorf("detail = %v", detail)
		}

		written, err := m.session.ResolveConflict(ctx, c.GetId(),
			localv1.ConflictResolution_CONFLICT_RESOLUTION_KEEP_BOTH)
		must(t, err)

		if !strings.HasPrefix(written, "doc.conflict-") {
			t.Fatalf("written to %q", written)
		}

		m.settle()
		eventually(t, "the other machine has the loser next to the file",
			hasContent(m.other, written, "line 1\nline 2 on "+m.name+"\nline 3\n"))

		list, err = m.session.Conflicts(ctx, false)
		must(t, err)

		if len(list) != 0 {
			t.Errorf("unresolved after resolving: %v", list)
		}
	})
}

// makeConflict has loser and winner edit doc.txt while the other is
// away, winner's edit newer, so that loser keeps the conflict.
func makeConflict(t *testing.T, loser, winner *peer) {
	t.Helper()

	loser.write("doc.txt", "line 1\nline 2\nline 3\n")
	loser.settle()
	eventually(t, "the winner has doc.txt", hasContent(winner, "doc.txt", "line 1\nline 2\nline 3\n"))

	base := time.Now().Add(-time.Hour).Truncate(time.Second)

	loser.stop()
	winner.write("doc.txt", "line 1\nline 2 on "+winner.name+"\nline 3\n")
	must(t, os.Chtimes(winner.path("doc.txt"), base.Add(time.Second), base.Add(time.Second)))
	winner.scan()
	winner.stop()

	loser.resume()
	loser.write("doc.txt", "line 1\nline 2 on "+loser.name+"\nline 3\n")
	must(t, os.Chtimes(loser.path("doc.txt"), base, base))
	loser.scan()
	winner.resume()
	connected(t, loser, winner)
}

// TestLargeFiles: a large file waits for an approval given in the app.
func TestLargeFiles(t *testing.T) {
	targets(t, func(t *testing.T, _ *desk, m machine) { //nolint:thelper // A subtest body that targets runs in t.Run.
		ctx := t.Context()
		big := strings.Repeat("x", 4*largeLimit)

		m.write("data/big.bin", big)
		m.scan()

		files, limit, err := m.session.PendingLargeFiles(ctx)
		must(t, err)

		if limit != largeLimit || len(files) != 1 || files[0].GetPath() != "data/big.bin" {
			t.Fatalf("pending = %v (limit %d)", files, limit)
		}

		r, err := m.session.ApproveLargeFile(ctx, files[0])
		must(t, err)

		if r.GetKind() != localv1.RuleKind_RULE_KIND_APPROVE || r.GetPattern() != "/data/big.bin" ||
			r.GetProject() != project {
			t.Errorf("approval = %v", r)
		}

		eventually(t, "the other machine gets the approved file", hasContent(m.other, "data/big.bin", big))

		files, _, err = m.session.PendingLargeFiles(ctx)
		must(t, err)

		if len(files) != 0 {
			t.Errorf("still pending: %v", files)
		}
	})
}

// TestRules: rules are added, edited and deleted, the history records
// the app, and a change is undone.
func TestRules(t *testing.T) {
	targets(t, func(t *testing.T, _ *desk, m machine) { //nolint:thelper // A subtest body that targets runs in t.Run.
		ctx := t.Context()

		r, err := m.session.AddRule(ctx, localv1.RuleKind_RULE_KIND_IGNORE,
			&localv1.RuleScope{Tier: localv1.RuleTier_RULE_TIER_GLOBAL}, "*.tmp")
		must(t, err)

		if !machineHasRule(t, m.peer, r.GetId(), "*.tmp") {
			t.Fatal("the rule is not on the machine")
		}

		_, err = m.session.EditRule(ctx, r.GetId(), "*.temp")
		must(t, err)

		must(t, m.session.DeleteRule(ctx, r.GetId()))

		if machineHasRule(t, m.peer, r.GetId(), "") {
			t.Fatal("the deleted rule is still there")
		}

		hist, err := m.session.RuleHistory(ctx, 10)
		must(t, err)

		if len(hist) != 3 || hist[0].GetAction() != localv1.RuleAction_RULE_ACTION_DELETE {
			t.Fatalf("history = %v", hist)
		}

		for _, c := range hist {
			if c.GetActor() != app.Actor || !app.Undoable(c) {
				t.Errorf("change = %v", c)
			}
		}

		undo, err := m.session.UndoRuleChange(ctx, hist[0].GetId())
		must(t, err)

		if app.Undoable(undo) {
			t.Error("an undo is offered for undoing")
		}

		if !machineHasRule(t, m.peer, r.GetId(), "*.temp") {
			t.Error("undoing the delete did not bring the edited rule back")
		}

		hist, err = m.session.RuleHistory(ctx, 10)
		must(t, err)

		if len(hist) != 4 || app.Undoable(hist[1]) {
			t.Errorf("history after undo = %v", hist)
		}

		eventually(t, "the rule reaches the other machine", func() bool {
			return machineHasRule(t, m.other, r.GetId(), "*.temp")
		})
	})
}

func machineHasRule(t *testing.T, p *peer, id, pattern string) bool {
	t.Helper()

	res, err := p.Client.Rules.ListRules(t.Context(), &localv1.ListRulesRequest{})
	must(t, err)

	for _, r := range res.GetRules() {
		if r.GetId() == id {
			return pattern == "" || r.GetPattern() == pattern
		}
	}

	return false
}

// TestTrash: a file the other machine deleted is listed in the trash and
// restored.
func TestTrash(t *testing.T) {
	targets(t, func(t *testing.T, _ *desk, m machine) { //nolint:thelper // A subtest body that targets runs in t.Run.
		ctx := t.Context()

		m.write("notes.txt", "keep me")
		m.settle()
		eventually(t, "the other machine has notes.txt", hasContent(m.other, "notes.txt", "keep me"))

		must(t, os.Remove(m.other.path("notes.txt")))
		m.other.settle()

		// The file leaves the tree when the apply renames it into the
		// trash, but its trash row is committed with the rest of the
		// batch, after the flush. So wait for the row, not for the file
		// to go.
		var items []*localv1.TrashItem

		eventually(t, "notes.txt is in the trash", func() bool {
			var err error

			items, err = m.session.Trash(ctx)
			must(t, err)

			return len(items) > 0
		})

		if _, ok := m.read("notes.txt"); ok {
			t.Error("notes.txt is in the trash and still in the tree")
		}

		if len(items) != 1 || items[0].GetPath() != "notes.txt" || items[0].GetPeer() != m.other.ID() ||
			items[0].GetReason() != "deleted" || items[0].GetRestorePath() != m.path("notes.txt") ||
			!items[0].GetExpires().AsTime().After(time.Now().Add(29*24*time.Hour)) {
			t.Fatalf("trash = %v", items)
		}

		restored, err := m.session.RestoreTrash(ctx, items[0].GetId())
		must(t, err)

		if restored != m.path("notes.txt") {
			t.Errorf("restored to %s", restored)
		}

		if got, _ := m.read("notes.txt"); got != "keep me" {
			t.Errorf("the machine has %q after restoring", got)
		}

		m.settle()
		eventually(t, "the other machine gets it back", hasContent(m.other, "notes.txt", "keep me"))

		items, err = m.session.Trash(ctx)
		must(t, err)

		if len(items) != 0 {
			t.Errorf("trash after restoring = %v", items)
		}
	})
}

// TestDemotedAndStaleLocks: the status view shows demoted directories,
// with why, and stale locks.
func TestDemotedAndStaleLocks(t *testing.T) {
	targets(t, func(t *testing.T, _ *desk, m machine) { //nolint:thelper // A subtest body that targets runs in t.Run.
		ctx := t.Context()

		must(t, os.MkdirAll(m.path("generated"), 0o755))
		must(t, os.MkdirAll(m.path(".git"), 0o755))

		lock := m.path(".git/index.lock")
		must(t, os.WriteFile(lock, nil, 0o644))

		old := time.Now().Add(-2 * staleAge)
		must(t, os.Chtimes(lock, old, old))

		_, err := m.session.AddRule(ctx, localv1.RuleKind_RULE_KIND_DEMOTE, &localv1.RuleScope{
			Tier: localv1.RuleTier_RULE_TIER_PROJECT, Folder: folderID, Project: project,
		}, "/generated/")
		must(t, err)

		m.scan()
		m.markActive()

		var st *app.Status

		eventually(t, "the demoted directory is shown", func() bool {
			st, err = m.session.Status(ctx, true)
			must(t, err)

			for _, d := range st.Demoted {
				if d.Project == project && d.GetPath() == "generated" && d.GetReason() == "rule" {
					return true
				}
			}

			return false
		})

		if len(st.StaleLocks) != 1 || st.StaleLocks[0].GetPath() != ".git/index.lock" {
			t.Errorf("stale locks = %v", st.StaleLocks)
		}

		if st.Demoted[0].FolderPath != m.root {
			t.Errorf("folder path = %q", st.Demoted[0].FolderPath)
		}

		sum, err := m.session.Summary(ctx)
		must(t, err)

		if sum.GetDemotedDirectories() == 0 {
			t.Errorf("summary = %v", sum)
		}
	})
}

// TestDaemonNotRunning: the app tells a daemon that is not running from
// other failures, and recovers when it starts.
func TestDaemonNotRunning(t *testing.T) {
	missing := app.NewBackend(filepath.Join(t.TempDir(), "nothing.sock"))

	_, err := missing.Session(app.Local).Info(t.Context())
	if !app.DaemonDown(err) || !strings.Contains(app.Describe(err), "not running") {
		t.Errorf("missing socket: %v (%s)", err, app.Describe(err))
	}

	d := newDesk(t)
	d.workstation.stop()

	_, err = d.backend.Session(app.Local).Info(t.Context())
	if !app.DaemonDown(err) {
		t.Errorf("stopped daemon: %v", err)
	}

	_, err = d.backend.Session(app.Target(d.headless.ID())).Info(t.Context())
	if !app.DaemonDown(err) {
		t.Errorf("headless peer with the daemon stopped: %v", err)
	}

	d.workstation.resume()

	_, err = d.backend.Session(app.Local).Info(t.Context())
	must(t, err)
}

// TestNotAdmin: a peer that has not granted admin is reported as such,
// not as the daemon being down.
func TestNotAdmin(t *testing.T) {
	d := newDesk(t)

	_, err := d.workstation.Client.Admin.GrantAdmin(t.Context(), &localv1.GrantAdminRequest{Id: d.headless.ID()})
	must(t, err)

	// The workstation cannot administer a peer that only it granted.
	other := app.NewBackend(d.headless.Config.SocketPath)
	_, err = other.Session(app.Target(d.workstation.ID())).Info(t.Context())
	must(t, err)

	_, err = d.headless.Client.Admin.RevokeAdmin(t.Context(), &localv1.RevokeAdminRequest{Id: d.workstation.ID()})
	must(t, err)

	_, err = d.backend.Session(app.Target(d.headless.ID())).Info(t.Context())
	if err == nil || app.DaemonDown(err) || !strings.Contains(app.Describe(err), "not granted") {
		t.Errorf("revoked: %v (%s)", err, app.Describe(err))
	}
}
