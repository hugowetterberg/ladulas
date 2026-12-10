package localapi

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"

	"connectrpc.com/connect"
	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1/localv1connect"
	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// TrashService implements localv1connect.TrashServiceHandler on top of
// file sync.
type TrashService struct {
	sync  *filesync.Engine
	index *index.Index
}

var _ localv1connect.TrashServiceHandler = (*TrashService)(nil)

// NewTrashService creates the service.
func NewTrashService(sync *filesync.Engine, ix *index.Index) *TrashService {
	return &TrashService{sync: sync, index: ix}
}

// ListTrash implements localv1connect.TrashServiceHandler.
func (s *TrashService) ListTrash(
	ctx context.Context, req *localv1.ListTrashRequest,
) (*localv1.ListTrashResponse, error) {
	items, err := s.sync.Trash(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	paths, err := s.folderPaths(ctx)
	if err != nil {
		return nil, err
	}

	var res localv1.ListTrashResponse

	for _, t := range items {
		if req.GetFolderId() != "" && t.FolderID != req.GetFolderId() {
			continue
		}

		if req.GetProject() != "" && t.Project != req.GetProject() {
			continue
		}

		res.Items = append(res.Items, trashProto(t, paths))
	}

	return &res, nil
}

// RestoreTrash implements localv1connect.TrashServiceHandler.
func (s *TrashService) RestoreTrash(
	ctx context.Context, req *localv1.RestoreTrashRequest,
) (*localv1.RestoreTrashResponse, error) {
	items, err := s.sync.Trash(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	t, err := uniqueByID(items, req.GetId(), func(t filesync.TrashItem) string { return t.ID }, "trash item")
	if err != nil {
		return nil, err
	}

	err = s.sync.RestoreTrash(ctx, t.ID)

	switch {
	case errors.Is(err, fs.ErrExist):
		return nil, connect.NewError(connect.CodeAlreadyExists, err)
	case errors.Is(err, index.ErrNotFound):
		return nil, connect.NewError(connect.CodeNotFound, err)
	case err != nil:
		return nil, connect.NewError(connect.CodeFailedPrecondition, err)
	}

	paths, err := s.folderPaths(ctx)
	if err != nil {
		return nil, err
	}

	return &localv1.RestoreTrashResponse{RestoredPath: trashProto(t, paths).GetRestorePath()}, nil
}

func (s *TrashService) folderPaths(ctx context.Context) (map[string]string, error) {
	folders, err := s.index.Folders(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	out := make(map[string]string, len(folders))

	for _, f := range folders {
		out[f.FolderID] = f.Path
	}

	return out, nil
}

func trashProto(t filesync.TrashItem, paths map[string]string) *localv1.TrashItem {
	out := localv1.TrashItem{
		Id:       t.ID,
		FolderId: t.FolderID,
		Project:  t.Project,
		Path:     t.Path,
		Kind:     string(t.Kind),
		Size:     t.Size,
		Reason:   t.Reason,
		Peer:     t.Peer,
		Trashed:  timestamppb.New(t.Trashed),
		Expires:  timestamppb.New(t.Trashed.Add(filesync.DefaultTrashRetention)),
	}

	if p, ok := paths[t.FolderID]; ok {
		out.RestorePath = filepath.Join(p, t.Project, filepath.FromSlash(t.Path))
	}

	return &out
}
