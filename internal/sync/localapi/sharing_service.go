package localapi

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"

	"connectrpc.com/connect"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/peering"
	"github.com/hugowetterberg/ladulas/internal/sync/sharing"
	peerv1 "github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// seedProto describes a folder's seed, or nil when it is not seeding.
func (s *FolderService) seedProto(ctx context.Context, folderID string) (*localv1.Seed, error) {
	info, ok, err := s.sync.Seed(ctx, folderID)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	if !ok {
		return nil, nil //nolint:nilnil // no seed is the answer
	}

	seed := localv1.Seed{
		FromPeer: info.From, Mirror: info.Mirror,
		Started: timestamppb.New(info.Started), Waiting: info.Waiting,
	}

	p, err := s.peers.Store().Get(ctx, info.From)
	if err == nil {
		seed.FromName = p.Name
	}

	return &seed, nil
}

func (s *FolderService) folderByID(ctx context.Context, id string) (index.Folder, error) {
	folders, err := s.ix.Folders(ctx)
	if err != nil {
		return index.Folder{}, connect.NewError(connect.CodeInternal, err)
	}

	for _, f := range folders {
		if f.FolderID == id {
			return f, nil
		}
	}

	return index.Folder{}, connect.NewError(connect.CodeNotFound, fmt.Errorf("no parent folder %q", id))
}

// GetFolderSharing implements localv1connect.FolderServiceHandler.
func (s *FolderService) GetFolderSharing(
	ctx context.Context, req *localv1.GetFolderSharingRequest,
) (*localv1.GetFolderSharingResponse, error) {
	f, err := s.folderByID(ctx, req.GetFolderId())
	if err != nil {
		return nil, err
	}

	peers, err := s.peers.Store().List(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	members, err := s.sync.FolderPeers(ctx, f.FolderID)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	invited, err := s.sharing.SentInvites(ctx, f.FolderID)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	res := localv1.GetFolderSharingResponse{
		FolderId: f.FolderID, Path: f.Path, SuggestedPath: sharing.SuggestedPath(f.Path),
	}

	res.Seed, err = s.seedProto(ctx, f.FolderID)
	if err != nil {
		return nil, err
	}

	for _, p := range peers {
		// A phone never answers sync's hello, so it is never paired as
		// far as sync goes: it takes every folder of the machine it
		// syncs from as a replica, and is not shared with.
		if p.State() != peering.StatePaired {
			continue
		}

		m := localv1.FolderMember{
			PeerId: p.ID, Name: p.Name, Trusted: p.Trusted,
			State: localv1.ShareState_SHARE_STATE_NOT_SHARED,
		}

		fp, has := members[p.ID]
		m.Connected = s.sync.Connected(p.ID)
		m.Label = fp.Label

		switch {
		case has && fp.FirstScan:
			m.State = localv1.ShareState_SHARE_STATE_FIRST_SCAN
		case has && fp.Seeding:
			m.State = localv1.ShareState_SHARE_STATE_SEEDING
		case has && fp.Shares:
			m.State = localv1.ShareState_SHARE_STATE_SHARED
		}

		if at, ok := invited[p.ID]; ok {
			if has {
				// It joined: the invitation has done its work.
				err := s.sharing.Joined(ctx, f.FolderID, p.ID)
				if err != nil {
					return nil, connect.NewError(connect.CodeInternal, err)
				}
			} else {
				m.State = localv1.ShareState_SHARE_STATE_INVITED
				m.Invited = timestamppb.New(at)
			}
		}

		res.Members = append(res.Members, &m)
	}

	sort.SliceStable(res.Members, func(i, j int) bool {
		return res.Members[i].GetName() < res.Members[j].GetName()
	})

	return &res, nil
}

// ShareFolder implements localv1connect.FolderServiceHandler.
func (s *FolderService) ShareFolder(
	ctx context.Context, req *localv1.ShareFolderRequest,
) (*localv1.ShareFolderResponse, error) {
	// Sharing calls another machine as this one: an agent machine's
	// admin mount, or a trusted machine's invitations. A peer that
	// administers this machine does not thereby administer the machines
	// this one does, so a call that arrived through remote admin is not
	// carried on to them (decision BF's single hop).
	if _, remote := peering.CallerFromContext(ctx); remote {
		return nil, connect.NewError(connect.CodePermissionDenied, sharing.ErrRemoteCaller)
	}

	if !s.peers.SelfTrusted() {
		return nil, connect.NewError(connect.CodePermissionDenied, errors.New(
			"an agent machine shares no folders: a trusted machine shares its folders with it"))
	}

	f, err := s.folderByID(ctx, req.GetFolderId())
	if err != nil {
		return nil, err
	}

	p, err := s.sharing.Peer(ctx, req.GetPeerId())
	if err != nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, err)
	}

	members, err := s.sync.FolderPeers(ctx, f.FolderID)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	if _, has := members[p.ID]; has {
		return nil, connect.NewError(connect.CodeAlreadyExists, fmt.Errorf("%s: %w", p.Name, sharing.ErrAlreadyShared))
	}

	// A folder that is seeding here has not caught up yet: what it would
	// hand on as "our copy" is the copy that is about to lose.
	_, seeding, err := s.sync.Seed(ctx, f.FolderID)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	if seeding {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New(
			"the folder is still seeding on this machine; share it once it has caught up"))
	}

	path := req.GetPath()
	if path == "" {
		path = sharing.SuggestedPath(f.Path)
	}

	mirror := req.GetSeed() && req.GetMirror()

	if !p.Trusted {
		join := localv1.JoinFolderRequest{FolderId: f.FolderID, Path: path, Mirror: mirror}
		if req.GetSeed() {
			join.SeedFrom = s.peers.ID()
		}

		joined, err := s.sharing.JoinRemote(ctx, p, &join)
		if err != nil {
			return nil, connect.NewError(connect.CodeOf(err), err)
		}

		s.logger.Info("shared a parent folder with an agent machine",
			"folder_id", f.FolderID, "peer", p.Name, "path", joined.GetPath(), "seed", req.GetSeed())

		// The agent machine's first scan starts at once; the streams
		// with it are opened again so that its hello lists the folder.
		s.sync.Wake()

		return &localv1.ShareFolderResponse{Joined: true, Path: joined.GetPath()}, nil
	}

	err = s.sharing.SendInvite(ctx, p, &peerv1.InviteRequest{
		FolderId: f.FolderID, Label: folderLabel(f.Path), SuggestedPath: path,
		Seed: req.GetSeed(), Mirror: mirror,
	})
	if err != nil {
		return nil, connect.NewError(connect.CodeOf(err), err)
	}

	s.logger.Info("invited a trusted machine to a parent folder", "folder_id", f.FolderID, "peer", p.Name)

	return &localv1.ShareFolderResponse{}, nil
}

// WithdrawInvite implements localv1connect.FolderServiceHandler.
func (s *FolderService) WithdrawInvite(
	ctx context.Context, req *localv1.WithdrawInviteRequest,
) (*localv1.WithdrawInviteResponse, error) {
	err := s.sharing.WithdrawInvite(ctx, req.GetFolderId(), req.GetPeerId())
	if err != nil {
		return nil, connect.NewError(connect.CodeUnavailable, err)
	}

	return &localv1.WithdrawInviteResponse{}, nil
}

// ListInvites implements localv1connect.FolderServiceHandler.
func (s *FolderService) ListInvites(
	ctx context.Context, _ *localv1.ListInvitesRequest,
) (*localv1.ListInvitesResponse, error) {
	invites, err := s.sharing.Invites(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	var res localv1.ListInvitesResponse

	for _, in := range invites {
		pi := localv1.Invite{
			FolderId: in.FolderID, FromPeer: in.From, Label: in.Label,
			SuggestedPath: in.SuggestedPath, Seed: in.Seed, Mirror: in.Mirror,
			Received: timestamppb.New(in.Received),
		}

		p, err := s.peers.Store().Get(ctx, in.From)
		if err == nil {
			pi.FromName = p.Name
		}

		res.Invites = append(res.Invites, &pi)
	}

	return &res, nil
}

// AcceptInvite implements localv1connect.FolderServiceHandler.
func (s *FolderService) AcceptInvite(
	ctx context.Context, req *localv1.AcceptInviteRequest,
) (*localv1.AcceptInviteResponse, error) {
	in, err := s.sharing.TakeInvite(ctx, req.GetFolderId(), req.GetFromPeer())
	if errors.Is(err, sharing.ErrNoInvite) {
		return nil, connect.NewError(connect.CodeNotFound, err)
	}

	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	path := req.GetPath()
	if path == "" {
		path = in.SuggestedPath
	}

	from := ""
	if in.Seed {
		from = in.From
	}

	f, err := s.join(ctx, in.FolderID, path, from, in.Mirror)
	if err != nil {
		// Still there to accept at another path.
		rerr := s.sharing.RestoreInvite(context.WithoutCancel(ctx), in)
		if rerr != nil {
			s.logger.Warn("put an invitation back", "folder_id", in.FolderID, "err", rerr)
		}

		return nil, err
	}

	return &localv1.AcceptInviteResponse{Folder: f}, nil
}

// DeclineInvite implements localv1connect.FolderServiceHandler.
func (s *FolderService) DeclineInvite(
	ctx context.Context, req *localv1.DeclineInviteRequest,
) (*localv1.DeclineInviteResponse, error) {
	err := s.sharing.Decline(ctx, req.GetFolderId(), req.GetFromPeer())
	if errors.Is(err, sharing.ErrNoInvite) {
		return nil, connect.NewError(connect.CodeNotFound, err)
	}

	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	return &localv1.DeclineInviteResponse{}, nil
}

// EndSeed implements localv1connect.FolderServiceHandler.
func (s *FolderService) EndSeed(
	ctx context.Context, req *localv1.EndSeedRequest,
) (*localv1.EndSeedResponse, error) {
	err := s.sync.EndSeed(ctx, req.GetFolderId())
	if errors.Is(err, index.ErrNotFound) {
		return nil, connect.NewError(connect.CodeNotFound, err)
	}

	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	return &localv1.EndSeedResponse{}, nil
}

// folderLabel is what a folder is called on this machine: its base name.
func folderLabel(dir string) string {
	return filepath.Base(dir)
}
