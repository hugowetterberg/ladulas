package remoteadmin_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1/localv1connect"
	"github.com/hugowetterberg/ladulas/internal/sync/localapi"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
	"github.com/hugowetterberg/ladulas/internal/sync/remoteadmin"
)

func logLevel() slog.Level {
	if os.Getenv("LADULAS_SYNC_TEST_DEBUG") != "" {
		return slog.LevelDebug
	}

	return slog.LevelWarn
}

func start(t *testing.T, name string, opts ...daemontest.Option) *daemontest.Instance {
	t.Helper()

	return daemontest.Start(t, name, append([]daemontest.Option{
		daemontest.WithLogLevel(logLevel()),
	}, opts...)...)
}

// workstationAndHeadless starts a workstation and a headless peer, paired,
// and returns clients on the workstation's socket that the workstation
// forwards to the headless peer.
func workstationAndHeadless(t *testing.T) (ws, hl *daemontest.Instance, remote localapi.Clients) {
	t.Helper()

	ws = start(t, "workstation")
	hl = start(t, "headless")

	daemontest.Pair(t, ws, hl)

	return ws, hl, localapi.NewRemoteClients(ws.Config.SocketPath, hl.ID())
}

func grant(t *testing.T, on, to *daemontest.Instance) {
	t.Helper()

	daemontest.Administers(t, on, to, true)
}

func wantCode(t *testing.T, what string, err error, code connect.Code) {
	t.Helper()

	if connect.CodeOf(err) != code {
		t.Fatalf("%s: got %v, want %v", what, err, code)
	}
}

func auditLog(t *testing.T, inst *daemontest.Instance) []*localv1.AuditEntry {
	t.Helper()

	res, err := inst.Client.Admin.ListAuditLog(t.Context(), &localv1.ListAuditLogRequest{Limit: 1000})
	if err != nil {
		t.Fatalf("list %s's audit log: %v", inst.Name, err)
	}

	return res.GetEntries()
}

// findAudit returns the newest entry for a procedure.
func findAudit(entries []*localv1.AuditEntry, procedure string) *localv1.AuditEntry {
	for _, e := range entries {
		if e.GetProcedure() == procedure {
			return e
		}
	}

	return nil
}

func wantAudit(t *testing.T, inst, from *daemontest.Instance, procedure, code string) *localv1.AuditEntry {
	t.Helper()

	e := findAudit(auditLog(t, inst), procedure)
	if e == nil {
		t.Fatalf("%s's audit log has no %s", inst.Name, procedure)
	}

	if e.GetPeerId() != from.ID() || e.GetPeerName() != from.Name {
		t.Errorf("%s audited as from %s %q, want %s %q", procedure,
			e.GetPeerId(), e.GetPeerName(), from.ID(), from.Name)
	}

	if e.GetCode() != code {
		t.Errorf("%s audited with code %q (%s), want %q", procedure, e.GetCode(), e.GetError(), code)
	}

	if e.GetFinished() == nil {
		t.Errorf("%s not audited as finished", procedure)
	}

	return e
}

func TestNoGrantNoAdmin(t *testing.T) {
	ws, hl, remote := workstationAndHeadless(t)

	_, err := remote.Peers.ListPeers(t.Context(), &localv1.ListPeersRequest{})
	wantCode(t, "list peers without a grant", err, connect.CodePermissionDenied)

	wantAudit(t, hl, ws, localv1connect.PeerServiceListPeersProcedure, "permission_denied")
}

// A workstation lists and changes a headless peer's conflicts, rules and
// peers, and the headless peer's audit log records each action.
func TestWorkstationAdministersHeadlessPeer(t *testing.T) {
	ws, hl, remote := workstationAndHeadless(t)
	ctx := t.Context()

	grant(t, hl, ws)

	// Peers: the headless peer's view, not the workstation's.
	peers, err := remote.Peers.ListPeers(ctx, &localv1.ListPeersRequest{})
	if err != nil {
		t.Fatalf("list the headless peer's peers: %v", err)
	}

	if peers.GetId() != hl.ID() {
		t.Fatalf("listed the peers of %s, want the headless peer %s", peers.GetId(), hl.ID())
	}

	if len(peers.GetPeers()) != 1 || peers.GetPeers()[0].GetId() != ws.ID() || !peers.GetPeers()[0].GetAdmin() {
		t.Fatalf("headless peer's peers: %v", peers.GetPeers())
	}

	wantAudit(t, hl, ws, localv1connect.PeerServiceListPeersProcedure, "ok")

	// Rules.
	added, err := remote.Rules.AddRule(ctx, &localv1.AddRuleRequest{
		Kind:    localv1.RuleKind_RULE_KIND_IGNORE,
		Scope:   &localv1.RuleScope{Tier: localv1.RuleTier_RULE_TIER_GLOBAL},
		Pattern: "*.remote",
		Actor:   "app",
	})
	if err != nil {
		t.Fatalf("add a rule on the headless peer: %v", err)
	}

	if added.GetRule().GetModifiedBy() != hl.ID() {
		t.Errorf("rule made by %s, want the headless peer", added.GetRule().GetModifiedBy())
	}

	e := wantAudit(t, hl, ws, localv1connect.RuleServiceAddRuleProcedure, "ok")
	if e.GetRequest() == "" || !strings.Contains(e.GetRequest(), "*.remote") {
		t.Errorf("audited request %q does not show the pattern", e.GetRequest())
	}

	rules, err := remote.Rules.ListRules(ctx, &localv1.ListRulesRequest{})
	if err != nil {
		t.Fatalf("list the headless peer's rules: %v", err)
	}

	if !slices.ContainsFunc(rules.GetRules(), func(r *localv1.Rule) bool {
		return r.GetPattern() == "*.remote"
	}) {
		t.Fatalf("headless peer's rules lack the new one: %v", rules.GetRules())
	}

	_, err = remote.Rules.DeleteRule(ctx, &localv1.DeleteRuleRequest{Id: added.GetRule().GetId(), Actor: "app"})
	if err != nil {
		t.Fatalf("delete the rule on the headless peer: %v", err)
	}

	wantAudit(t, hl, ws, localv1connect.RuleServiceDeleteRuleProcedure, "ok")

	// Conflicts.
	id, loser := makeConflict(t, hl)

	conflicts, err := remote.Conflicts.ListConflicts(ctx, &localv1.ListConflictsRequest{})
	if err != nil {
		t.Fatalf("list the headless peer's conflicts: %v", err)
	}

	if len(conflicts.GetConflicts()) != 1 || conflicts.GetConflicts()[0].GetId() != id {
		t.Fatalf("headless peer's conflicts: %v", conflicts.GetConflicts())
	}

	wsConflicts, err := ws.Client.Conflicts.ListConflicts(ctx, &localv1.ListConflictsRequest{})
	if err != nil || len(wsConflicts.GetConflicts()) != 0 {
		t.Fatalf("workstation's own conflicts: %v, %v", wsConflicts.GetConflicts(), err)
	}

	_, err = remote.Conflicts.ResolveConflict(ctx, &localv1.ResolveConflictRequest{
		Id: id, Resolution: localv1.ConflictResolution_CONFLICT_RESOLUTION_KEEP_CURRENT,
	})
	if err != nil {
		t.Fatalf("resolve the headless peer's conflict: %v", err)
	}

	if _, err := os.Stat(loser); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the loser is still kept after resolving: %v", err)
	}

	left, err := hl.Client.Conflicts.ListConflicts(ctx, &localv1.ListConflictsRequest{})
	if err != nil || len(left.GetConflicts()) != 0 {
		t.Fatalf("headless peer's conflicts after resolving: %v, %v", left.GetConflicts(), err)
	}

	wantAudit(t, hl, ws, localv1connect.ConflictServiceResolveConflictProcedure, "ok")

	// Calls on the workstation's own socket are not remote admin.
	if own := auditLog(t, ws); len(own) != 0 {
		t.Errorf("the workstation audited its own calls: %v", own)
	}
}

// makeConflict registers a parent folder on inst and records a conflict
// in it, the way file sync does, with the loser kept. It returns the
// conflict's ID and the kept loser's path.
func makeConflict(t *testing.T, inst *daemontest.Instance) (string, string) {
	t.Helper()

	ctx := t.Context()
	root := filepath.Join(t.TempDir(), "tree")

	err := os.MkdirAll(filepath.Join(root, "proj"), 0o755)
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(filepath.Join(root, "proj", "notes.txt"), []byte("winner\n"), 0o644)
	if err != nil {
		t.Fatal(err)
	}

	res, err := inst.Client.Folders.AddFolder(ctx, &localv1.AddFolderRequest{Path: root})
	if err != nil {
		t.Fatalf("add folder: %v", err)
	}

	dir := filepath.Join(root, ".ladulas-sync", "conflicts")

	err = os.MkdirAll(dir, 0o700)
	if err != nil {
		t.Fatal(err)
	}

	const id = "c0ffee"

	loser := filepath.Join(dir, id)

	err = os.WriteFile(loser, []byte("loser\n"), 0o644)
	if err != nil {
		t.Fatal(err)
	}

	_, err = inst.Daemon.DB().ExecContext(ctx, `
INSERT INTO conflict(id, folder, project, path, kind, reason, stored, created_ns)
SELECT ?, id, 'proj', 'notes.txt', 'file', 'concurrent-edit', 1, ?
FROM parent_folder WHERE folder_id = ?`,
		id, time.Now().UnixNano(), res.GetFolder().GetFolderId())
	if err != nil {
		t.Fatalf("record conflict: %v", err)
	}

	return id, loser
}

// directClients talk to to's admin mount with from's certificate, without
// going through from's forwarder; header, if set, is added to every call.
func directClients(from, to *daemontest.Instance, header http.Header) localapi.Clients {
	hc := from.Daemon.Peers().StreamClient(to.ID())
	if header != nil {
		hc.Transport = headerTransport{header: header, next: hc.Transport}
	}

	base := peering.BaseURL(to.PeerAddr()) + remoteadmin.PathPrefix

	return localapi.Clients{
		Daemon: localv1connect.NewDaemonServiceClient(hc, base),
		Peers:  localv1connect.NewPeerServiceClient(hc, base),
		Admin:  localv1connect.NewAdminServiceClient(hc, base),
	}
}

type headerTransport struct {
	header http.Header
	next   http.RoundTripper
}

func (t headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())

	for k, v := range t.header {
		r.Header[k] = v
	}

	return t.next.RoundTrip(r)
}

// A peer that receives a forwarded call does not forward it again.
func TestSingleHop(t *testing.T) {
	ws, hl, _ := workstationAndHeadless(t)
	third := start(t, "third")

	daemontest.Pair(t, hl, third)
	grant(t, hl, ws)
	grant(t, third, hl)

	// The headless peer would forward to third if the call came from its
	// own socket; from a peer it refuses.
	direct := directClients(ws, hl, http.Header{remoteadmin.Header: {third.ID()}})

	_, err := direct.Daemon.GetInfo(t.Context(), &localv1.GetInfoRequest{})
	wantCode(t, "a second hop", err, connect.CodePermissionDenied)

	// Nor under psync's name for the header, which an older forwarder
	// does not strip.
	direct = directClients(ws, hl, http.Header{remoteadmin.LegacyHeader: {third.ID()}})

	_, err = direct.Daemon.GetInfo(t.Context(), &localv1.GetInfoRequest{})
	wantCode(t, "a second hop by the legacy header", err, connect.CodePermissionDenied)

	if e := findAudit(auditLog(t, third), localv1connect.DaemonServiceGetInfoProcedure); e != nil {
		t.Errorf("the call reached the third machine: %v", e)
	}

	// The same call from the headless peer's own socket does reach it.
	info, err := localapi.NewRemoteClients(hl.Config.SocketPath, third.ID()).Daemon.GetInfo(
		t.Context(), &localv1.GetInfoRequest{})
	if err != nil || info.GetId() != third.ID() {
		t.Fatalf("one hop from the headless peer: %v, %v", info, err)
	}
}

// openWatch opens a forwarded audit stream and waits for its first
// message, so that the stream is known to be open on the headless peer.
func openWatch(
	t *testing.T, remote localapi.Clients,
) (*connect.ServerStreamForClient[localv1.WatchAuditLogResponse], context.CancelFunc) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)

	stream, err := remote.Admin.WatchAuditLog(ctx, &localv1.WatchAuditLogRequest{})
	if err != nil {
		cancel()
		t.Fatalf("watch the headless peer's audit log: %v", err)
	}

	if !stream.Receive() {
		cancel()
		t.Fatalf("audit stream ended before its first message: %v", stream.Err())
	}

	return stream, cancel
}

// waitCutOff drains a stream until it ends, and checks that it ended
// because the grant went away rather than on the client's timeout.
func waitCutOff(t *testing.T, stream *connect.ServerStreamForClient[localv1.WatchAuditLogResponse]) {
	t.Helper()

	for stream.Receive() {
	}

	wantCode(t, "the open stream after the grant went", stream.Err(), connect.CodePermissionDenied)
}

func TestRevokeCutsOffOpenStream(t *testing.T) {
	ws, hl, remote := workstationAndHeadless(t)
	ctx := t.Context()

	grant(t, hl, ws)

	stream, cancel := openWatch(t, remote)
	defer cancel()

	// The tier changes in Ladulås; sync follows it.
	daemontest.Administers(t, hl, ws, false)

	waitCutOff(t, stream)

	_, err := remote.Peers.ListPeers(ctx, &localv1.ListPeersRequest{})
	wantCode(t, "a call after revoking", err, connect.CodePermissionDenied)

	wantAudit(t, hl, ws, localv1connect.AdminServiceWatchAuditLogProcedure, "permission_denied")

	peers, err := hl.Client.Peers.ListPeers(ctx, &localv1.ListPeersRequest{})
	if err != nil {
		t.Fatal(err)
	}

	if peers.GetPeers()[0].GetAdmin() {
		t.Errorf("the workstation is still admin after revoking")
	}
}

func TestOldPeerNeedsUpgrade(t *testing.T) {
	ws := start(t, "workstation")
	hl := start(t, "headless", daemontest.WithPeering(peering.Options{
		Protocols: peering.ProtocolRange{Min: 1, Max: remoteadmin.MinProtocol - 1},
	}))

	daemontest.Pair(t, ws, hl)

	_, err := localapi.NewRemoteClients(ws.Config.SocketPath, hl.ID()).Peers.ListPeers(
		t.Context(), &localv1.ListPeersRequest{})
	wantCode(t, "remote admin of an old peer", err, connect.CodeFailedPrecondition)

	if !strings.Contains(err.Error(), "needs an upgrade") {
		t.Errorf("error does not say the peer needs an upgrade: %v", err)
	}
}

// socketClients talk to inst's own socket, adding header to every call, as
// a `ladulas` or a window of another build would.
func socketClients(inst *daemontest.Instance, header http.Header) localv1connect.DaemonServiceClient {
	hc := localapi.HTTPClient(inst.Config.SocketPath)
	hc.Transport = headerTransport{header: header, next: hc.Transport}

	return localv1connect.NewDaemonServiceClient(hc, localapi.BaseURL)
}

// A window or a `ladulas` from before decision BN names the peer under
// psync's header, and the call still goes to the peer rather than being
// served here; a call naming two different machines goes nowhere.
func TestLegacyHeaderIsForwarded(t *testing.T) {
	ws, hl, _ := workstationAndHeadless(t)
	third := start(t, "third")

	daemontest.Pair(t, ws, third)
	grant(t, hl, ws)

	info, err := socketClients(ws, http.Header{remoteadmin.LegacyHeader: {hl.ID()}}).GetInfo(
		t.Context(), &localv1.GetInfoRequest{})
	if err != nil || info.GetId() != hl.ID() {
		t.Fatalf("forwarded by the legacy header: %v, %v", info, err)
	}

	_, err = socketClients(ws, http.Header{
		remoteadmin.Header:       {hl.ID()},
		remoteadmin.LegacyHeader: {third.ID()},
	}).GetInfo(t.Context(), &localv1.GetInfoRequest{})
	wantCode(t, "two machines named", err, connect.CodeInvalidArgument)
}
