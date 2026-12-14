package filesync

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"github.com/hugowetterberg/ladulas/internal/sync/identity"
	"io/fs"
	"path"
	"strings"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
	"github.com/hugowetterberg/ladulas/internal/sync/treefs"
)

// partialRetention is how long the temporary file of an interrupted large
// transfer is kept for the transfer to resume.
const partialRetention = 7 * 24 * time.Hour

// projectByID finds a project and its parent folder.
func (e *Engine) projectByID(ctx context.Context, id int64) (projectRef, error) {
	var ref projectRef

	err := e.opts.DB.QueryRowContext(ctx, `
SELECT p.id, p.folder, p.name, f.folder_id, f.path
FROM project p JOIN parent_folder f ON f.id = p.folder WHERE p.id = ?`, id).Scan(
		&ref.Project.ID, &ref.Folder.ID, &ref.Project.Name,
		&ref.Folder.FolderID, &ref.Folder.Path)
	if err != nil {
		return ref, fmt.Errorf("read project %d: %w", id, err)
	}

	ref.Project.Folder = ref.Folder.ID

	return ref, nil
}

func (e *Engine) folderByRow(ctx context.Context, id int64) (index.Folder, error) {
	folders, err := e.ix.Folders(ctx)
	if err != nil {
		return index.Folder{}, err //nolint:wrapcheck // already descriptive
	}

	for _, f := range folders {
		if f.ID == id {
			return f, nil
		}
	}

	return index.Folder{}, fmt.Errorf("%w: parent folder %d", index.ErrNotFound, id)
}

// openAt opens the directory holding a path of a project, and returns it
// with the path's last component.
func openAt(dirs *folderDirs, project, p string, create bool) (*treefs.Dir, string, error) {
	proj, err := dirs.parent.OpenDir(project, create)
	if err != nil {
		return nil, "", err //nolint:wrapcheck // a path error already
	}

	defer func() { _ = proj.Close() }()

	dirPath, base := path.Split(p)

	dir, err := proj.OpenDir(strings.TrimSuffix(dirPath, "/"), create)
	if err != nil {
		return nil, "", err //nolint:wrapcheck // a path error already
	}

	return dir, base, nil
}

// Recover settles what a crash left behind, before anything is synced:
// every intent row is compared with what is on disk.
//
//   - The path holds the intended version: the apply got as far as the
//     rename. The filesystem is flushed and the index row committed, as
//     the apply would have done.
//   - The path holds what the index has: the rename never happened. The
//     intent is dropped, and the peer sends the entry again.
//   - The path holds something else: a power loss kept the rename and
//     lost the data. The intent stays, marked to be fetched again; until
//     it has been, what is on disk is never taken for a local edit.
//
// It also empties the temporary directories.
func (e *Engine) Recover(ctx context.Context) error {
	// Sequence numbers never start over (see the index_seq table).
	_, err := e.opts.DB.ExecContext(ctx, `
UPDATE index_seq SET seq = max(seq, CAST(unixepoch('subsec') * 1000000 AS INTEGER))
WHERE id = 1`)
	if err != nil {
		return fmt.Errorf("advance sequence: %w", err)
	}

	intents, err := e.st.intents(ctx)
	if err != nil {
		return err
	}

	byFolder := make(map[int64][]recovering)

	for _, in := range intents {
		ref, err := e.projectByID(ctx, in.Project)
		if err != nil {
			return err
		}

		byFolder[ref.Folder.ID] = append(byFolder[ref.Folder.ID], recovering{in: in, ref: ref})
	}

	folders, err := e.ix.Folders(ctx)
	if err != nil {
		return err //nolint:wrapcheck // already descriptive
	}

	for _, f := range folders {
		dirs, err := openFolderDirs(f)
		if err != nil {
			// Not there now, an unmounted disk for one. Its intents
			// wait for the next start.
			e.log.Warn("cannot recover parent folder", "folder", f.Path, "err", err)

			continue
		}

		err = e.recoverFolder(ctx, dirs, byFolder[f.ID])
		if err == nil {
			err = cleanTmp(dirs)
		}

		dirs.Close()

		if err != nil {
			return fmt.Errorf("recover %s: %w", f.Path, err)
		}
	}

	return nil
}

type recovering struct {
	in  intent
	ref projectRef

	// What recovery decided.
	commit    bool
	refetch   bool
	stat      treefs.Stat
	trash     []TrashItem
	conflicts []Conflict
}

func (e *Engine) recoverFolder(ctx context.Context, dirs *folderDirs, items []recovering) error {
	if len(items) == 0 {
		return nil
	}

	flush := false

	for i := range items {
		r := &items[i]

		err := e.recoverIntent(ctx, dirs, r)
		if err != nil {
			return err
		}

		flush = flush || r.commit || len(r.trash) > 0 || len(r.conflicts) > 0

		e.log.Info("recovered an interrupted apply",
			"project", r.ref.Project.Name, "path", r.in.Entry.Path,
			"applied", r.commit, "fetch_again", r.refetch)
	}

	if flush {
		err := e.dq.Sync(ctx, dirs.dev, dirs.parent)
		if err != nil {
			return fmt.Errorf("flush filesystem: %w", err)
		}
	}

	return e.st.inTx(ctx, func(tx *sql.Tx) error {
		for i := range items {
			r := &items[i]
			project := r.ref.Project.ID
			en := r.in.Entry

			for _, t := range r.trash {
				err := putTrash(ctx, tx, t)
				if err != nil {
					return err
				}
			}

			for _, c := range r.conflicts {
				err := putConflict(ctx, tx, c)
				if err != nil {
					return err
				}
			}

			switch {
			case r.refetch:
				_, err := tx.ExecContext(ctx, `
UPDATE intent SET state = ?, tmp_name = '' WHERE project = ? AND path = ?`,
					intentRefetch, project, en.Path)
				if err != nil {
					return fmt.Errorf("mark intent: %w", err)
				}
			case r.commit:
				a := action{remote: en, stat: r.stat}
				changes := []index.Change{{
					Entry:          (&applier{}).indexEntry(&a, time.Now().UnixNano()),
					ContentChanged: true,
				}}

				err := index.ApplyTx(ctx, tx, project, changes)
				if err != nil {
					return fmt.Errorf("update the index: %w", err)
				}

				seq := changes[0].Entry.Seq

				v := en.Version
				if en.ModifiedBy == e.self {
					// A change of this machine's, such as a parent
					// directory it made for a peer's file.
					v = v.With(e.self, counter(seq))
				}

				err = putVersion(ctx, tx, project, en.Path, v, en.ModifiedBy, seq)
				if err != nil {
					return err
				}

				err = deleteIntent(ctx, tx, project, en.Path)
				if err != nil {
					return err
				}
			default:
				err := deleteIntent(ctx, tx, project, en.Path)
				if err != nil {
					return err
				}

				err = touchUnstamped(ctx, tx, project, en.Path)
				if err != nil {
					return err
				}
			}
		}

		return nil
	})
}

func (e *Engine) recoverIntent(ctx context.Context, dirs *folderDirs, r *recovering) error {
	en := r.in.Entry

	if r.in.State == intentRefetch {
		r.refetch = true

		return nil
	}

	var onDisk described

	dir, base, err := openAt(dirs, r.ref.Project.Name, en.Path, false)

	switch {
	case err == nil:
		onDisk, err = describe(dir, base)
		_ = dir.Close()

		if err != nil {
			// Unreadable: not known to be either version.
			r.refetch = true
		}
	case errors.Is(err, fs.ErrNotExist) || errors.Is(err, treefs.ErrNotDir):
	default:
		return err
	}

	local, _, err := e.st.localEntry(ctx, r.ref.Project.ID, en.Path)
	if err != nil {
		return err
	}

	switch {
	case r.refetch:
	case onDisk.matches(&en):
		r.commit = true
		r.stat = onDisk.stat
	case onDisk.matches(local):
		// The rename never happened. What is under the temporary
		// name is the unapplied content.
		if !en.Deleted && r.in.TmpName != "" {
			_ = dirs.tmp.RemoveAll(r.in.TmpName)
		}
	default:
		r.refetch = true
	}

	return e.recoverDisplaced(ctx, dirs, r)
}

// recoverDisplaced accounts for what the interrupted apply displaced. The
// swap leaves it under the intent's temporary name, from where it moves
// to the trash or the conflicts under that name without its suffix, and
// the record of that is only written with the index rows. A crash in
// between leaves the file without its record.
func (e *Engine) recoverDisplaced(ctx context.Context, dirs *folderDirs, r *recovering) error {
	en := r.in.Entry

	if r.in.TmpName == "" {
		return nil
	}

	id := strings.TrimSuffix(r.in.TmpName, tmpSuffix)

	item := TrashItem{
		ID: id, folder: r.ref.Folder.ID, Project: r.ref.Project.Name,
		Path: en.Path, Reason: "overwritten", Peer: r.in.Peer, Trashed: time.Now(),
	}

	if en.Deleted {
		item.Reason = "deleted"
	}

	// Still under the temporary name: it is what the swap displaced, or
	// cannot be told from it. It is kept.
	d, err := describe(dirs.tmp, r.in.TmpName)
	if err == nil && d.exists {
		err := treefs.Rename(dirs.tmp, r.in.TmpName, dirs.trash, id)
		if err != nil {
			return err //nolint:wrapcheck // a link error already
		}

		item.Kind, item.Hash, item.Size, item.Reason = d.kind, d.hash, d.stat.Size, trashRecovered
		r.trash = append(r.trash, item)

		return nil
	}

	// Moved to the trash already, without a record?
	d, err = describe(dirs.trash, id)
	if err == nil && d.exists {
		known, err := e.st.trashItems(ctx, "WHERE t.id = ?", id)
		if err != nil {
			return err
		}

		if len(known) == 0 {
			item.Kind, item.Hash, item.Size = d.kind, d.hash, d.stat.Size
			r.trash = append(r.trash, item)
		}

		return nil
	}

	// Or kept as a conflict loser?
	d, err = describe(dirs.conflicts, id)
	if err != nil || !d.exists {
		return nil //nolint:nilerr // nothing that can be accounted for
	}

	known, err := e.st.conflicts(ctx, "WHERE c.id = ?", id)
	if err != nil || len(known) > 0 {
		return err
	}

	r.conflicts = append(r.conflicts, Conflict{
		ID: id, folder: r.ref.Folder.ID, Project: r.ref.Project.Name,
		Path: en.Path, Kind: d.kind, Reason: ConflictLocalEdit, Stored: true,
		LoserHash: d.hash, LoserMtimeNS: d.stat.MtimeNS, LoserPeer: e.self,
		WinnerPeer: en.ModifiedBy, Created: time.Now(),
	})

	return nil
}

// cleanTmp removes what is left in a parent folder's temporary directory.
// The files of interrupted large transfers stay for a while, so that the
// transfers can resume.
func cleanTmp(dirs *folderDirs) error {
	names, err := dirs.tmp.ReadNames()
	if err != nil {
		return err //nolint:wrapcheck // a path error already
	}

	cutoff := time.Now().Add(-partialRetention).UnixNano()

	for _, name := range names {
		if strings.HasPrefix(name, partialPrefix) {
			st, err := dirs.tmp.Lstat(name)
			if err == nil && st.MtimeNS > cutoff {
				continue
			}
		}

		err := dirs.tmp.RemoveAll(name)
		if err != nil {
			return err //nolint:wrapcheck // a path error already
		}
	}

	return nil
}

// --- Opting out ------------------------------------------------------

// OptOut stops this machine from storing and serving a project. The local
// copy moves into the trash as a unit, with a single rename; the peers
// keep theirs.
func (e *Engine) OptOut(ctx context.Context, folderID, project string) error {
	if pathsafe.IsRoot(project) {
		return ErrRootProject
	}

	f, ok, err := e.folder(ctx, folderID)
	if err != nil {
		return err
	}

	if !ok {
		return fmt.Errorf("%w: parent folder %s", index.ErrNotFound, folderID)
	}

	p, err := e.ix.Project(ctx, f.ID, project)
	if err != nil {
		return err //nolint:wrapcheck // already descriptive
	}

	out, _, err := e.st.optedOut(ctx, p.ID)
	if err != nil || out {
		return err
	}

	lock := e.projectLock(p.ID)

	lock.Lock()
	defer lock.Unlock()

	dirs, err := openFolderDirs(f)
	if err != nil {
		return err
	}

	defer dirs.Close()

	id := newID()
	now := time.Now()

	err = treefs.Rename(dirs.parent, project, dirs.trash, id)
	if errors.Is(err, fs.ErrNotExist) {
		id = ""
	} else if err != nil {
		return err //nolint:wrapcheck // a link error already
	}

	err = e.st.inTx(ctx, func(tx *sql.Tx) error {
		if id != "" {
			err := putTrash(ctx, tx, TrashItem{
				ID: id, folder: f.ID, Project: project, Kind: index.Dir,
				Reason: "opt-out", Trashed: now,
			})
			if err != nil {
				return err
			}
		}

		_, err := tx.ExecContext(ctx, `
INSERT INTO project_optout(project, trash_id, opted_out_ns) VALUES (?, ?, ?)`,
			p.ID, id, now.UnixNano())
		if err != nil {
			return fmt.Errorf("record opt-out: %w", err)
		}

		// The index of the project goes without tombstones: nothing
		// was deleted as far as the peers are concerned.
		for _, table := range []string{"entry", "entry_version", "intent", "peer_project"} {
			_, err := tx.ExecContext(ctx,
				`DELETE FROM `+table+` WHERE project = ?`, p.ID) //nolint:gosec // table is from a fixed list
			if err != nil {
				return fmt.Errorf("clear %s: %w", table, err)
			}
		}

		return nil
	})
	if err != nil {
		return err
	}

	e.mu.Lock()
	delete(e.floors, p.ID)
	e.mu.Unlock()

	e.log.Info("opted out of project", "folder_id", folderID, "project", project)

	e.closeSessions("a project opt-out changed")

	return nil
}

// OptIn takes part in a project again. If the copy that opting out moved
// to the trash is still there, it is put back first, and merged by hash
// with what the peers have: identical files are in sync as they are, and
// files that differ become ordinary conflicts.
func (e *Engine) OptIn(ctx context.Context, folderID, project string) error {
	if pathsafe.IsRoot(project) {
		return ErrRootProject
	}

	ref, ok, err := e.lookup(ctx, folderID, project)
	if err != nil {
		return err
	}

	if !ok {
		return fmt.Errorf("%w: project %s in folder %s", index.ErrNotFound, project, folderID)
	}

	out, trashID, err := e.st.optedOut(ctx, ref.Project.ID)
	if err != nil || !out {
		return err
	}

	lock := e.projectLock(ref.Project.ID)
	lock.Lock()

	err = e.optIn(ctx, ref, trashID)

	lock.Unlock()

	if err != nil {
		return err
	}

	if e.opts.Scanner != nil {
		_, err := e.opts.Scanner.ScanProject(ctx, ref.Folder, project)
		if err != nil {
			return fmt.Errorf("scan restored project: %w", err)
		}
	}

	e.log.Info("opted back in to project", "folder_id", folderID, "project", project)

	e.closeSessions("a project opt-out changed")

	return nil
}

func (e *Engine) optIn(ctx context.Context, ref projectRef, trashID string) error {
	if trashID != "" {
		dirs, err := openFolderDirs(ref.Folder)
		if err != nil {
			return err
		}

		defer dirs.Close()

		err = treefs.RenameNoReplace(dirs.trash, trashID, dirs.parent, ref.Project.Name)

		switch {
		case err == nil:
			err := e.st.deleteTrash(ctx, trashID)
			if err != nil {
				return err
			}
		case errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrExist):
			// Expired, or a new copy is in the way: nothing to put
			// back.
		default:
			return err //nolint:wrapcheck // a link error already
		}
	}

	_, err := e.opts.DB.ExecContext(ctx,
		`DELETE FROM project_optout WHERE project = ?`, ref.Project.ID)
	if err != nil {
		return fmt.Errorf("clear opt-out: %w", err)
	}

	return nil
}

// OptedOut reports whether this machine opted out of a project.
func (e *Engine) OptedOut(ctx context.Context, folderID, project string) (bool, error) {
	ref, ok, err := e.lookup(ctx, folderID, project)
	if err != nil || !ok {
		return false, err
	}

	out, _, err := e.st.optedOut(ctx, ref.Project.ID)

	return out, err
}

// --- Pausing ---------------------------------------------------------

// ErrOptedOut is returned when pausing a project this machine opted out
// of: there is nothing to pause.
var ErrOptedOut = errors.New("this machine opted out of the project")

// Pause stops syncing a project on this machine, which keeps its copy and
// goes on indexing it. Nothing is sent to the peers or taken from them
// until Resume. The peers keep their copies too, and what they know this
// machine has: tombstones wait for it, and the resume exchanges what
// either side changed meanwhile, with edits to the same file as conflicts.
func (e *Engine) Pause(ctx context.Context, folderID, project string) error {
	ref, ok, err := e.lookup(ctx, folderID, project)
	if err != nil {
		return err
	}

	if !ok {
		return fmt.Errorf("%w: project %s in folder %s", index.ErrNotFound, project, folderID)
	}

	out, _, err := e.st.optedOut(ctx, ref.Project.ID)
	if err != nil {
		return err
	}

	if out {
		return fmt.Errorf("pause %s: %w", project, ErrOptedOut)
	}

	res, err := e.opts.DB.ExecContext(ctx, `
INSERT INTO project_pause(project, paused_ns) VALUES (?, ?)
ON CONFLICT(project) DO NOTHING`, ref.Project.ID, time.Now().UnixNano())
	if err != nil {
		return fmt.Errorf("record pause: %w", err)
	}

	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("record pause: %w", err)
	}

	if n == 0 {
		return nil
	}

	e.log.Info("paused project", "folder_id", folderID, "project", project)

	e.pauseChanged(folderID, project)

	return nil
}

// Resume syncs a project that Pause stopped again.
func (e *Engine) Resume(ctx context.Context, folderID, project string) error {
	ref, ok, err := e.lookup(ctx, folderID, project)
	if err != nil {
		return err
	}

	if !ok {
		return fmt.Errorf("%w: project %s in folder %s", index.ErrNotFound, project, folderID)
	}

	res, err := e.opts.DB.ExecContext(ctx,
		`DELETE FROM project_pause WHERE project = ?`, ref.Project.ID)
	if err != nil {
		return fmt.Errorf("clear pause: %w", err)
	}

	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("clear pause: %w", err)
	}

	if n == 0 {
		return nil
	}

	e.log.Info("resumed project", "folder_id", folderID, "project", project)

	e.pauseChanged(folderID, project)

	return nil
}

// pauseChanged tells the peers and git sync that a project was paused or
// resumed. The peers learn of it from the hello of the next stream.
func (e *Engine) pauseChanged(folderID, project string) {
	e.closeSessions("a project was paused or resumed")

	if e.opts.OnPauseChanged != nil {
		e.opts.OnPauseChanged(folderID, project)
	}

	e.progressed()
}

// Paused reports whether this machine paused a project.
func (e *Engine) Paused(ctx context.Context, folderID, project string) (bool, error) {
	ref, ok, err := e.lookup(ctx, folderID, project)
	if err != nil || !ok {
		return false, err
	}

	return e.st.paused(ctx, ref.Project.ID)
}

// --- Trash -----------------------------------------------------------

// Trash lists what the trash holds, oldest first.
func (e *Engine) Trash(ctx context.Context) ([]TrashItem, error) {
	return e.st.trashItems(ctx, "")
}

// RestoreTrash moves an item from the trash back to where it was. It
// fails with fs.ErrExist if something is there now.
func (e *Engine) RestoreTrash(ctx context.Context, id string) error {
	items, err := e.st.trashItems(ctx, "WHERE t.id = ?", id)
	if err != nil {
		return err
	}

	if len(items) == 0 {
		return fmt.Errorf("%w: trash item %s", index.ErrNotFound, id)
	}

	item := items[0]

	f, err := e.folderByRow(ctx, item.folder)
	if err != nil {
		return err
	}

	dirs, err := openFolderDirs(f)
	if err != nil {
		return err
	}

	defer dirs.Close()

	if item.Path == "" {
		err = treefs.RenameNoReplace(dirs.trash, id, dirs.parent, item.Project)
	} else {
		var (
			dir  *treefs.Dir
			base string
		)

		dir, base, err = openAt(dirs, item.Project, item.Path, true)
		if err != nil {
			return err
		}

		defer func() { _ = dir.Close() }()

		err = treefs.RenameNoReplace(dirs.trash, id, dir, base)
	}

	if err != nil {
		return fmt.Errorf("restore %s/%s: %w", item.Project, item.Path, err)
	}

	err = e.st.deleteTrash(ctx, id)
	if err != nil {
		return err
	}

	e.rescanPath(ctx, f, item.Project, item.Path)

	return nil
}

// rescanPath has the scanner look at the directory holding a path that
// was just put into a tree by hand.
func (e *Engine) rescanPath(ctx context.Context, f index.Folder, project, p string) {
	ref, ok, err := e.lookup(ctx, f.FolderID, project)
	if err != nil || !ok {
		return
	}

	dir := path.Dir(p)
	if dir == "." {
		dir = ""
	}

	e.rescan(ctx, ref, dir)
}

// PurgeTrash deletes the trash items put there before the given time,
// and files in the trash directories that no item accounts for, such as
// what a crash left between a rename and its record.
func (e *Engine) PurgeTrash(ctx context.Context, before time.Time) error {
	folders, err := e.ix.Folders(ctx)
	if err != nil {
		return err //nolint:wrapcheck // already descriptive
	}

	for _, f := range folders {
		dirs, err := openFolderDirs(f)
		if err != nil {
			continue
		}

		err = e.purgeFolderTrash(ctx, f, dirs, before)

		dirs.Close()

		if err != nil {
			return err
		}
	}

	return nil
}

func (e *Engine) purgeFolderTrash(ctx context.Context, f index.Folder, dirs *folderDirs, before time.Time) error {
	items, err := e.st.trashItems(ctx, "WHERE t.folder = ?", f.ID)
	if err != nil {
		return err
	}

	known := make(map[string]bool, len(items))

	for _, item := range items {
		if !item.Trashed.Before(before) {
			known[item.ID] = true

			continue
		}

		err := dirs.trash.RemoveAll(item.ID)
		if err != nil {
			return err //nolint:wrapcheck // a path error already
		}

		err = e.st.deleteTrash(ctx, item.ID)
		if err != nil {
			return err
		}
	}

	names, err := dirs.trash.ReadNames()
	if err != nil {
		return err //nolint:wrapcheck // a path error already
	}

	for _, name := range names {
		if known[name] {
			continue
		}

		st, err := dirs.trash.Lstat(name)
		if err != nil || st.CtimeNS >= before.UnixNano() {
			continue
		}

		err = dirs.trash.RemoveAll(name)
		if err != nil {
			return err //nolint:wrapcheck // a path error already
		}
	}

	return nil
}

// --- Conflicts -------------------------------------------------------

// Resolution is a way to resolve a conflict.
type Resolution int

const (
	// KeepCurrent keeps the version in the tree; the loser moves to the
	// trash.
	KeepCurrent Resolution = iota
	// RestoreLoser puts the loser back in place; the version in the
	// tree moves to the trash.
	RestoreLoser
	// KeepBoth writes the loser next to the file, for a manual merge.
	KeepBoth
)

// Conflicts lists the conflicts, oldest first: only the unresolved ones,
// or all of them.
func (e *Engine) Conflicts(ctx context.Context, includeResolved bool) ([]Conflict, error) {
	if includeResolved {
		return e.st.conflicts(ctx, "")
	}

	return e.st.conflicts(ctx, "WHERE c.resolved = 0")
}

// ConflictLoser opens the kept loser of a conflict for reading.
func (e *Engine) ConflictLoser(ctx context.Context, id string) (fs.File, error) {
	c, f, err := e.conflict(ctx, id)
	if err != nil {
		return nil, err
	}

	if !c.Stored {
		return nil, fmt.Errorf("%w: conflict %s kept no loser", index.ErrNotFound, id)
	}

	dirs, err := openFolderDirs(f)
	if err != nil {
		return nil, err
	}

	defer dirs.Close()

	return dirs.conflicts.OpenFile(id) //nolint:wrapcheck // a path error already
}

func (e *Engine) conflict(ctx context.Context, id string) (Conflict, index.Folder, error) {
	list, err := e.st.conflicts(ctx, "WHERE c.id = ?", id)
	if err != nil {
		return Conflict{}, index.Folder{}, err
	}

	if len(list) == 0 {
		return Conflict{}, index.Folder{}, fmt.Errorf("%w: conflict %s", index.ErrNotFound, id)
	}

	f, err := e.folderByRow(ctx, list[0].folder)

	return list[0], f, err
}

// ResolveConflict resolves a conflict. For KeepBoth it returns the path,
// within the project, the loser was written to.
func (e *Engine) ResolveConflict(ctx context.Context, id string, how Resolution) (string, error) {
	// Whatever came of it, whoever reports the conflicts looks again.
	defer e.signalChanged()

	c, f, err := e.conflict(ctx, id)
	if err != nil {
		return "", err
	}

	if c.Resolved {
		return "", fmt.Errorf("conflict %s is already resolved", id)
	}

	if !c.Stored && how != KeepCurrent {
		return "", fmt.Errorf("conflict %s kept no loser", id)
	}

	dirs, err := openFolderDirs(f)
	if err != nil {
		return "", err
	}

	defer dirs.Close()

	var (
		trash   []TrashItem
		written string
	)

	toTrash := func(from *treefs.Dir, name string) error {
		d, err := describe(from, name)
		if err != nil || !d.exists {
			return err
		}

		tid := newID()

		err = treefs.Rename(from, name, dirs.trash, tid)
		if err != nil {
			return err //nolint:wrapcheck // a link error already
		}

		trash = append(trash, TrashItem{
			ID: tid, folder: f.ID, Project: c.Project, Path: c.Path,
			Kind: d.kind, Hash: d.hash, Size: d.stat.Size,
			Reason: "conflict-resolved", Trashed: time.Now(),
		})

		return nil
	}

	switch how {
	case KeepCurrent:
		if c.Stored {
			err = toTrash(dirs.conflicts, id)
		}
	case RestoreLoser, KeepBoth:
		var (
			dir  *treefs.Dir
			base string
		)

		dir, base, err = openAt(dirs, c.Project, c.Path, true)
		if err != nil {
			return "", err
		}

		defer func() { _ = dir.Close() }()

		if how == KeepBoth {
			name := conflictName(base, c)
			written = path.Join(path.Dir(c.Path), name)
			err = treefs.RenameNoReplace(dirs.conflicts, id, dir, name)

			break
		}

		// Restoring into a name that finds a different entry, on a volume
		// that folds names, would swap that entry out (decision BZ).
		if e.foldsNames(f.FolderID, dirs) {
			real, rerr := realName(dir, base)
			if rerr == nil && real != base {
				return "", fmt.Errorf("resolve conflict %s: %q: %w; rename one of them first, or keep both",
					id, path.Join(path.Dir(c.Path), real), errSpelledOtherwise)
			}
		}

		err = treefs.Exchange(dirs.conflicts, id, dir, base)
		if errors.Is(err, fs.ErrNotExist) {
			err = treefs.RenameNoReplace(dirs.conflicts, id, dir, base)
		} else if err == nil {
			err = toTrash(dirs.conflicts, id)
		}
	}

	if err != nil {
		return "", fmt.Errorf("resolve conflict %s: %w", id, err)
	}

	err = e.st.inTx(ctx, func(tx *sql.Tx) error {
		for _, t := range trash {
			err := putTrash(ctx, tx, t)
			if err != nil {
				return err
			}
		}

		_, err := tx.ExecContext(ctx, `
UPDATE conflict SET resolved = 1, stored = 0, resolved_ns = ? WHERE id = ?`,
			time.Now().UnixNano(), id)
		if err != nil {
			return fmt.Errorf("mark conflict resolved: %w", err)
		}

		return nil
	})
	if err != nil {
		return "", err
	}

	if how != KeepCurrent {
		e.rescanPath(ctx, f, c.Project, c.Path)
	}

	return written, nil
}

// conflictName is the name a loser is written under next to the file:
// "notes.conflict-20261206-153000-ABCDEFG.txt".
func conflictName(base string, c Conflict) string {
	ext := path.Ext(base)
	stem := strings.TrimSuffix(base, ext)

	if stem == "" {
		// A dotfile: ".env" has no stem to put the marker after.
		stem, ext = base, ""
	}

	peer := identity.Short(c.LoserPeer, 7)

	name := fmt.Sprintf("%s.conflict-%s-%s%s", stem,
		c.Created.UTC().Format("20060102-150405"), peer, ext)

	if pathsafe.CheckName(name) != nil {
		return "conflict-" + c.ID
	}

	return name
}
