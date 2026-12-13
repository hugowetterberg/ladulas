package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
)

// --- Parent folders ----------------------------------------------------

// Folders lists the target's parent folders.
func (s *Session) Folders(ctx context.Context) ([]*localv1.Folder, error) {
	res, err := s.c.Folders.ListFolders(ctx, &localv1.ListFoldersRequest{})
	if err != nil {
		return nil, fmt.Errorf("list folders: %w", err)
	}

	return res.GetFolders(), nil
}

// AddFolder makes a directory on the target a new parent folder, with a
// new ID that the other machines join it with. The path is the target's:
// on a peer, a path on the peer.
func (s *Session) AddFolder(ctx context.Context, path string) (*localv1.Folder, error) {
	p, err := folderPath(path)
	if err != nil {
		return nil, err
	}

	res, err := s.c.Folders.AddFolder(ctx, &localv1.AddFolderRequest{Path: p})
	if err != nil {
		return nil, fmt.Errorf("add folder: %w", err)
	}

	return res.GetFolder(), nil
}

// JoinFolder makes a directory on the target its copy of a parent folder
// that exists on other machines. The directory is created if it does
// not exist.
func (s *Session) JoinFolder(ctx context.Context, folderID, path string) (*localv1.Folder, error) {
	folderID = strings.TrimSpace(folderID)
	if folderID == "" {
		return nil, errors.New("give the ID of the folder to join")
	}

	p, err := folderPath(path)
	if err != nil {
		return nil, err
	}

	res, err := s.c.Folders.JoinFolder(ctx, &localv1.JoinFolderRequest{FolderId: folderID, Path: p})
	if err != nil {
		return nil, fmt.Errorf("join folder: %w", err)
	}

	return res.GetFolder(), nil
}

// folderPath checks a typed path before it is sent. A path for a peer is
// a path on the peer, so it is not made absolute against this machine's
// working directory; the daemon refuses a relative one.
func folderPath(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", errors.New("give the directory's path")
	}

	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("the path %q is not absolute", p)
	}

	return p, nil
}

// SharedFolder is a parent folder another machine has, which the target
// could join.
type SharedFolder struct {
	FolderID string
	// Path is where the folder is on that machine.
	Path string
	// On is the machine that has it, and Name its name.
	On   Target
	Name string
}

// joinableTimeout bounds the call to each machine in JoinableFolders, so
// that one slow peer does not hold up the list.
const joinableTimeout = 5 * time.Second

// JoinableFolders lists the parent folders that the machines the app
// can administer have and the target t does not: this machine's own,
// and those of the paired peers that granted this machine admin. The
// local API has no call for the folders of a peer that has not, so
// those have to be joined by their ID. A peer that does not answer, or
// has not granted admin, is left out rather than failing the list; each call is a remote admin
// call, which the peer logs, so this is meant to be asked for, not
// polled.
func (b *Backend) JoinableFolders(ctx context.Context, t Target) ([]SharedFolder, error) {
	targets, err := b.Targets(ctx)
	if err != nil {
		return nil, err
	}

	have, err := b.Session(t).Folders(ctx)
	if err != nil {
		return nil, err
	}

	seen := make(map[string]bool)
	for _, f := range have {
		seen[f.GetFolderId()] = true
	}

	// Ask every machine at once, so that an offline peer costs one
	// timeout rather than one each.
	lists := make([][]*localv1.Folder, len(targets))

	var wg sync.WaitGroup

	for i, ti := range targets {
		if ti.Target == t {
			continue
		}

		wg.Go(func() {
			cctx, cancel := context.WithTimeout(ctx, joinableTimeout)
			defer cancel()

			lists[i], _ = b.Session(ti.Target).Folders(cctx)
		})
	}

	wg.Wait()

	var out []SharedFolder

	for i, folders := range lists {
		for _, f := range folders {
			if seen[f.GetFolderId()] {
				continue
			}

			seen[f.GetFolderId()] = true

			out = append(out, SharedFolder{
				FolderID: f.GetFolderId(), Path: f.GetPath(), On: targets[i].Target, Name: targets[i].Name,
			})
		}
	}

	return out, nil
}

// --- Projects ----------------------------------------------------------

// Project is a project with its parent folder, as the projects view
// lists it.
type Project struct {
	FolderID   string
	FolderPath string
	// Prepared is false when the folder has no state directory, as when
	// its disk is not mounted.
	Prepared bool
	*localv1.ProjectStatus
}

// Projects lists the target's projects, folder by folder, with their
// states and how far each peer is with them.
func (s *Session) Projects(ctx context.Context) ([]Project, error) {
	res, err := s.c.Status.GetStatus(ctx, &localv1.GetStatusRequest{})
	if err != nil {
		return nil, fmt.Errorf("get status: %w", err)
	}

	var out []Project

	for _, f := range res.GetFolders() {
		for _, p := range f.GetProjects() {
			out = append(out, Project{
				FolderID: f.GetFolderId(), FolderPath: f.GetPath(), Prepared: f.GetPrepared(),
				ProjectStatus: p,
			})
		}
	}

	return out, nil
}

// OptedOut reports whether the target opted out of the project.
func (p Project) OptedOut() bool {
	return p.GetState() == localv1.ProjectState_PROJECT_STATE_OPTED_OUT
}

// Paused reports whether the target paused the project.
func (p Project) Paused() bool {
	return p.GetState() == localv1.ProjectState_PROJECT_STATE_PAUSED
}

// PauseProject stops syncing a project on the target, which keeps its
// copy. The peers keep theirs, and catch up once it resumes.
func (s *Session) PauseProject(ctx context.Context, folderID, project string) error {
	_, err := s.c.Folders.PauseProject(ctx, &localv1.PauseProjectRequest{FolderId: folderID, Project: project})
	if err != nil {
		return fmt.Errorf("pause: %w", err)
	}

	return nil
}

// ResumeProject syncs a paused project again.
func (s *Session) ResumeProject(ctx context.Context, folderID, project string) error {
	_, err := s.c.Folders.ResumeProject(ctx, &localv1.ResumeProjectRequest{FolderId: folderID, Project: project})
	if err != nil {
		return fmt.Errorf("resume: %w", err)
	}

	return nil
}

// OptOutProject moves the target's copy of a project to the trash and
// stops syncing it, once the user confirmed it. The peers keep theirs.
func (s *Session) OptOutProject(ctx context.Context, folderID, project string, ask Confirmer) error {
	err := confirm(ctx, ask, Confirmation{
		Title: "Opt out of " + project,
		Message: fmt.Sprintf("Stop syncing %q%s?\n\n"+
			"Its local copy is moved to the trash, where it is kept for 30 days; "+
			"the other machines keep theirs. Opting back in within that time "+
			"restores it from the trash.", project, s.on()),
		Action: "Opt out",
	})
	if err != nil {
		return err
	}

	_, err = s.c.Folders.OptOutProject(ctx, &localv1.OptOutProjectRequest{FolderId: folderID, Project: project})
	if err != nil {
		return fmt.Errorf("opt out: %w", err)
	}

	return nil
}

// OptInProject takes part in a project again, restoring it from the trash
// when it is still there.
func (s *Session) OptInProject(ctx context.Context, folderID, project string) error {
	_, err := s.c.Folders.OptInProject(ctx, &localv1.OptInProjectRequest{FolderId: folderID, Project: project})
	if err != nil {
		return fmt.Errorf("opt in: %w", err)
	}

	return nil
}

// Words ladulas sync status uses for project and peer states, named once because
// more than one state shares them.
const (
	stateOptedOut = "opted out"
	statePaused   = "paused"
	stateOffline  = "offline"
	stateSyncing  = "syncing"
)

// ProjectStateName names a project's activity state as ladulas sync status
// does.
func ProjectStateName(s localv1.ProjectState) string {
	switch s {
	case localv1.ProjectState_PROJECT_STATE_ACTIVE:
		return "active"
	case localv1.ProjectState_PROJECT_STATE_INACTIVE:
		return "inactive"
	case localv1.ProjectState_PROJECT_STATE_DORMANT:
		return "dormant"
	case localv1.ProjectState_PROJECT_STATE_OPTED_OUT:
		return stateOptedOut
	case localv1.ProjectState_PROJECT_STATE_PAUSED:
		return statePaused
	case localv1.ProjectState_PROJECT_STATE_UNKNOWN, localv1.ProjectState_PROJECT_STATE_UNSPECIFIED:
	}

	return "unknown"
}

// Since is how long the project has been in its state, "-" when not
// known.
func (p Project) Since(now time.Time) string {
	if p.GetSince() == nil {
		return "-"
	}

	return Age(now.Sub(p.GetSince().AsTime())) + " ago"
}

// NextScan is when a resting project is next scanned: "in 3h", "due", or
// "-" for an active project, which is watched instead.
func (p Project) NextScan(now time.Time) string {
	if p.GetNextScan() == nil || p.GetState() == localv1.ProjectState_PROJECT_STATE_ACTIVE {
		return "-"
	}

	at := p.GetNextScan().AsTime()
	if at.Before(now) {
		return "due"
	}

	return "in " + Age(at.Sub(now))
}

// PeerStates lists how each peer is doing with the project, as
// "name (state)", in the order the daemon gives.
func (p Project) PeerStates() []string {
	out := make([]string, 0, len(p.GetPeers()))

	for _, pp := range p.GetPeers() {
		name := pp.GetName()
		if name == "" {
			name = short(pp.GetId())
		}

		out = append(out, name+" ("+PeerSyncState(pp)+")")
	}

	return out
}

// PeerSyncState is how far a peer is with a project, in the words `ladulas sync status`
// status uses. It is the one place the app turns the daemon's per-peer
// report into words. A daemon that predates ProjectPeer.state leaves it
// unspecified, and the state is made out from the booleans, as `ladulas sync status`
// status does.
func PeerSyncState(pp *localv1.ProjectPeer) string {
	switch pp.GetState() {
	case localv1.ProjectPeerState_PROJECT_PEER_STATE_OFFLINE:
		return stateOffline
	case localv1.ProjectPeerState_PROJECT_PEER_STATE_NOT_SHARING:
		return stateOptedOut
	case localv1.ProjectPeerState_PROJECT_PEER_STATE_FIRST_SCAN:
		return "first scan"
	case localv1.ProjectPeerState_PROJECT_PEER_STATE_SYNCING:
		return stateSyncing
	case localv1.ProjectPeerState_PROJECT_PEER_STATE_IN_SYNC:
		return "in sync"
	case localv1.ProjectPeerState_PROJECT_PEER_STATE_PAUSED:
		return statePaused
	case localv1.ProjectPeerState_PROJECT_PEER_STATE_UNSPECIFIED:
	}

	switch {
	case !pp.GetConnected():
		return stateOffline
	case !pp.GetShares():
		return stateOptedOut
	case pp.GetInSync():
		return "in sync"
	default:
		return stateSyncing
	}
}

// Age renders a duration for people, to the largest unit, as `ladulas sync status`
// status does.
func Age(d time.Duration) string {
	d = d.Round(time.Second)

	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// --- Sharing -------------------------------------------------------------

// FolderSharing lists the machines a parent folder could be shared with,
// and how each stands with it.
func (s *Session) FolderSharing(ctx context.Context, folderID string) (*localv1.GetFolderSharingResponse, error) {
	res, err := s.c.Folders.GetFolderSharing(ctx, &localv1.GetFolderSharingRequest{FolderId: folderID})
	if err != nil {
		return nil, fmt.Errorf("get sharing: %w", err)
	}

	return res, nil
}

// ShareFolder shares a parent folder with a paired machine: an agent
// machine joins at once, a trusted machine is invited. path is the
// machine's, "~/" being its home; empty is the suggested path.
func (s *Session) ShareFolder(
	ctx context.Context, folderID, peerID, path string, seed, mirror bool,
) (*localv1.ShareFolderResponse, error) {
	res, err := s.c.Folders.ShareFolder(ctx, &localv1.ShareFolderRequest{
		FolderId: folderID, PeerId: peerID, Path: strings.TrimSpace(path),
		Seed: seed, Mirror: seed && mirror,
	})
	if err != nil {
		return nil, fmt.Errorf("share folder: %w", err)
	}

	return res, nil
}

// WithdrawInvite takes back an invitation the target sent.
func (s *Session) WithdrawInvite(ctx context.Context, folderID, peerID string) error {
	_, err := s.c.Folders.WithdrawInvite(ctx, &localv1.WithdrawInviteRequest{FolderId: folderID, PeerId: peerID})
	if err != nil {
		return fmt.Errorf("withdraw invitation: %w", err)
	}

	return nil
}

// Invites lists the invitations to parent folders the target received.
func (s *Session) Invites(ctx context.Context) ([]*localv1.Invite, error) {
	res, err := s.c.Folders.ListInvites(ctx, &localv1.ListInvitesRequest{})
	if err != nil {
		return nil, fmt.Errorf("list invitations: %w", err)
	}

	return res.GetInvites(), nil
}

// AcceptInvite joins the folder an invitation names. path is the target's;
// empty is the path the inviter suggested.
func (s *Session) AcceptInvite(ctx context.Context, folderID, from, path string) (*localv1.Folder, error) {
	path = strings.TrimSpace(path)
	if path != "" && !strings.HasPrefix(path, "~/") && !filepath.IsAbs(path) {
		return nil, fmt.Errorf("%q is not an absolute path, or one under ~/", path)
	}

	res, err := s.c.Folders.AcceptInvite(ctx, &localv1.AcceptInviteRequest{
		FolderId: folderID, FromPeer: from, Path: path,
	})
	if err != nil {
		return nil, fmt.Errorf("accept invitation: %w", err)
	}

	return res.GetFolder(), nil
}

// DeclineInvite drops an invitation, and tells the machine that sent it.
func (s *Session) DeclineInvite(ctx context.Context, folderID, from string) error {
	_, err := s.c.Folders.DeclineInvite(ctx, &localv1.DeclineInviteRequest{FolderId: folderID, FromPeer: from})
	if err != nil {
		return fmt.Errorf("decline invitation: %w", err)
	}

	return nil
}

// EndSeed ends a parent folder's seed now, without the mirror pass.
func (s *Session) EndSeed(ctx context.Context, folderID string, ask Confirmer) error {
	err := confirm(ctx, ask, Confirmation{
		Title: "End the seed now",
		Message: "The folder stops taking the other machine's copy over this one's, and syncs as any other " +
			"from now on. What only this machine has is sent to the others; nothing is moved to the trash.",
		Action: "End seed",
	})
	if err != nil {
		return err
	}

	_, err = s.c.Folders.EndSeed(ctx, &localv1.EndSeedRequest{FolderId: folderID})
	if err != nil {
		return fmt.Errorf("end seed: %w", err)
	}

	return nil
}
