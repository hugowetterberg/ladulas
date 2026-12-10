package localapi

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"connectrpc.com/connect"
	"github.com/hugowetterberg/ladulas/internal/sync/conflictview"
	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1/localv1connect"
	"github.com/hugowetterberg/ladulas/internal/sync/githold"
	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// ConflictService implements localv1connect.ConflictServiceHandler on top
// of file sync.
type ConflictService struct {
	sync  *filesync.Engine
	index *index.Index
	db    *sql.DB
}

var _ localv1connect.ConflictServiceHandler = (*ConflictService)(nil)

// NewConflictService creates the service. db is the daemon's database,
// which holds the git holds.
func NewConflictService(sync *filesync.Engine, ix *index.Index, db *sql.DB) *ConflictService {
	return &ConflictService{sync: sync, index: ix, db: db}
}

// ListGitHolds implements localv1connect.ConflictServiceHandler.
func (s *ConflictService) ListGitHolds(
	ctx context.Context, _ *localv1.ListGitHoldsRequest,
) (*localv1.ListGitHoldsResponse, error) {
	holds, err := githold.List(ctx, s.db)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	res := localv1.ListGitHoldsResponse{}

	for _, h := range holds {
		res.Holds = append(res.Holds, &localv1.GitHold{
			FolderPath: h.FolderPath,
			Project:    h.Project,
			Path:       h.Path,
			Peer:       h.Peer,
			Kind:       h.Kind,
			Deleted:    h.Deleted,
			State:      h.State,
			Reason:     h.Reason,
			ReceivedAt: timestamppb.New(h.ReceivedAt),
		})
	}

	declined, err := githold.ListDeclined(ctx, s.db)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	for _, d := range declined {
		res.Declined = append(res.Declined, &localv1.DeclinedGitUpdate{
			FolderId:   d.FolderID,
			Project:    d.Project,
			Path:       d.Path,
			Peer:       d.Peer,
			PeerName:   d.PeerName,
			Reason:     d.Reason,
			DeclinedAt: timestamppb.New(d.DeclinedAt),
		})
	}

	return &res, nil
}

// ListConflicts implements localv1connect.ConflictServiceHandler.
func (s *ConflictService) ListConflicts(
	ctx context.Context, req *localv1.ListConflictsRequest,
) (*localv1.ListConflictsResponse, error) {
	list, err := s.sync.Conflicts(ctx, req.GetIncludeResolved())
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	res := localv1.ListConflictsResponse{}

	for _, c := range list {
		res.Conflicts = append(res.Conflicts, conflictProto(c))
	}

	return &res, nil
}

// ResolveConflict implements localv1connect.ConflictServiceHandler.
func (s *ConflictService) ResolveConflict(
	ctx context.Context, req *localv1.ResolveConflictRequest,
) (*localv1.ResolveConflictResponse, error) {
	var how filesync.Resolution

	switch req.GetResolution() {
	case localv1.ConflictResolution_CONFLICT_RESOLUTION_KEEP_CURRENT:
		how = filesync.KeepCurrent
	case localv1.ConflictResolution_CONFLICT_RESOLUTION_RESTORE_LOSER:
		how = filesync.RestoreLoser
	case localv1.ConflictResolution_CONFLICT_RESOLUTION_KEEP_BOTH:
		how = filesync.KeepBoth
	case localv1.ConflictResolution_CONFLICT_RESOLUTION_UNSPECIFIED:
		fallthrough
	default:
		return nil, connect.NewError(connect.CodeInvalidArgument,
			errors.New("choose a resolution"))
	}

	written, err := s.sync.ResolveConflict(ctx, req.GetId(), how)
	if errors.Is(err, index.ErrNotFound) {
		return nil, connect.NewError(connect.CodeNotFound, err)
	}

	if err != nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, err)
	}

	return &localv1.ResolveConflictResponse{Written: written}, nil
}

func conflictProto(c filesync.Conflict) *localv1.Conflict {
	return &localv1.Conflict{
		Id:         c.ID,
		FolderId:   c.FolderID,
		Project:    c.Project,
		Path:       c.Path,
		Reason:     c.Reason,
		Stored:     c.Stored,
		LoserPeer:  c.LoserPeer,
		WinnerPeer: c.WinnerPeer,
		Resolved:   c.Resolved,
		Created:    timestamppb.New(c.Created),
		Kind:       string(c.Kind),
	}
}

// GetConflict implements localv1connect.ConflictServiceHandler.
func (s *ConflictService) GetConflict(
	ctx context.Context, req *localv1.GetConflictRequest,
) (*localv1.GetConflictResponse, error) {
	all, err := s.sync.Conflicts(ctx, true)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	c, err := uniqueByID(all, req.GetId(), func(c filesync.Conflict) string { return c.ID }, "conflict")
	if err != nil {
		return nil, err
	}

	folders, err := s.index.Folders(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	idx := slices.IndexFunc(folders, func(f index.Folder) bool { return f.FolderID == c.FolderID })
	if idx < 0 {
		return nil, connect.NewError(connect.CodeNotFound,
			fmt.Errorf("parent folder %s is gone", c.FolderID))
	}

	f := folders[idx]

	detail, err := conflictview.Read(ctx, s.sync, f, c, 0)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	return &localv1.GetConflictResponse{
		Conflict:    conflictProto(c),
		Current:     versionProto(detail.Current),
		Loser:       versionProto(detail.Loser),
		Diff:        detail.Diff,
		Truncated:   detail.Truncated,
		CurrentPath: filepath.Join(f.Path, c.Project, filepath.FromSlash(c.Path)),
	}, nil
}

func versionProto(v conflictview.Version) *localv1.ConflictVersion {
	return &localv1.ConflictVersion{
		Exists:        v.Exists,
		Kind:          v.Kind,
		Size:          v.Size,
		Binary:        v.Binary,
		Blake3:        v.Hash,
		SymlinkTarget: v.Target,
	}
}

// uniqueByID finds the item whose ID is id, or the only one whose ID
// starts with it.
func uniqueByID[T any](items []T, id string, key func(T) string, what string) (T, error) {
	var zero T

	if id == "" {
		return zero, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("give a %s ID", what))
	}

	var found []T

	for _, it := range items {
		k := key(it)
		if k == id {
			return it, nil
		}

		if strings.HasPrefix(k, id) {
			found = append(found, it)
		}
	}

	switch len(found) {
	case 0:
		return zero, connect.NewError(connect.CodeNotFound, fmt.Errorf("no %s %q", what, id))
	case 1:
		return found[0], nil
	default:
		return zero, connect.NewError(connect.CodeInvalidArgument,
			fmt.Errorf("%s ID prefix %q is ambiguous", what, id))
	}
}
