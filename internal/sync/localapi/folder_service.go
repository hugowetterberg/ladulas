package localapi

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"connectrpc.com/connect"
	"github.com/hugowetterberg/ladulas/internal/sync/activity"
	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1/localv1connect"
	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/scanner"
)

var folderIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// FolderService implements localv1connect.FolderServiceHandler.
type FolderService struct {
	ix       *index.Index
	scanner  *scanner.Scanner
	activity *activity.Manager
	sync     *filesync.Engine
	logger   *slog.Logger
}

var _ localv1connect.FolderServiceHandler = (*FolderService)(nil)

// NewFolderService creates the service.
func NewFolderService(
	ix *index.Index, sc *scanner.Scanner, act *activity.Manager, engine *filesync.Engine,
	logger *slog.Logger,
) *FolderService {
	return &FolderService{
		ix: ix, scanner: sc, activity: act, sync: engine, logger: logger,
	}
}

// Close releases the service. The first scan of a new folder is the sync
// engine's, which stops it when it closes.
func (s *FolderService) Close() {}

// AddFolder implements localv1connect.FolderServiceHandler.
func (s *FolderService) AddFolder(
	ctx context.Context, req *localv1.AddFolderRequest,
) (*localv1.AddFolderResponse, error) {
	dir, err := resolveDir(req.GetPath(), false)
	if err != nil {
		return nil, err
	}

	id, err := newFolderID()
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	f, err := s.register(ctx, id, dir)
	if err != nil {
		return nil, err
	}

	return &localv1.AddFolderResponse{Folder: folderProto(f)}, nil
}

// JoinFolder implements localv1connect.FolderServiceHandler.
func (s *FolderService) JoinFolder(
	ctx context.Context, req *localv1.JoinFolderRequest,
) (*localv1.JoinFolderResponse, error) {
	id := req.GetFolderId()
	if !folderIDPattern.MatchString(id) {
		return nil, connect.NewError(connect.CodeInvalidArgument,
			fmt.Errorf("%q is not a folder ID", id))
	}

	dir, err := resolveDir(req.GetPath(), true)
	if err != nil {
		return nil, err
	}

	f, err := s.register(ctx, id, dir)
	if err != nil {
		return nil, err
	}

	return &localv1.JoinFolderResponse{Folder: folderProto(f)}, nil
}

// register adds the folder, unless it overlaps one that exists, and tells
// the daemon about it.
func (s *FolderService) register(ctx context.Context, id, dir string) (index.Folder, error) {
	folders, err := s.ix.Folders(ctx)
	if err != nil {
		return index.Folder{}, connect.NewError(connect.CodeInternal, err)
	}

	for _, f := range folders {
		switch {
		case f.FolderID == id && f.Path == dir:
			return f, nil
		case f.FolderID == id:
			return index.Folder{}, connect.NewError(connect.CodeAlreadyExists,
				fmt.Errorf("folder %s is already at %s", id, f.Path))
		case within(f.Path, dir) || within(dir, f.Path):
			return index.Folder{}, connect.NewError(connect.CodeAlreadyExists,
				fmt.Errorf("%s overlaps the parent folder %s", dir, f.Path))
		}
	}

	err = checkSyncthing(dir)
	if err != nil {
		return index.Folder{}, err
	}

	err = scanner.PrepareFolder(dir)
	if err != nil {
		return index.Folder{}, connect.NewError(connect.CodeFailedPrecondition, err)
	}

	f, err := s.ix.AddFolder(ctx, id, dir)
	if err != nil {
		return index.Folder{}, connect.NewError(connect.CodeInternal, err)
	}

	err = s.activity.SyncFolders(ctx)
	if err != nil {
		return index.Folder{}, connect.NewError(connect.CodeInternal, err)
	}

	// The engine scans a new folder at once, and syncs it once the
	// scan is done (see filesync.Engine.FolderReady).
	s.sync.Wake()

	return f, nil
}

// SyncthingMarker is the file or directory Syncthing keeps at the root of
// every folder it syncs. Syncthing stops syncing a folder whose marker is
// gone, so its absence is what shows that ladulas-sync may take the tree over.
const SyncthingMarker = ".stfolder"

// ErrSyncthingFolder is returned for a directory that Syncthing still
// manages: two sync engines on one tree would undo each other's changes.
var ErrSyncthingFolder = errors.New("syncthing still manages the folder")

// checkSyncthing refuses a directory that Syncthing still manages: the
// directory itself, an ancestor or one of its projects has a .stfolder
// marker.
func checkSyncthing(dir string) error {
	var found []string

	marked := func(d string) error {
		m := filepath.Join(d, SyncthingMarker)

		_, err := os.Lstat(m)

		switch {
		case err == nil:
			found = append(found, m)
		case !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, fs.ErrPermission):
			return connect.NewError(connect.CodeFailedPrecondition, err)
		}

		return nil
	}

	for d := dir; ; d = filepath.Dir(d) {
		err := marked(d)
		if err != nil {
			return err
		}

		if filepath.Dir(d) == d {
			break
		}
	}

	children, err := os.ReadDir(dir)
	if err != nil {
		return connect.NewError(connect.CodeFailedPrecondition, err)
	}

	for _, c := range children {
		if !c.IsDir() {
			continue
		}

		err := marked(filepath.Join(dir, c.Name()))
		if err != nil {
			return err
		}
	}

	if len(found) == 0 {
		return nil
	}

	return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(
		"%w: found %s. Stop syncing it in Syncthing (remove the folder there, "+
			"on every machine), then delete the marker and try again; "+
			"Syncthing will not sync a folder whose marker is gone",
		ErrSyncthingFolder, strings.Join(found, ", ")))
}

// ListFolders implements localv1connect.FolderServiceHandler.
func (s *FolderService) ListFolders(
	ctx context.Context, _ *localv1.ListFoldersRequest,
) (*localv1.ListFoldersResponse, error) {
	folders, err := s.ix.Folders(ctx)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}

	var res localv1.ListFoldersResponse

	for _, f := range folders {
		res.Folders = append(res.Folders, folderProto(f))
	}

	return &res, nil
}

// OptOutProject implements localv1connect.FolderServiceHandler.
func (s *FolderService) OptOutProject(
	ctx context.Context, req *localv1.OptOutProjectRequest,
) (*localv1.OptOutProjectResponse, error) {
	err := s.sync.OptOut(ctx, req.GetFolderId(), req.GetProject())
	if err != nil {
		return nil, projectError(err)
	}

	return &localv1.OptOutProjectResponse{}, nil
}

// OptInProject implements localv1connect.FolderServiceHandler.
func (s *FolderService) OptInProject(
	ctx context.Context, req *localv1.OptInProjectRequest,
) (*localv1.OptInProjectResponse, error) {
	err := s.sync.OptIn(ctx, req.GetFolderId(), req.GetProject())
	if err != nil {
		return nil, projectError(err)
	}

	return &localv1.OptInProjectResponse{}, nil
}

// PauseProject implements localv1connect.FolderServiceHandler.
func (s *FolderService) PauseProject(
	ctx context.Context, req *localv1.PauseProjectRequest,
) (*localv1.PauseProjectResponse, error) {
	err := s.sync.Pause(ctx, req.GetFolderId(), req.GetProject())
	if err != nil {
		return nil, projectError(err)
	}

	return &localv1.PauseProjectResponse{}, nil
}

// ResumeProject implements localv1connect.FolderServiceHandler.
func (s *FolderService) ResumeProject(
	ctx context.Context, req *localv1.ResumeProjectRequest,
) (*localv1.ResumeProjectResponse, error) {
	err := s.sync.Resume(ctx, req.GetFolderId(), req.GetProject())
	if err != nil {
		return nil, projectError(err)
	}

	return &localv1.ResumeProjectResponse{}, nil
}

func projectError(err error) error {
	if errors.Is(err, index.ErrNotFound) {
		return connect.NewError(connect.CodeNotFound, err)
	}

	if errors.Is(err, filesync.ErrOptedOut) {
		return connect.NewError(connect.CodeFailedPrecondition, err)
	}

	return connect.NewError(connect.CodeInternal, err)
}

func folderProto(f index.Folder) *localv1.Folder {
	return &localv1.Folder{FolderId: f.FolderID, Path: f.Path}
}

// resolveDir makes a path absolute and resolves its symlinks, so that
// overlap between folders is judged on the real tree. With create, a
// missing directory is made.
func resolveDir(p string, create bool) (string, error) {
	if !filepath.IsAbs(p) {
		return "", connect.NewError(connect.CodeInvalidArgument,
			fmt.Errorf("the path %q is not absolute", p))
	}

	p = filepath.Clean(p)

	if create {
		err := os.MkdirAll(p, 0o755)
		if err != nil {
			return "", connect.NewError(connect.CodeFailedPrecondition, err)
		}
	}

	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", connect.NewError(connect.CodeInvalidArgument, err)
	}

	info, err := os.Stat(resolved)
	if err != nil {
		return "", connect.NewError(connect.CodeInvalidArgument, err)
	}

	if !info.IsDir() {
		return "", connect.NewError(connect.CodeInvalidArgument,
			fmt.Errorf("%s is not a directory", p))
	}

	return resolved, nil
}

// within reports whether p is dir or below it.
func within(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, "/")+"/")
}

func newFolderID() (string, error) {
	b := make([]byte, 10)

	_, err := rand.Read(b)
	if err != nil {
		return "", fmt.Errorf("generate folder ID: %w", err)
	}

	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b)), nil
}
