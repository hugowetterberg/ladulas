package app

import (
	"context"
	"errors"
	"fmt"
	"github.com/hugowetterberg/ladulas/internal/sync/identity"
	"slices"
	"strings"
	"time"

	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/rules"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// --- Peers -----------------------------------------------------------

// Peers lists the target's peers, pending requests first, and the
// target's own ID.
func (s *Session) Peers(ctx context.Context) ([]*localv1.Peer, string, error) {
	res, err := s.c.Peers.ListPeers(ctx, &localv1.ListPeersRequest{})
	if err != nil {
		return nil, "", fmt.Errorf("list peers: %w", err)
	}

	peers := slices.Clone(res.GetPeers())

	slices.SortStableFunc(peers, func(a, b *localv1.Peer) int {
		return peerRank(a) - peerRank(b)
	})

	return peers, res.GetId(), nil
}

func peerRank(p *localv1.Peer) int {
	switch p.GetState() {
	case localv1.PeerState_PEER_STATE_PENDING:
		return 0
	case localv1.PeerState_PEER_STATE_REQUESTED:
		return 1
	case localv1.PeerState_PEER_STATE_PAIRED, localv1.PeerState_PEER_STATE_UNSPECIFIED:
	}

	return 2
}

// ProbePeer finds the certificate fingerprint at the first address that
// answers, so that the user can compare it before it is pinned.
func (s *Session) ProbePeer(ctx context.Context, addresses []string) (*localv1.ProbePeerResponse, error) {
	res, err := s.c.Peers.ProbePeer(ctx, &localv1.ProbePeerRequest{Addresses: addresses})
	if err != nil {
		return nil, fmt.Errorf("probe: %w", err)
	}

	return res, nil
}

// AddPeer pins the fingerprint id and sends the peer a pairing request,
// once the user confirmed the fingerprint. Admin can be granted with it
// only on this machine.
func (s *Session) AddPeer(
	ctx context.Context, addresses []string, id string, grantAdmin bool, ask Confirmer,
) (*localv1.Peer, error) {
	if grantAdmin && s.target.Remote() {
		return nil, ErrLocalOnly
	}

	err := confirm(ctx, ask, Confirmation{
		Title: "Approve peer",
		Message: fmt.Sprintf("Approve the peer at %s%s with the fingerprint\n\n%s\n\n"+
			"An approved peer can change every synced file, git hooks included.%s",
			strings.Join(addresses, ", "), s.on(), id, adminNote(grantAdmin)),
	})
	if err != nil {
		return nil, err
	}

	res, err := s.c.Peers.AddPeer(ctx, &localv1.AddPeerRequest{
		Addresses: addresses, Id: id, GrantAdmin: grantAdmin,
	})
	if err != nil {
		return nil, fmt.Errorf("add peer: %w", err)
	}

	return res.GetPeer(), nil
}

// AcceptPeer approves a pending pairing request, once the user
// confirmed it.
func (s *Session) AcceptPeer(
	ctx context.Context, p *localv1.Peer, grantAdmin bool, ask Confirmer,
) (*localv1.Peer, error) {
	if grantAdmin && s.target.Remote() {
		return nil, ErrLocalOnly
	}

	err := confirm(ctx, ask, Confirmation{
		Title: "Accept pairing request",
		Message: fmt.Sprintf("Accept %q%s with the fingerprint\n\n%s\n\n"+
			"An approved peer can change every synced file, git hooks included.%s",
			p.GetName(), s.on(), p.GetId(), adminNote(grantAdmin)),
	})
	if err != nil {
		return nil, err
	}

	res, err := s.c.Peers.AcceptPeer(ctx, &localv1.AcceptPeerRequest{Id: p.GetId(), GrantAdmin: grantAdmin})
	if err != nil {
		return nil, fmt.Errorf("accept peer: %w", err)
	}

	return res.GetPeer(), nil
}

// ForgetPeer removes a peer, approved or pending.
func (s *Session) ForgetPeer(ctx context.Context, id string) error {
	_, err := s.c.Peers.ForgetPeer(ctx, &localv1.ForgetPeerRequest{Id: id})
	if err != nil {
		return fmt.Errorf("forget peer: %w", err)
	}

	return nil
}

// GrantAdmin lets a peer administer this machine. It is done only
// locally, and needs a confirmation.
func (s *Session) GrantAdmin(ctx context.Context, p *localv1.Peer, ask Confirmer) error {
	if s.target.Remote() {
		return ErrLocalOnly
	}

	err := confirm(ctx, ask, Confirmation{
		Title: "Grant admin",
		Message: fmt.Sprintf("Let %q (%s) administer this machine: change its rules, "+
			"resolve its conflicts and approve and forget its peers.", p.GetName(), p.GetId()),
	})
	if err != nil {
		return err
	}

	_, err = s.c.Admin.GrantAdmin(ctx, &localv1.GrantAdminRequest{Id: p.GetId()})
	if err != nil {
		return fmt.Errorf("grant admin: %w", err)
	}

	return nil
}

// RevokeAdmin withdraws a peer's admin grant. It is done only locally.
func (s *Session) RevokeAdmin(ctx context.Context, id string) error {
	if s.target.Remote() {
		return ErrLocalOnly
	}

	_, err := s.c.Admin.RevokeAdmin(ctx, &localv1.RevokeAdminRequest{Id: id})
	if err != nil {
		return fmt.Errorf("revoke admin: %w", err)
	}

	return nil
}

func (s *Session) on() string {
	if s.target.Remote() {
		return " on the peer " + short(string(s.target))
	}

	return ""
}

func adminNote(grant bool) string {
	if !grant {
		return ""
	}

	return "\n\nIt will also be able to administer this machine."
}

func short(id string) string {
	return identity.Short(id, 12)
}

// --- Conflicts -------------------------------------------------------

// Conflicts lists the unresolved conflicts, or all of them.
func (s *Session) Conflicts(ctx context.Context, includeResolved bool) ([]*localv1.Conflict, error) {
	res, err := s.c.Conflicts.ListConflicts(ctx, &localv1.ListConflictsRequest{IncludeResolved: includeResolved})
	if err != nil {
		return nil, fmt.Errorf("list conflicts: %w", err)
	}

	return res.GetConflicts(), nil
}

// Conflict shows both versions of a conflict and their diff.
func (s *Session) Conflict(ctx context.Context, id string) (*localv1.GetConflictResponse, error) {
	res, err := s.c.Conflicts.GetConflict(ctx, &localv1.GetConflictRequest{Id: id})
	if err != nil {
		return nil, fmt.Errorf("show conflict: %w", err)
	}

	return res, nil
}

// ResolveConflict resolves a conflict. For KEEP_BOTH it returns where the
// loser was written, relative to the project.
func (s *Session) ResolveConflict(
	ctx context.Context, id string, how localv1.ConflictResolution,
) (string, error) {
	res, err := s.c.Conflicts.ResolveConflict(ctx, &localv1.ResolveConflictRequest{Id: id, Resolution: how})
	if err != nil {
		return "", fmt.Errorf("resolve conflict: %w", err)
	}

	return res.GetWritten(), nil
}

// --- Large files -----------------------------------------------------

// PendingLargeFiles lists the files waiting for an approval, and the
// limit above which a file needs one.
func (s *Session) PendingLargeFiles(ctx context.Context) ([]*localv1.PendingLargeFile, int64, error) {
	res, err := s.c.Rules.ListPendingLargeFiles(ctx, &localv1.ListPendingLargeFilesRequest{})
	if err != nil {
		return nil, 0, fmt.Errorf("list pending large files: %w", err)
	}

	return res.GetFiles(), res.GetLimitBytes(), nil
}

// ApproveLargeFile approves exactly one pending file.
func (s *Session) ApproveLargeFile(ctx context.Context, f *localv1.PendingLargeFile) (*localv1.Rule, error) {
	return s.ApproveLargeFiles(ctx, f.GetFolderId(), f.GetProject(), rules.ExactPattern(f.GetPath()))
}

// ApproveLargeFiles approves the large files a pattern matches in a
// project, now and later.
func (s *Session) ApproveLargeFiles(ctx context.Context, folderID, project, pattern string) (*localv1.Rule, error) {
	return s.AddRule(ctx, localv1.RuleKind_RULE_KIND_APPROVE, &localv1.RuleScope{
		Tier: localv1.RuleTier_RULE_TIER_PROJECT, Folder: folderID, Project: project,
	}, pattern)
}

// IgnoreLargeFile ignores exactly one pending file, so that it is no
// longer synced nor waiting for an approval.
func (s *Session) IgnoreLargeFile(ctx context.Context, f *localv1.PendingLargeFile) (*localv1.Rule, error) {
	return s.AddRule(ctx, localv1.RuleKind_RULE_KIND_IGNORE, &localv1.RuleScope{
		Tier: localv1.RuleTier_RULE_TIER_PROJECT, Folder: f.GetFolderId(), Project: f.GetProject(),
	}, rules.ExactPattern(f.GetPath()))
}

// --- Rules -----------------------------------------------------------

// Rules lists every rule.
func (s *Session) Rules(ctx context.Context) ([]*localv1.Rule, error) {
	res, err := s.c.Rules.ListRules(ctx, &localv1.ListRulesRequest{})
	if err != nil {
		return nil, fmt.Errorf("list rules: %w", err)
	}

	return res.GetRules(), nil
}

// AddRule adds a rule, recorded in the history as the app's.
func (s *Session) AddRule(
	ctx context.Context, kind localv1.RuleKind, scope *localv1.RuleScope, pattern string,
) (*localv1.Rule, error) {
	if strings.TrimSpace(pattern) == "" {
		return nil, errors.New("give a pattern")
	}

	res, err := s.c.Rules.AddRule(ctx, &localv1.AddRuleRequest{
		Kind: kind, Scope: scope, Pattern: pattern, Actor: Actor,
	})
	if err != nil {
		return nil, fmt.Errorf("add rule: %w", err)
	}

	return res.GetRule(), nil
}

// EditRule changes a rule's pattern.
func (s *Session) EditRule(ctx context.Context, id, pattern string) (*localv1.Rule, error) {
	res, err := s.c.Rules.UpdateRule(ctx, &localv1.UpdateRuleRequest{Id: id, Pattern: pattern, Actor: Actor})
	if err != nil {
		return nil, fmt.Errorf("edit rule: %w", err)
	}

	return res.GetRule(), nil
}

// PromoteRule moves a rule to a broader tier: RULE_TIER_PARENT for a
// project rule, RULE_TIER_GLOBAL for a project or parent folder rule.
func (s *Session) PromoteRule(ctx context.Context, id string, tier localv1.RuleTier) (*localv1.Rule, error) {
	res, err := s.c.Rules.PromoteRule(ctx, &localv1.PromoteRuleRequest{Id: id, Tier: tier, Actor: Actor})
	if err != nil {
		return nil, fmt.Errorf("promote rule: %w", err)
	}

	return res.GetRule(), nil
}

// DeleteRule deletes a rule.
func (s *Session) DeleteRule(ctx context.Context, id string) error {
	_, err := s.c.Rules.DeleteRule(ctx, &localv1.DeleteRuleRequest{Id: id, Actor: Actor})
	if err != nil {
		return fmt.Errorf("delete rule: %w", err)
	}

	return nil
}

// RuleHistory lists changes to rules and approvals, newest first.
func (s *Session) RuleHistory(ctx context.Context, limit int) ([]*localv1.RuleChange, error) {
	res, err := s.c.Rules.ListRuleHistory(ctx, &localv1.ListRuleHistoryRequest{
		Limit: int32(min(max(limit, 0), 1000)),
	})
	if err != nil {
		return nil, fmt.Errorf("list rule history: %w", err)
	}

	return res.GetChanges(), nil
}

// UndoRuleChange puts a rule back to what it was before a change.
func (s *Session) UndoRuleChange(ctx context.Context, id int64) (*localv1.RuleChange, error) {
	res, err := s.c.Rules.UndoRuleChange(ctx, &localv1.UndoRuleChangeRequest{Id: id, Actor: Actor})
	if err != nil {
		return nil, fmt.Errorf("undo: %w", err)
	}

	return res.GetChange(), nil
}

// Undoable reports whether a change in the history can still be undone
// from the app: it has not been undone, and it is not an undo itself.
func Undoable(c *localv1.RuleChange) bool {
	return c.GetUndoneBy() == 0 && c.GetAction() != localv1.RuleAction_RULE_ACTION_UNDO
}

// --- Trash -----------------------------------------------------------

// Trash lists the trash, newest first.
func (s *Session) Trash(ctx context.Context) ([]*localv1.TrashItem, error) {
	res, err := s.c.Trash.ListTrash(ctx, &localv1.ListTrashRequest{})
	if err != nil {
		return nil, fmt.Errorf("list trash: %w", err)
	}

	items := slices.Clone(res.GetItems())
	slices.Reverse(items)

	return items, nil
}

// RestoreTrash puts an item back where it was, and returns that path.
func (s *Session) RestoreTrash(ctx context.Context, id string) (string, error) {
	res, err := s.c.Trash.RestoreTrash(ctx, &localv1.RestoreTrashRequest{Id: id})
	if err != nil {
		return "", fmt.Errorf("restore: %w", err)
	}

	return res.GetRestoredPath(), nil
}

// --- Status: demoted directories and stale locks ----------------------

// Demoted is a directory polled instead of watched.
type Demoted struct {
	FolderID   string
	FolderPath string
	Project    string
	*localv1.DemotedDirectory
}

// Status is what the status view shows beyond the summary.
type Status struct {
	Report     *localv1.GetStatusResponse
	Demoted    []Demoted
	StaleLocks []*localv1.StaleLock
}

// Status gathers the target's status, with its demoted directories and,
// when locks is set, its stale locks picked out. Looking for stale locks
// walks every project's .git directory, which is most of what the call
// costs, so it is left out unless asked for.
func (s *Session) Status(ctx context.Context, locks bool) (*Status, error) {
	res, err := s.c.Status.GetStatus(ctx, &localv1.GetStatusRequest{SkipStaleLocks: !locks})
	if err != nil {
		return nil, fmt.Errorf("get status: %w", err)
	}

	out := Status{Report: res, StaleLocks: res.GetStaleLocks()}

	for _, f := range res.GetFolders() {
		for _, p := range f.GetProjects() {
			for _, d := range p.GetDemoted() {
				out.Demoted = append(out.Demoted, Demoted{
					FolderID: f.GetFolderId(), FolderPath: f.GetPath(), Project: p.GetName(),
					DemotedDirectory: d,
				})
			}
		}
	}

	return &out, nil
}

// Summary sums up the target's sync state.
func (s *Session) Summary(ctx context.Context) (*localv1.GetSyncSummaryResponse, error) {
	res, err := s.c.Status.GetSyncSummary(ctx, &localv1.GetSyncSummaryRequest{})
	if err != nil {
		return nil, fmt.Errorf("get sync summary: %w", err)
	}

	return res, nil
}

// WatchSummary calls fn with the target's sync summary, and again each
// time it changes, until ctx ends or the stream fails; it always returns
// an error. A daemon too old to stream answers with
// connect.CodeUnimplemented.
func (s *Session) WatchSummary(ctx context.Context, fn func(*localv1.GetSyncSummaryResponse)) error {
	stream, err := s.c.Status.WatchSyncSummary(ctx, &localv1.WatchSyncSummaryRequest{})
	if err != nil {
		return fmt.Errorf("watch sync summary: %w", err)
	}

	defer func() { _ = stream.Close() }()

	for stream.Receive() {
		fn(stream.Msg().GetSummary())
	}

	err = stream.Err()
	if err != nil {
		return fmt.Errorf("watch sync summary: %w", err)
	}

	return errStreamEnded
}

var errStreamEnded = errors.New("the sync summary stream ended")

// --- Targets: headless peers -------------------------------------------

// TargetInfo is a machine the app can manage.
type TargetInfo struct {
	Target Target
	// Name is the machine's name, "This machine" for Local.
	Name string
	// Connected: a sync stream with the peer is open.
	Connected bool
}

// Targets lists this machine and its paired peers. Whether a peer
// granted this machine admin is known only by trying (Session.Info).
func (b *Backend) Targets(ctx context.Context) ([]TargetInfo, error) {
	st, err := b.Session(Local).c.Status.GetStatus(ctx, &localv1.GetStatusRequest{SkipStaleLocks: true})
	if err != nil {
		return nil, fmt.Errorf("get status: %w", err)
	}

	out := []TargetInfo{{Target: Local, Name: "This machine", Connected: true}}

	for _, p := range st.GetPeers() {
		if p.GetPeer().GetState() != localv1.PeerState_PEER_STATE_PAIRED {
			continue
		}

		name := p.GetPeer().GetName()
		if name == "" {
			name = short(p.GetPeer().GetId())
		}

		out = append(out, TargetInfo{
			Target: Target(p.GetPeer().GetId()), Name: name, Connected: p.GetConnected(),
		})
	}

	return out, nil
}

// --- Activity ----------------------------------------------------------

// ActivityQuery picks the activity to show: a window, the way it went,
// and optionally one parent folder or project.
type ActivityQuery struct {
	Window    localv1.ActivityWindow
	Direction localv1.ActivityDirection
	FolderID  string
	Project   string
}

// WatchActivity calls fn with what file sync moved, per project and
// interval, and again each time that changes, until ctx ends or the
// stream fails; it always returns an error.
func (s *Session) WatchActivity(ctx context.Context, q ActivityQuery, fn func(*localv1.GetSyncActivityResponse)) error {
	stream, err := s.c.Status.WatchSyncActivity(ctx, &localv1.WatchSyncActivityRequest{
		Window: q.Window, Direction: q.Direction, FolderId: q.FolderID, Project: q.Project,
	})
	if err != nil {
		return fmt.Errorf("watch sync activity: %w", err)
	}

	defer func() { _ = stream.Close() }()

	for stream.Receive() {
		fn(stream.Msg().GetActivity())
	}

	err = stream.Err()
	if err != nil {
		return fmt.Errorf("watch sync activity: %w", err)
	}

	return errActivityEnded
}

var errActivityEnded = errors.New("the sync activity stream ended")

// Transfers lists the files that moved between two times, the most bytes
// first.
func (s *Session) Transfers(ctx context.Context, q ActivityQuery, from, to time.Time) ([]*localv1.Transfer, error) {
	res, err := s.c.Status.ListTransfers(ctx, &localv1.ListTransfersRequest{
		From: timestamppb.New(from), To: timestamppb.New(to), FolderId: q.FolderID, Project: q.Project,
		Direction: q.Direction, Limit: 500,
	})
	if err != nil {
		return nil, fmt.Errorf("list transfers: %w", err)
	}

	return res.GetTransfers(), nil
}
