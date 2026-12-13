package filesync

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
	"github.com/hugowetterberg/ladulas/internal/sync/treefs"
)

// The root project (pathsafe.RootProject) holds the files and symlinks
// lying directly in a parent folder. Its directory is the parent folder
// itself, where every directory is a project of its own, so it is flat,
// and every place that would reach through it into the folder is closed:
//
//   - an entry a peer sends for it must be a single, unreserved name, and
//     never a directory;
//   - a file is served from it only under such a name, so that a peer
//     cannot read a project through it, one this machine opted out of or
//     paused included;
//   - it is never gone as a whole, never opted out of, and never trashed as
//     a unit.
//
// A name that is a loose file on one machine and a project on another is
// settled the same way on both: **the directory wins**. A peer's project
// arriving where a loose file has its name moves the file aside, under a
// conflict name, as a root entry of its own; a peer's loose file arriving
// where a directory has its name is not written here.

// ErrRootProject is returned for what cannot be done to the root project
// as a whole, such as opting out of it.
var ErrRootProject = errors.New("the parent folder's own files cannot be opted out of: pause them instead")

// rootRefuses says whether an entry of the root project a peer sent is
// skipped, and the conflict to record when a directory here has its name.
func (ap *applier) rootRefuses(r Entry) (bool, *Conflict) {
	if pathsafe.CheckRootEntry(r.Path) != nil || r.Kind == index.Dir {
		return true, nil
	}

	st, err := ap.dirs.parent.Lstat(r.Path)
	if err != nil || !st.IsDir() {
		return false, nil
	}

	// A project here has the name. The peer keeps its file; there is
	// nothing to keep of a deletion.
	if r.Deleted {
		return true, nil
	}

	c := ap.resolvedConflict(r, ConflictDirFile, r.ModifiedBy, ap.e.self)

	return true, &c
}

// fileInPlaceOfProject moves a loose file aside where a peer's project
// needs its name for a directory. The file stays a root entry, under a
// conflict name, and the root project is scanned to record the move.
func (ap *applier) fileInPlaceOfProject(ctx context.Context) error {
	name := ap.b.ref.Project.Name

	st, err := ap.dirs.parent.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) || (err == nil && st.IsDir()) {
		return nil
	}

	if err != nil {
		return err //nolint:wrapcheck // a path error already
	}

	now := time.Now()
	c := Conflict{
		ID: newID(), folder: ap.b.ref.Folder.ID, Project: pathsafe.RootProject,
		Path: name, Kind: index.File, Reason: ConflictDirFile,
		LoserPeer: ap.e.self, WinnerPeer: ap.b.peer, Resolved: true, Created: now,
	}

	aside := conflictName(name, c)

	err = treefs.RenameNoReplace(ap.dirs.parent, name, ap.dirs.parent, aside)
	if err != nil {
		return fmt.Errorf("move the loose file %q aside for a project of that name: %w", name, err)
	}

	err = ap.e.st.inTx(ctx, func(tx *sql.Tx) error {
		return putConflict(ctx, tx, c)
	})
	if err != nil {
		return err
	}

	ap.e.log.Info("moved a loose file aside for a peer's project of the same name",
		"folder_id", ap.b.ref.Folder.FolderID, "name", name, "now", aside, "peer", ap.b.peer)

	root, ok, err := ap.e.lookup(ctx, ap.b.ref.Folder.FolderID, pathsafe.RootProject)
	if err == nil && ok {
		ap.e.rescan(ctx, root, "")
	}

	return nil
}
