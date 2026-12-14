package filesync

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/history"
	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
	"github.com/hugowetterberg/ladulas/internal/sync/rules"
	"github.com/hugowetterberg/ladulas/internal/sync/treefs"
	"lukechampine.com/blake3"
)

// Directories inside a parent folder's state directory (pathsafe.StateDir).
const (
	tmpDirName       = "tmp"
	trashDirName     = "trash"
	conflictsDirName = "conflicts"
	// partialPrefix names the temporary file of a large transfer after
	// its content hash, so that an interrupted transfer is found again.
	partialPrefix = "partial-"
	tmpSuffix     = ".tmp"
)

// Failpoints, in the order an apply passes them. A test makes
// Options.Failpoint return an error at one of them to stop the engine
// dead, the way a crash would.
const (
	// FailAfterIntent: the intent rows are committed, nothing has been
	// moved into the tree.
	FailAfterIntent = "after-intent"
	// FailAfterFirstRename: the first path of the batch is in place.
	FailAfterFirstRename = "after-first-rename"
	// FailAfterRename: every path of the batch is in place, and nothing
	// has been flushed.
	FailAfterRename = "after-rename"
	// FailAfterSyncfs: the batch is flushed, and the index rows are not
	// committed.
	FailAfterSyncfs = "after-syncfs"
	// FailAfterCommit: the index rows are committed.
	FailAfterCommit = "after-commit"
)

// ErrCrashed is returned by everything once a failpoint has stopped the
// engine.
var ErrCrashed = errors.New("sync engine stopped at a failpoint")

// projectRef is a project together with its parent folder.
type projectRef struct {
	Folder  index.Folder
	Project index.Project
}

// batch is one IndexUpdate from a peer, to be applied as a unit.
type batch struct {
	ref     projectRef
	peer    string
	indexID string
	entries []Entry
	upTo    int64
	// ackSnapshot is how far the peer had applied this machine's index
	// of the project when it sent the batch: what it has seen.
	ackSnapshot int64
	// projectGone: the peer's project directory no longer exists.
	projectGone bool
	// barrier, when set, makes this no batch at all but a mark in the
	// queue: the worker calls it once everything before it is applied.
	barrier barrier
}

// fetchItem is a file whose content has to come from the peer.
type fetchItem struct {
	Entry Entry
	// Local is the live local file at the same path, if any, whose
	// chunks a large transfer can reuse.
	Local *Entry
	// TmpName is the name in the temporary directory the verified
	// content is written to.
	TmpName string
	// Unavailable is set when the peer no longer has the content.
	Unavailable bool
}

// fetcher gets file content from the peer a batch came from.
type fetcher interface {
	fetch(ctx context.Context, ref projectRef, dirs *folderDirs, items []*fetchItem) error
}

type opKind int

const (
	// opSkip: nothing to do.
	opSkip opKind = iota
	// opVersion: the local entry stays as it is and gets a new version.
	opVersion
	// opApply: the peer's version goes into the tree.
	opApply
)

type action struct {
	remote Entry
	local  *Entry
	op     opKind

	// version and modifiedBy are what is committed. With bump, this
	// machine's counter is set to the entry's new sequence number: the
	// result is a change of this machine's.
	version    Version
	modifiedBy string
	bump       bool

	// force: the path is being fetched again after a crash, and whatever
	// is displaced is discarded into the trash, not kept as a local edit.
	force bool
	// loser: the local version lost a conflict, and what is displaced is
	// kept as the conflict's loser.
	loser bool
	// implicit: a parent directory no index entry announced.
	implicit bool
	// children are the tracked entries below a directory that is about
	// to be removed.
	children map[string]Entry
	// unit: a .git directory the peer deleted. It goes to the trash in
	// one piece, whatever is in it: its content is not replicated as
	// files, so there is nothing in it the peer could have seen.
	unit bool

	tmpName   string
	hasIntent bool
	// held: an agent machine's update to git configuration, fetched and
	// recorded rather than applied (decision BJ); op is opSkip.
	held bool
	// caseClash: the live path here that this new path folds onto, on a
	// volume that cannot hold both (decision BZ). Fetched and kept as a
	// conflict rather than applied; op is opSkip.
	caseClash string
	// unavailable: the peer no longer had the content to send.
	unavailable bool
	// done: the tree holds the version.
	done bool
	stat treefs.Stat
	// rescan: something untracked was found; the scanner should look.
	rescan bool
	// seed: a seeding folder's local version lost to the peer's.
	seed bool

	trash     []TrashItem
	conflicts []Conflict
}

// folderDirs holds the open directories an apply works in.
type folderDirs struct {
	parent    *treefs.Dir
	tmp       *treefs.Dir
	trash     *treefs.Dir
	conflicts *treefs.Dir
	dev       uint64
}

func openFolderDirs(folder index.Folder) (*folderDirs, error) {
	parent, err := treefs.Open(folder.Path)
	if err != nil {
		return nil, fmt.Errorf("open parent folder: %w", err)
	}

	d := folderDirs{parent: parent}

	// The state directory marks the folder as really being there: an
	// unmounted disk must not be filled with a peer's files. psync's name
	// for it is used until the folder is migrated (decision BN).
	stateName := pathsafe.ChooseStateDir(func(name string) bool {
		st, err := parent.Lstat(name)

		return err == nil && st.IsDir()
	})
	if stateName == "" {
		d.Close()

		return nil, fmt.Errorf("parent folder is not prepared: no %s directory", pathsafe.StateDir)
	}

	state, err := parent.OpenDir(stateName, false)
	if err != nil {
		d.Close()

		return nil, fmt.Errorf("parent folder is not prepared: %w", err)
	}

	defer func() { _ = state.Close() }()

	st, err := state.Lstat(".")
	if err != nil {
		d.Close()

		return nil, err //nolint:wrapcheck // a path error already
	}

	d.dev = st.Dev

	for name, target := range map[string]**treefs.Dir{
		tmpDirName: &d.tmp, trashDirName: &d.trash, conflictsDirName: &d.conflicts,
	} {
		err := state.Mkdir(name, 0o700)
		if err != nil && !errors.Is(err, fs.ErrExist) {
			d.Close()

			return nil, err //nolint:wrapcheck // a path error already
		}

		*target, err = state.OpenDir(name, false)
		if err != nil {
			d.Close()

			return nil, err //nolint:wrapcheck // a path error already
		}
	}

	return &d, nil
}

func (d *folderDirs) Close() {
	for _, dir := range []*treefs.Dir{d.parent, d.tmp, d.trash, d.conflicts} {
		if dir != nil {
			_ = dir.Close()
		}
	}
}

// hashFile hashes an open file from its start.
func hashFile(f io.Reader) ([]byte, int64, error) {
	h := blake3.New(hashSize, nil)

	n, err := io.Copy(h, f)
	if err != nil {
		return nil, 0, fmt.Errorf("hash file: %w", err)
	}

	return h.Sum(nil), n, nil
}

// described is what is at a path on disk.
type described struct {
	exists bool
	kind   index.Kind
	hash   []byte
	target string
	stat   treefs.Stat
}

// matches reports whether what is on disk has the content of e.
func (d described) matches(e *Entry) bool {
	if e == nil || e.Deleted {
		return !d.exists
	}

	if !d.exists || d.kind != e.Kind {
		return false
	}

	switch e.Kind {
	case index.File:
		return bytes.Equal(d.hash, e.Hash)
	case index.Symlink:
		return d.target == e.Target
	case index.Dir:
		return true
	default:
		return true
	}
}

// describe reads what is at name in dir: its kind, and the hash of a file
// or the target of a symlink.
func describe(dir *treefs.Dir, name string) (described, error) {
	st, err := dir.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return described{}, nil
	}

	if err != nil {
		return described{}, err //nolint:wrapcheck // a path error already
	}

	d := described{exists: true, stat: st}

	switch {
	case st.IsDir():
		d.kind = index.Dir
	case st.Mode&fs.ModeSymlink != 0:
		d.kind = index.Symlink

		d.target, err = dir.Readlink(name)
		if err != nil {
			return described{}, err //nolint:wrapcheck // a path error already
		}
	case st.Mode.IsRegular():
		d.kind = index.File

		f, err := dir.OpenFile(name)
		if err != nil {
			return described{}, err //nolint:wrapcheck // a path error already
		}

		d.hash, _, err = hashFile(f)
		_ = f.Close()

		if err != nil {
			return described{}, err
		}
	default:
		return described{}, fmt.Errorf("%s/%s: %w", dir.Name(), name, pathsafe.ErrNotRegular)
	}

	return d, nil
}

// remoteWins decides a conflict between two concurrent versions with
// different content: an edit beats a delete, a directory beats a file,
// then the newer mtime wins, and equal mtimes are broken by the ID of the
// peer that made the version. The outcome is the same on both machines.
func remoteWins(local, remote Entry) bool {
	if local.Deleted != remote.Deleted {
		return local.Deleted
	}

	localDir, remoteDir := local.Kind == index.Dir, remote.Kind == index.Dir
	if localDir != remoteDir {
		return remoteDir
	}

	if local.MtimeNS != remote.MtimeNS {
		return remote.MtimeNS > local.MtimeNS
	}

	if local.ModifiedBy != remote.ModifiedBy {
		return remote.ModifiedBy > local.ModifiedBy
	}

	return bytes.Compare(remote.Hash, local.Hash) > 0 || remote.Target > local.Target
}

// applier applies one batch.
type applier struct {
	e     *Engine
	b     *batch
	dirs  *folderDirs
	rules *rules.Engine
	proj  *treefs.Dir
	acts  []*action
	// What the database had for the batch's paths when it was classified.
	locals    map[string]*Entry
	unstamped map[string]bool
	intents   map[string]*intent
	// remote is the batch's entries by path.
	remote map[string]*Entry
	// renamed: something in the tree changed.
	renamed bool
	// unitTrashed: the whole project went to the trash.
	unitTrashed bool
	// seeding: the folder is seeding (seed.go), so a peer's version wins
	// every conflict with a local one.
	seeding bool
	// root: the batch is the root project's, whose directory is the
	// parent folder (root.go).
	root bool
	// folds: the folder's volume cannot tell names apart that differ only
	// in case or normalisation (casefold.go).
	folds bool
}

// applyBatch brings a project up to a peer's index for the entries in b.
// The order is what makes a crash safe:
//
//  1. content is fetched, verified and written to temporary files;
//  2. an intent row per path is committed, durably;
//  3. each path is swapped into place, and what it displaced is moved to
//     the trash, or kept as a conflict loser;
//  4. the filesystem is flushed;
//  5. the index rows, the versions and the received watermark are
//     committed in one transaction, which removes the intent rows.
//
// applied is called after step 3 and durable after step 5. The caller
// holds the project's lock.
func (e *Engine) applyBatch(
	ctx context.Context, b *batch, f fetcher, applied, durable func(),
) (outErr error) {
	if e.crashed.Load() {
		return ErrCrashed
	}

	dirs, err := openFolderDirs(b.ref.Folder)
	if err != nil {
		return err
	}

	defer dirs.Close()

	eng, err := e.rules.Engine(ctx, b.ref.Folder.FolderID, b.ref.Project.Name)
	if err != nil {
		return fmt.Errorf("load rules: %w", err)
	}

	ap := applier{e: e, b: b, dirs: dirs, rules: eng, remote: make(map[string]*Entry, len(b.entries))}

	_, ap.seeding, err = e.st.seed(ctx, b.ref.Folder.ID)
	if err != nil {
		return err
	}

	ap.root = pathsafe.IsRoot(b.ref.Project.Name)
	ap.folds = e.foldsNames(b.ref.Folder.FolderID, dirs)

	if ap.root {
		// The root project is never gone as a whole: its directory is
		// the parent folder, which moving to the trash would take every
		// project with it.
		b.projectGone = false
	} else {
		// A directory wins over a loose file of the same name (root.go).
		err = ap.fileInPlaceOfProject(ctx)
		if err != nil {
			return err
		}
	}

	for i := range b.entries {
		ap.remote[b.entries[i].Path] = &b.entries[i]
	}

	// How long each step took, for the debug log.
	var (
		mark  = time.Now()
		steps []any
	)

	lap := func(name string) {
		now := time.Now()
		steps = append(steps, name, now.Sub(mark))
		mark = now
	}

	defer func() {
		e.log.Debug("applied batch", append([]any{
			"peer", b.peer, "project", b.ref.Project.Name,
			"entries", len(b.entries), "up_to", b.upTo, "err", outErr,
		}, steps...)...)
	}()

	defer func() {
		if ap.proj != nil {
			_ = ap.proj.Close()
		}
	}()

	err = e.stampProject(ctx, b.ref.Project.ID)
	if err != nil {
		return err
	}

	if b.projectGone {
		err = ap.trashGoneProject(ctx)
		if err != nil {
			return err
		}
	}

	err = ap.classify(ctx)
	if err != nil {
		return err
	}

	lap("classify")

	err = ap.fetch(ctx, f)
	if err != nil {
		ap.discardTmp()

		return err
	}

	lap("fetch")

	err = ap.storeHolds(ctx)
	if err != nil {
		ap.discardTmp()

		return err
	}

	err = ap.storeCaseClashes()
	if err != nil {
		ap.discardTmp()

		return err
	}

	changes := ap.hasWork()

	if changes {
		err = ap.writeIntents(ctx)
		if err != nil {
			ap.discardTmp()

			return err
		}

		err = e.failpoint(FailAfterIntent)
		if err != nil {
			return err
		}

		lap("intents")
	}

	applyErr := ap.applyAll(ctx)

	lap("rename")

	if errors.Is(applyErr, ErrCrashed) {
		return applyErr
	}

	if applyErr == nil {
		if ap.renamed {
			err = e.failpoint(FailAfterRename)
			if err != nil {
				return err
			}
		}

		applied()
	}

	if ap.renamed {
		err = e.dq.Sync(ctx, dirs.dev, dirs.parent)
		if err != nil {
			return fmt.Errorf("flush filesystem: %w", err)
		}

		err = e.failpoint(FailAfterSyncfs)
		if err != nil {
			return err
		}

		lap("syncfs")
	}

	err = ap.commit(ctx, applyErr == nil)
	if err != nil {
		return err
	}

	lap("commit")

	ap.discardTmp()

	if ap.renamed {
		err = e.failpoint(FailAfterCommit)
		if err != nil {
			return err
		}
	}

	if applyErr != nil {
		return applyErr
	}

	durable()
	ap.after(ctx)

	return nil
}

// trashGoneProject moves the local project directory to the trash with
// one rename, when the peer deleted the whole project and nothing in the
// local one is news to it: every tracked entry has been acknowledged by
// the peer, and nothing on disk is both untracked and not ignored. The
// batch's tombstones then find nothing left to delete. If the project
// holds anything the peer has not seen, it stays, and the tombstones are
// applied one by one as usual.
func (ap *applier) trashGoneProject(ctx context.Context) error {
	ref := ap.b.ref
	name := ref.Project.Name

	st, err := ap.dirs.parent.Lstat(name)
	if err != nil || !st.IsDir() {
		return nil //nolint:nilerr // nothing there to move
	}

	intents, err := ap.e.st.projectIntents(ctx, ref.Project.ID)
	if err != nil {
		return err
	}

	if len(intents) > 0 {
		return nil
	}

	live, unstamped, err := ap.e.st.liveEntries(ctx, ref.Project.ID)
	if err != nil {
		return err
	}

	for p, en := range live {
		// What is inside a repository is not replicated as files; the
		// repository goes with the project, as it does when only the
		// .git directory is deleted.
		if gitLocal(p, en.Kind) {
			continue
		}

		if unstamped[p] || en.Seq > ap.b.ackSnapshot {
			return nil
		}
	}

	proj, err := ap.dirs.parent.OpenDir(name, false)
	if err != nil {
		return nil //nolint:nilerr // gone meanwhile
	}

	unknown, err := ap.unknownContent(proj, "", live)
	_ = proj.Close()

	if err != nil {
		return err
	}

	if unknown {
		ap.e.rescan(ctx, ref, "")

		return nil
	}

	item := TrashItem{
		ID: newID(), folder: ref.Folder.ID, Project: name, Kind: index.Dir,
		Reason: "project-deleted", Peer: ap.b.peer, Trashed: time.Now(),
	}

	// The record first: an item in the trash directory that no row
	// accounts for is purged.
	err = ap.e.st.inTx(ctx, func(tx *sql.Tx) error {
		return putTrash(ctx, tx, item)
	})
	if err != nil {
		return err
	}

	done := func() {}
	if ap.e.opts.ExpectWrite != nil {
		done = ap.e.opts.ExpectWrite(filepath.Join(ref.Folder.Path, name))
	}

	err = treefs.Rename(ap.dirs.parent, name, ap.dirs.trash, item.ID)

	done()

	if err != nil {
		_ = ap.e.st.deleteTrash(ctx, item.ID)

		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}

		return err //nolint:wrapcheck // a link error already
	}

	ap.renamed = true
	ap.unitTrashed = true

	ap.e.log.Info("moved a project a peer deleted to the trash",
		"folder_id", ref.Folder.FolderID, "project", name, "peer", ap.b.peer,
		"trash_id", item.ID)

	return nil
}

// classify decides, for every entry of the batch, what it means for the
// local tree.
func (ap *applier) classify(ctx context.Context) error {
	project := ap.b.ref.Project.ID

	paths := make([]string, 0, len(ap.b.entries))
	for _, r := range ap.b.entries {
		paths = append(paths, r.Path)
	}

	var err error

	// Read in bulk: a batch is a thousand entries.
	ap.locals, ap.unstamped, err = ap.e.st.localEntries(ctx, project, paths)
	if err != nil {
		return err
	}

	ap.intents, err = ap.e.st.projectIntents(ctx, project)
	if err != nil {
		return err
	}

	for _, r := range ap.b.entries {
		a, err := ap.classifyOne(ctx, r)
		if err != nil {
			return err
		}

		ap.acts = append(ap.acts, a)
	}

	ap.markHolds(ctx)

	err = ap.markCaseClashes(ctx)
	if err != nil {
		return err
	}

	return ap.addImplicitDirs(ctx)
}

func (ap *applier) classifyOne(ctx context.Context, r Entry) (*action, error) {
	a := &action{remote: r}
	project := ap.b.ref.Project.ID
	st := ap.e.st

	if gitLocal(r.Path, r.Kind) || pathsafe.CheckPath(r.Path) != nil ||
		ap.rules.Ignored(r.Path, r.Kind == index.Dir) {
		// An unsafe path is an entry nothing is done with, not a failure of
		// the batch.
		return a, nil //nolint:nilerr // skipping the entry is the answer
	}

	if ap.root {
		skip, conflict := ap.rootRefuses(r)
		if conflict != nil {
			a.conflicts = append(a.conflicts, *conflict)
		}

		if skip {
			return a, nil
		}
	}

	local := ap.locals[r.Path]
	stamped := !ap.unstamped[r.Path]
	a.local = local

	if in := ap.intents[r.Path]; in != nil {
		// Left by crash recovery: the path holds neither the old nor
		// the new content. Only a version at least as new as the one
		// that was being applied settles it.
		switch r.Version.Compare(in.Entry.Version) {
		case Equal, Newer:
			a.op = opApply
			a.force = true
			a.version = r.Version
			a.modifiedBy = r.ModifiedBy
		case Older, Concurrent:
		}

		return a, nil
	}

	if local == nil {
		if !r.Deleted {
			a.op = opApply
			a.version = r.Version
			a.modifiedBy = r.ModifiedBy
		}

		return a, nil
	}

	lv := local.Version
	if !stamped {
		// Changed since the project was stamped a moment ago; this is
		// the version the next stamp gives it.
		lv = lv.With(ap.e.self, counter(local.Seq))
		local.ModifiedBy = ap.e.self
	}

	switch r.Version.Compare(lv) {
	case Equal, Older:
		return a, nil
	case Newer:
		a.version = r.Version
		a.modifiedBy = r.ModifiedBy

		if r.SameContent(*local) {
			a.op = opVersion

			return a, nil
		}

		a.op = opApply
	case Concurrent:
		if ap.seeding {
			ap.seedWins(a, local)

			if a.op == opVersion {
				return a, nil
			}

			break
		}

		a.version = lv.Merge(r.Version)

		switch {
		case r.SameContent(*local):
			// The same change made on both machines, or trees that
			// were identical before they were ever synced.
			a.op = opVersion
			a.modifiedBy = local.ModifiedBy

			if remoteWins(*local, r) {
				a.modifiedBy = r.ModifiedBy
			}

			return a, nil
		case remoteWins(*local, r):
			a.op = opApply
			a.modifiedBy = r.ModifiedBy
			a.loser = !local.Deleted

			if local.Deleted {
				a.conflicts = append(a.conflicts, ap.resolvedConflict(
					r, ConflictEditDelete, local.ModifiedBy, r.ModifiedBy))
			}
		default:
			// The local version wins, and stays as it is. The peer
			// decides the same, takes this version, and gives it the
			// merged version, which then comes back as a successor
			// of both. Merging here as well would hide the conflict
			// from the peer: it would see a plain successor, and
			// send its version to the trash instead of keeping it as
			// the loser.
			a.op = opSkip

			if r.Deleted {
				// Listed here as well: the peer's tombstone can be
				// released, once this machine has acknowledged it,
				// before the peer sees the edit that beat it.
				a.conflicts = append(a.conflicts, ap.resolvedConflict(
					*local, ConflictEditDelete, r.ModifiedBy, local.ModifiedBy))
			}

			return a, nil
		}
	}

	// The peer's version replaces the local one. A local directory can
	// only go if nothing in it is news to the peer.
	if !local.Deleted && local.Kind == index.Dir &&
		(r.Deleted || r.Kind != index.Dir) {
		if r.Deleted && isGitDir(r.Path) {
			a.unit = true

			return a, nil
		}

		children, allStamped, err := st.liveChildren(ctx, project, r.Path)
		if err != nil {
			return nil, err
		}

		seen := allStamped

		for _, c := range children {
			if !ap.peerHasSeen(c) {
				seen = false
			}
		}

		if !seen {
			ap.keepDirectory(a, lv)

			return a, nil
		}

		a.children = children
	}

	return a, nil
}

// seedWins decides a conflict in a seeding folder: the peer's version
// wins, as it stands. The local version was never announced, so no
// machine has it to be superseded, and merging it in would only make the
// peer's version come back as a change of this machine's when the seed
// ends. The local content, if any, is kept as a conflict loser; a local
// file the peer deleted goes to the trash.
func (ap *applier) seedWins(a *action, local *Entry) {
	r := a.remote

	a.version = r.Version
	a.modifiedBy = r.ModifiedBy
	a.seed = true

	if r.SameContent(*local) {
		a.op = opVersion

		return
	}

	a.op = opApply
	a.loser = !local.Deleted && !r.Deleted
}

// peerHasSeen reports whether the peer the batch came from has seen a
// local entry. It has if it had acknowledged the entry's sequence number
// when it sent the batch, or if the batch itself carries a version of the
// path that has seen the local one. The second covers an entry this
// machine got from the peer and announced back, when the peer deletes it
// before its acknowledgement of that announcement has arrived: the
// peer's tombstone of the entry is the proof that it knew it.
func (ap *applier) peerHasSeen(local Entry) bool {
	if local.Seq <= ap.b.ackSnapshot {
		return true
	}

	r, ok := ap.remote[local.Path]
	if !ok {
		return false
	}

	switch r.Version.Compare(local.Version) {
	case Newer, Equal:
		return true
	case Older, Concurrent:
	}

	return false
}

// keepDirectory turns an action that would remove a local directory into
// one that keeps it: the directory holds something the peer has not seen,
// and an edit beats a delete, as a directory beats a file. The directory
// gets a version of this machine's that supersedes the peer's.
func (ap *applier) keepDirectory(a *action, lv Version) {
	reason := ConflictEditDelete
	if !a.remote.Deleted {
		reason = ConflictDirFile
	}

	a.op = opVersion
	a.version = lv.Merge(a.remote.Version)
	a.modifiedBy = ap.e.self
	a.bump = true
	a.loser = false
	a.conflicts = append(a.conflicts[:0], ap.resolvedConflict(
		a.remote, reason, a.remote.ModifiedBy, ap.e.self))
}

func (ap *applier) resolvedConflict(e Entry, reason, loser, winner string) Conflict {
	return Conflict{
		ID:         newID(),
		folder:     ap.b.ref.Folder.ID,
		Project:    ap.b.ref.Project.Name,
		Path:       e.Path,
		Kind:       e.Kind,
		Reason:     reason,
		LoserPeer:  loser,
		WinnerPeer: winner,
		Resolved:   true,
		Created:    time.Now(),
	}
}

// addImplicitDirs adds an action for every parent directory that a path
// about to be created needs and that the index does not have as a live
// directory. Creating it is a change of this machine's: it gets an intent
// row and a version like any other, so that a stale tombstone of the
// directory is never announced once a file in it has been acknowledged.
func (ap *applier) addImplicitDirs(ctx context.Context) error {
	known := make(map[string]bool)

	for _, a := range ap.acts {
		if a.op == opApply && !a.remote.Deleted && a.remote.Kind == index.Dir {
			known[a.remote.Path] = true
		}
	}

	var implicit []*action

	for _, a := range ap.acts {
		if a.op != opApply || a.remote.Deleted {
			continue
		}

		for dir := path.Dir(a.remote.Path); dir != "."; dir = path.Dir(dir) {
			if known[dir] {
				continue
			}

			known[dir] = true

			local, _, err := ap.e.st.localEntry(ctx, ap.b.ref.Project.ID, dir)
			if err != nil {
				return err
			}

			if local != nil && !local.Deleted && local.Kind == index.Dir {
				continue
			}

			in := ap.intents[dir]

			d := &action{
				remote:     Entry{Path: dir, Kind: index.Dir},
				local:      local,
				op:         opApply,
				implicit:   true,
				bump:       true,
				modifiedBy: ap.e.self,
				force:      in != nil,
				version:    Version{},
			}

			if local != nil {
				d.version = local.Version
			}

			if in != nil {
				d.version = d.version.Merge(in.Entry.Version)
			}

			implicit = append(implicit, d)
		}
	}

	ap.acts = append(ap.acts, implicit...)

	return nil
}

// fetch gets the content of every file that is about to be applied.
func (ap *applier) fetch(ctx context.Context, f fetcher) error {
	var (
		items []*fetchItem
		owner []*action
	)

	for _, a := range ap.acts {
		if a.op != opApply && !a.held && a.caseClash == "" {
			continue
		}

		// The name of the temporary file, and, without its suffix, of
		// what the path displaces once that is in the trash or among
		// the conflicts. The intent row records it, so that recovery
		// can account for a displaced file whose record a crash lost.
		a.tmpName = newID() + tmpSuffix

		if a.remote.Deleted || a.remote.Kind != index.File {
			continue
		}

		it := &fetchItem{Entry: a.remote, TmpName: a.tmpName}
		if a.local != nil && !a.local.Deleted && a.local.Kind == index.File {
			it.Local = a.local
		}

		items = append(items, it)
		owner = append(owner, a)
	}

	if len(items) == 0 {
		return nil
	}

	err := f.fetch(ctx, ap.b.ref, ap.dirs, items)
	if err != nil {
		return err
	}

	for i, it := range items {
		if it.Unavailable {
			// The peer changed the file after announcing it. Its next
			// index entry for the path brings the newer version.
			owner[i].op = opSkip
			owner[i].conflicts = nil
			owner[i].unavailable = true
		}
	}

	return nil
}

func (ap *applier) hasWork() bool {
	for _, a := range ap.acts {
		if a.op == opApply {
			return true
		}
	}

	return false
}

// writeIntents commits an intent row for every path that is about to
// change in the tree, before any of them does.
func (ap *applier) writeIntents(ctx context.Context) error {
	return ap.e.st.durableTx(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, intentUpsert)
		if err != nil {
			return fmt.Errorf("prepare intent write: %w", err)
		}

		defer func() { _ = stmt.Close() }()

		for _, a := range ap.acts {
			if a.op != opApply {
				continue
			}

			e := a.remote
			e.Version = a.version
			e.ModifiedBy = a.modifiedBy

			err := putIntent(ctx, stmt, intent{
				Project: ap.b.ref.Project.ID,
				Entry:   e,
				TmpName: a.tmpName,
				Peer:    ap.b.peer,
			})
			if err != nil {
				return err
			}

			a.hasIntent = true
		}

		return nil
	})
}

// discardTmp removes the batch's temporary files that were not moved
// into the tree.
func (ap *applier) discardTmp() {
	for _, a := range ap.acts {
		if a.tmpName != "" {
			_ = ap.dirs.tmp.RemoveAll(a.tmpName)
		}
	}
}

// applyAll moves the batch into the tree: deletions first, children
// before their parents, then everything else, parents before their
// children. It stops at the first error; what is in place by then is
// still committed.
func (ap *applier) applyAll(ctx context.Context) error {
	var order []*action

	for _, a := range ap.acts {
		if a.op == opApply {
			order = append(order, a)
		}
	}

	slices.SortStableFunc(order, func(x, y *action) int {
		switch {
		case x.unit != y.unit:
			// A repository that goes to the trash goes first, and
			// whole: the files of it that are synced go with it,
			// rather than one by one before it.
			if x.unit {
				return -1
			}

			return 1
		case x.remote.Deleted && !y.remote.Deleted:
			return -1
		case !x.remote.Deleted && y.remote.Deleted:
			return 1
		case x.remote.Deleted:
			return strings.Compare(y.remote.Path, x.remote.Path)
		default:
			return strings.Compare(x.remote.Path, y.remote.Path)
		}
	})

	ew := newExpecter(ap)
	defer ew.close()

	for _, a := range order {
		err := ctx.Err()
		if err != nil {
			return err
		}

		done := ew.expect(a)

		if a.remote.Deleted {
			err = ap.applyDelete(a)
		} else {
			err = ap.applyLive(ctx, a)
		}

		done()

		if err != nil {
			return fmt.Errorf("apply %s/%s: %w", ap.b.ref.Project.Name, a.remote.Path, err)
		}

		if a.done {
			ap.e.noteApplied(ap.b.ref, a)

			if !ap.renamed {
				ap.renamed = true

				err := ap.e.failpoint(FailAfterFirstRename)
				if err != nil {
					return err
				}
			}
		}
	}

	return nil
}

// expecter announces an apply's tree changes through Options.ExpectWrite.
// The action's own path is done as soon as the action is; the project
// directory and the parent directories, which later actions of the batch
// may still write into, are done when the batch is.
type expecter struct {
	fn      func(abs string) (done func())
	root    string
	pending map[string]func()
}

func newExpecter(ap *applier) *expecter {
	return &expecter{
		fn:      ap.e.opts.ExpectWrite,
		root:    filepath.Join(ap.b.ref.Folder.Path, ap.b.ref.Project.Name),
		pending: make(map[string]func()),
	}
}

func (x *expecter) expect(a *action) (done func()) {
	if x.fn == nil {
		return func() {}
	}

	if _, ok := x.pending[x.root]; !ok {
		x.pending[x.root] = x.fn(x.root)
	}

	if !a.remote.Deleted {
		for dir := path.Dir(a.remote.Path); dir != "." && dir != "/"; dir = path.Dir(dir) {
			abs := filepath.Join(x.root, filepath.FromSlash(dir))
			if _, ok := x.pending[abs]; ok {
				break
			}

			x.pending[abs] = x.fn(abs)
		}
	}

	return x.fn(filepath.Join(x.root, filepath.FromSlash(a.remote.Path)))
}

func (x *expecter) close() {
	for _, done := range x.pending {
		done()
	}
}

// projectDir opens the project's directory, creating it when asked to.
func (ap *applier) projectDir(create bool) (*treefs.Dir, error) {
	if ap.proj != nil {
		return ap.proj, nil
	}

	dir, err := ap.dirs.parent.OpenDir(ap.b.ref.Project.Name, create)
	if err != nil {
		return nil, err //nolint:wrapcheck // a path error already
	}

	ap.proj = dir

	return dir, nil
}

// ensureDir opens the directory rel of the project, making what is
// missing. Something that is in the way of a directory is displaced like
// a file a peer's version overwrites.
func (ap *applier) ensureDir(ctx context.Context, a *action, rel string) (*treefs.Dir, error) {
	proj, err := ap.projectDir(true)
	if err != nil {
		return nil, err
	}

	cur, err := proj.OpenDir("", false)
	if err != nil {
		return nil, err //nolint:wrapcheck // a path error already
	}

	if rel == "." || rel == "" {
		return cur, nil
	}

	sofar := ""

	for name := range strings.SplitSeq(rel, "/") {
		sofar = path.Join(sofar, name)

		err := ap.makeDir(ctx, a, cur, name, sofar, false)
		if err != nil {
			_ = cur.Close()

			return nil, err
		}

		next, err := cur.OpenDir(name, false)
		_ = cur.Close()

		if err != nil {
			return nil, err //nolint:wrapcheck // a path error already
		}

		cur = next
	}

	return cur, nil
}

// makeDir makes sure name in dir is a directory. rel is its path in the
// project.
func (ap *applier) makeDir(
	ctx context.Context, a *action, dir *treefs.Dir, name, rel string, loser bool,
) error {
	for range 3 {
		st, err := dir.Lstat(name)

		switch {
		case err == nil && st.IsDir():
			return nil
		case err == nil:
			// A file or symlink where a directory has to be: swap an
			// empty directory in, and settle what it displaced.
			tmpName := newID() + tmpSuffix

			err := ap.dirs.tmp.Mkdir(tmpName, 0o755)
			if err != nil {
				return err //nolint:wrapcheck // a path error already
			}

			err = treefs.Exchange(ap.dirs.tmp, tmpName, dir, name)
			if err != nil {
				_ = ap.dirs.tmp.Rmdir(tmpName)

				return err //nolint:wrapcheck // a link error already
			}

			local, _, err := ap.e.st.localEntry(ctx, ap.b.ref.Project.ID, rel)
			if err != nil {
				return err
			}

			return ap.settleDisplaced(a, tmpName, rel, local, loser)
		case errors.Is(err, fs.ErrNotExist):
			err := dir.Mkdir(name, 0o755)
			if err == nil {
				return nil
			}

			if !errors.Is(err, fs.ErrExist) {
				return err //nolint:wrapcheck // a path error already
			}
		default:
			return err //nolint:wrapcheck // a path error already
		}
	}

	return fmt.Errorf("%s keeps changing", rel)
}

// applyLive puts a file, symlink or directory into the tree.
func (ap *applier) applyLive(ctx context.Context, a *action) error {
	r := a.remote
	dirPath, base := path.Split(r.Path)
	dirPath = strings.TrimSuffix(dirPath, "/")

	parent, err := ap.ensureDir(ctx, a, dirPath)
	if err != nil {
		return err
	}

	defer func() { _ = parent.Close() }()

	if r.Kind == index.Dir {
		err := ap.makeDir(ctx, a, parent, base, r.Path, a.loser)
		if err != nil {
			return err
		}

		return ap.finish(a, parent, base)
	}

	if r.Kind == index.Symlink {
		err := ap.dirs.tmp.Symlink(r.Target, a.tmpName)
		if err != nil {
			return err //nolint:wrapcheck // a path error already
		}

		err = ap.dirs.tmp.SetMtime(a.tmpName, r.MtimeNS)
		if err != nil {
			return err //nolint:wrapcheck // a path error already
		}
	}

	for range 3 {
		st, err := parent.Lstat(base)

		switch {
		case errors.Is(err, fs.ErrNotExist):
			err := treefs.RenameNoReplace(ap.dirs.tmp, a.tmpName, parent, base)
			if errors.Is(err, fs.ErrExist) {
				continue
			}

			if err != nil {
				return err //nolint:wrapcheck // a link error already
			}

			a.tmpName = ""

			return ap.finish(a, parent, base)
		case err != nil:
			return err //nolint:wrapcheck // a path error already
		}

		// Found, but perhaps under another spelling on a volume that folds
		// names: an untracked entry the index could not warn about
		// (decision BZ). It stays, and the peer's version is kept aside.
		if ap.folds && a.local == nil {
			real, err := realName(parent, base)
			if err != nil {
				return err
			}

			if real != base {
				a.caseClash = path.Join(dirPath, real)

				return ap.keepClash(a)
			}
		}

		if st.IsDir() {
			keep, err := ap.directoryInTheWay(a, parent, base)
			if err != nil || keep {
				return err
			}
		} else if r.Kind == index.File && st.Mode.IsRegular() {
			// Only the exec bit is synced; the other permission bits
			// of the file that is replaced stay as they are.
			err := ap.dirs.tmp.Chmod(a.tmpName, withExec(st.Mode.Perm(), r.Exec))
			if err != nil {
				return err //nolint:wrapcheck // a path error already
			}
		}

		// The swap: the path is never missing, and what was there is
		// now under the temporary name.
		err = treefs.Exchange(ap.dirs.tmp, a.tmpName, parent, base)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}

		if err != nil {
			return err //nolint:wrapcheck // a link error already
		}

		displaced := a.tmpName
		a.tmpName = ""

		err = ap.finish(a, parent, base)
		if err != nil {
			return err
		}

		return ap.settleDisplaced(a, displaced, r.Path, a.local, a.loser)
	}

	return fmt.Errorf("%s keeps changing", r.Path)
}

// withExec sets or clears the exec bits of perm: with exec, everyone who
// may read may execute.
func withExec(perm fs.FileMode, exec bool) fs.FileMode {
	perm &^= 0o111

	if exec {
		perm |= (perm & 0o444) >> 2
	}

	return perm
}

// directoryInTheWay handles a local directory where the peer's version
// has a file or symlink, or nothing. It reports keep when the directory
// has to stay, in which case the action has been changed accordingly.
func (ap *applier) directoryInTheWay(
	a *action, parent *treefs.Dir, base string,
) (keep bool, _ error) {
	sub, err := parent.OpenDir(base, false)
	if err != nil {
		return false, err //nolint:wrapcheck // a path error already
	}

	defer func() { _ = sub.Close() }()

	unknown, err := ap.unknownContent(sub, a.remote.Path, a.children)
	if err != nil {
		return false, err
	}

	if !unknown {
		return false, nil
	}

	// Something in the directory is not in the index yet. It may be a
	// file made a moment ago, so the directory stays, and the scanner is
	// asked to look.
	a.rescan = true

	if a.local != nil && !a.local.Deleted && a.local.Kind == index.Dir {
		lv := a.local.Version

		ap.keepDirectory(a, lv)
	} else {
		a.op = opSkip
		a.conflicts = nil
	}

	return true, nil
}

// unknownContent reports whether a directory holds anything that is
// neither tracked, and so known to the peer, nor ignored. Ignored content
// goes with its directory; anything else keeps the directory alive.
func (ap *applier) unknownContent(dir *treefs.Dir, rel string, tracked map[string]Entry) (bool, error) {
	names, err := dir.ReadNames()
	if err != nil {
		return false, err //nolint:wrapcheck // a path error already
	}

	for _, name := range names {
		p := path.Join(rel, name)

		st, err := dir.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}

		if err != nil {
			return false, err //nolint:wrapcheck // a path error already
		}

		if name == ".git" || ap.rules.Ignore.Self(p, st.IsDir()).Matched {
			continue
		}

		if _, ok := tracked[p]; !ok {
			return true, nil
		}

		if !st.IsDir() {
			continue
		}

		sub, err := dir.OpenDir(name, false)
		if err != nil {
			return false, err //nolint:wrapcheck // a path error already
		}

		unknown, err := ap.unknownContent(sub, p, tracked)
		_ = sub.Close()

		if err != nil || unknown {
			return unknown, err
		}
	}

	return false, nil
}

// finish records that the action's path is in place, with the stat the
// index row is committed with. The rename changed the ctime, so this is
// also the stat a watcher has to expect from sync's own write.
func (ap *applier) finish(a *action, parent *treefs.Dir, base string) error {
	st, err := parent.Lstat(base)
	if err != nil {
		return err //nolint:wrapcheck // a path error already
	}

	a.stat = st
	a.done = true

	return nil
}

// settleDisplaced decides what becomes of what a swap displaced, which
// is now at name in the temporary directory. If it is what the index
// expected, it is an old version, and goes to the trash. If it is not,
// a local edit has been caught intact, and it is kept as a conflict
// loser, as is the local version that lost a conflict.
func (ap *applier) settleDisplaced(a *action, name, rel string, local *Entry, loser bool) error {
	d, err := describe(ap.dirs.tmp, name)
	if err != nil {
		return err
	}

	if !d.exists {
		return nil
	}

	expected := d.matches(local)
	id := strings.TrimSuffix(name, tmpSuffix)
	now := time.Now()

	if d.kind == index.Dir || a.force || (expected && !loser) {
		reason := "overwritten"
		if a.force {
			reason = trashRecovered
		}

		err := treefs.Rename(ap.dirs.tmp, name, ap.dirs.trash, id)
		if err != nil {
			return err //nolint:wrapcheck // a link error already
		}

		a.trash = append(a.trash, TrashItem{
			ID: id, folder: ap.b.ref.Folder.ID, Project: ap.b.ref.Project.Name,
			Path: rel, Kind: d.kind, Hash: d.hash, Size: d.stat.Size,
			Reason: reason, Peer: ap.b.peer, Trashed: now,
		})

		return nil
	}

	err = treefs.Rename(ap.dirs.tmp, name, ap.dirs.conflicts, id)
	if err != nil {
		return err //nolint:wrapcheck // a link error already
	}

	c := Conflict{
		ID: id, folder: ap.b.ref.Folder.ID, Project: ap.b.ref.Project.Name,
		Path: rel, Kind: d.kind, Stored: true, LoserHash: d.hash,
		LoserMtimeNS: d.stat.MtimeNS, LoserPeer: ap.e.self,
		WinnerPeer: a.modifiedBy, Created: now,
	}

	switch {
	case a.seed:
		c.Reason = ConflictSeed
		c.LoserPeer = ap.e.self
	case !loser || !expected:
		c.Reason = ConflictLocalEdit
	case a.remote.Kind == index.Dir:
		c.Reason = ConflictDirFile
		c.LoserPeer = local.ModifiedBy
	default:
		c.Reason = ConflictEdit
		c.LoserPeer = local.ModifiedBy
	}

	a.conflicts = append(a.conflicts, c)

	return nil
}

// applyDelete removes a path a peer deleted. The old local version moves
// to the trash; a directory moves there as a unit, with the ignored
// content in it.
func (ap *applier) applyDelete(a *action) error {
	r := a.remote
	dirPath, base := path.Split(r.Path)
	dirPath = strings.TrimSuffix(dirPath, "/")

	proj, err := ap.projectDir(false)
	if errors.Is(err, fs.ErrNotExist) {
		a.done = true

		return nil
	}

	if err != nil {
		return err
	}

	parent, err := proj.OpenDir(dirPath, false)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, treefs.ErrNotDir) {
		a.done = true

		return nil
	}

	if err != nil {
		return err //nolint:wrapcheck // a path error already
	}

	defer func() { _ = parent.Close() }()

	// On a volume that folds names, a peer's tombstone for one spelling
	// would find, and trash, the entry here under another: the composed
	// spelling this machine's scanner or adoptSpelling just renamed it to,
	// which the same batch may be about to update. That entry is not the
	// path the peer deleted (decision BZ).
	if ap.folds {
		real, err := realName(parent, base)

		switch {
		case errors.Is(err, fs.ErrNotExist):
			a.done = true

			return nil
		case err != nil:
			return err
		case real != base:
			a.done = true

			return nil
		}
	}

	d, err := describe(parent, base)
	if err != nil {
		return err
	}

	if !d.exists {
		a.done = true

		return nil
	}

	id := strings.TrimSuffix(a.tmpName, tmpSuffix)
	item := TrashItem{
		ID: id, folder: ap.b.ref.Folder.ID, Project: ap.b.ref.Project.Name,
		Path: r.Path, Kind: d.kind, Hash: d.hash, Size: d.stat.Size,
		Reason: "deleted", Peer: ap.b.peer, Trashed: time.Now(),
	}

	switch {
	case d.kind == index.Dir && a.unit:
		// A repository: the scanner finds what was in it gone.
		item.Reason = "deleted-git"
		item.Size = 0
		a.rescan = true
	case d.kind == index.Dir:
		keep, err := ap.directoryInTheWay(a, parent, base)
		if err != nil || keep {
			return err
		}

		err = parent.Rmdir(base)
		if err == nil {
			a.done = true

			return nil
		}

		// Not empty: what is left is ignored content, or tracked files
		// the peer has deleted too. It all goes with the directory.
		item.Reason = "deleted-with-directory"
		item.Size = 0
	case !a.force && !d.matches(a.local):
		// Not what the index has: the file was edited, or made, since
		// the last scan. An edit beats a delete, so it stays, and the
		// scan that finds it gives it a version that says so.
		a.op = opSkip
		a.rescan = true
		a.conflicts = nil

		return nil
	}

	if a.force {
		item.Reason = trashRecovered
	} else if a.seed && item.Reason == "deleted" {
		item.Reason = trashSeedDeleted
	}

	err = treefs.Rename(parent, base, ap.dirs.trash, id)
	if err != nil {
		return err //nolint:wrapcheck // a link error already
	}

	if d.kind != index.Dir {
		// The file may have been written between the hash and the
		// rename. It is in the trash now either way; if it changed, put
		// it back and leave the path to the scanner.
		st, err := ap.dirs.trash.Lstat(id)
		if err == nil && (st.Size != d.stat.Size || st.MtimeNS != d.stat.MtimeNS ||
			st.Inode != d.stat.Inode) && !a.force {
			err := treefs.RenameNoReplace(ap.dirs.trash, id, parent, base)
			if err == nil {
				a.op = opSkip
				a.rescan = true
				a.conflicts = nil

				return nil
			}
		}
	}

	a.trash = append(a.trash, item)
	a.done = true

	return nil
}

// commit writes the batch's outcome to the database in one transaction:
// index rows and versions for what is in place, the trash and conflict
// records, and, when the whole batch succeeded, the watermark that tells
// the peer where to resume. Every intent row of the batch goes with it.
func (ap *applier) commit(ctx context.Context, complete bool) error {
	project := ap.b.ref.Project.ID
	self := ap.e.self
	now := time.Now().UnixNano()

	return ap.e.st.inTx(ctx, func(tx *sql.Tx) error {
		var (
			changes []index.Change
			owners  []*action
		)

		unintend, err := tx.PrepareContext(ctx,
			`DELETE FROM intent WHERE project = ? AND path = ?`)
		if err != nil {
			return fmt.Errorf("prepare intent removal: %w", err)
		}

		defer func() { _ = unintend.Close() }()

		for _, a := range ap.acts {
			if a.hasIntent {
				_, err := unintend.ExecContext(ctx, project, a.remote.Path)
				if err != nil {
					return fmt.Errorf("remove intent for %q: %w", a.remote.Path, err)
				}
			}

			for _, t := range a.trash {
				err := putTrash(ctx, tx, t)
				if err != nil {
					return err
				}
			}

			for _, c := range a.conflicts {
				err := putConflict(ctx, tx, c)
				if err != nil {
					return err
				}
			}

			switch {
			case a.op == opApply && a.done:
				changes = append(changes, index.Change{
					Entry:          ap.indexEntry(a, now),
					ContentChanged: true,
				})
				owners = append(owners, a)
			case a.op == opVersion:
				err := ap.commitVersion(ctx, tx, a)
				if err != nil {
					return err
				}
			case a.hasIntent:
				// Never made it into the tree. A local change the
				// scanner recorded meanwhile was held back by the
				// intent row, and must be seen again.
				err := touchUnstamped(ctx, tx, project, a.remote.Path)
				if err != nil {
					return err
				}
			}
		}

		err = index.ApplyTx(ctx, tx, project, changes)
		if err != nil {
			return fmt.Errorf("update the index: %w", err)
		}

		err = history.Record(ctx, tx, project, time.Unix(0, now), ap.historyOf(owners))
		if err != nil {
			return fmt.Errorf("record history: %w", err)
		}

		versions, err := newVersionWriter(ctx, tx, project)
		if err != nil {
			return err
		}

		defer versions.Close()

		for i, a := range owners {
			seq := changes[i].Entry.Seq

			v := a.version
			if a.bump {
				v = v.With(self, counter(seq))
			}

			err := versions.put(ctx, a.remote.Path, v, a.modifiedBy, seq)
			if err != nil {
				return err
			}
		}

		if complete {
			return setRecv(ctx, tx, ap.b.peer, project, ap.b.indexID, ap.b.upTo)
		}

		return nil
	})
}

// historyOf describes the changes actions made to the tree, for the
// project's history. Directories created only to hold something else are
// left out.
func (ap *applier) historyOf(acts []*action) []history.Change {
	out := make([]history.Change, 0, len(acts))

	for _, a := range acts {
		if a.implicit {
			continue
		}

		r := a.remote

		if r.Deleted && (a.local == nil || a.local.Deleted) {
			// There was nothing here to delete.
			continue
		}

		c := history.Change{
			Path:         r.Path,
			Kind:         r.Kind,
			Size:         r.Size,
			ChangedBy:    cmp.Or(a.modifiedBy, ap.b.peer),
			ReceivedFrom: ap.b.peer,
		}

		switch {
		case r.Deleted:
			c.Op = history.Delete
			c.Size = 0

			if a.local != nil {
				c.Kind = a.local.Kind
			}
		case a.local != nil && !a.local.Deleted:
			c.Op = history.Modify
		default:
			c.Op = history.Create
		}

		out = append(out, c)
	}

	return out
}

// commitVersion gives the local entry its new version, unless the entry
// changed since the decision was made; then the decision is void, and the
// change is handled as a local one.
func (ap *applier) commitVersion(ctx context.Context, tx *sql.Tx, a *action) error {
	project := ap.b.ref.Project.ID

	var cur int64

	err := tx.QueryRowContext(ctx,
		`SELECT seq FROM entry WHERE project = ? AND path = ?`,
		project, a.remote.Path).Scan(&cur)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && cur != a.local.Seq) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("read entry %q: %w", a.remote.Path, err)
	}

	seq, err := index.NextSeq(ctx, tx)
	if err != nil {
		return fmt.Errorf("allocate a sequence number: %w", err)
	}

	_, err = tx.ExecContext(ctx,
		`UPDATE entry SET seq = ? WHERE project = ? AND path = ?`,
		seq, project, a.remote.Path)
	if err != nil {
		return fmt.Errorf("write entry %q: %w", a.remote.Path, err)
	}

	v := a.version
	if a.bump {
		v = v.With(ap.e.self, counter(seq))
	}

	return putVersion(ctx, tx, project, a.remote.Path, v, a.modifiedBy, seq)
}

// indexEntry is the index row for a path that is in place. Its stat is
// the one taken right after the rename, and the row counts as written at
// that file's ctime, which comes from the filesystem's own clock.
func (ap *applier) indexEntry(a *action, now int64) index.Entry {
	r := a.remote

	e := index.Entry{
		Path:    r.Path,
		Kind:    r.Kind,
		Deleted: r.Deleted,
	}

	if r.Deleted {
		if a.local != nil {
			e.Kind = a.local.Kind
		}

		e.MtimeNS = r.MtimeNS
		e.IndexedNS = now

		return e
	}

	e.MtimeNS = a.stat.MtimeNS
	e.CtimeNS = a.stat.CtimeNS
	e.Inode = a.stat.Inode
	e.Dev = a.stat.Dev
	e.IndexedNS = a.stat.CtimeNS

	switch r.Kind {
	case index.File:
		e.Hash = r.Hash
		e.Exec = r.Exec
		e.Size = a.stat.Size
	case index.Symlink:
		e.Target = r.Target
		e.Size = a.stat.Size
	case index.Dir:
	}

	return e
}

// after runs what follows a committed batch.
func (ap *applier) after(ctx context.Context) {
	var (
		rescan  []string
		changed bool
	)

	for _, a := range ap.acts {
		switch {
		case a.rescan && a.unit:
			rescan = append(rescan, a.remote.Path)
		case a.rescan:
			rescan = append(rescan, path.Dir(a.remote.Path))
		}

		changed = changed || a.done || a.op == opVersion
	}

	ap.e.forgetApplied(ap.b.ref, ap.acts)

	if changed {
		ap.e.Notify()

		if ap.e.opts.OnApplied != nil && ap.renamed {
			ap.e.opts.OnApplied(ap.b.ref.Folder, ap.b.ref.Project.Name)
		}
	}

	if ap.unitTrashed {
		// Entries the peer never had tombstones for went with the
		// project; the scanner finds them gone.
		rescan = append(rescan, ".")
	}

	slices.Sort(rescan)

	for _, dir := range slices.Compact(rescan) {
		if dir == "." {
			dir = ""
		}

		ap.e.rescan(ctx, ap.b.ref, dir)
	}
}

// openTmpFile creates a temporary file for content that is being
// received.
func openTmpFile(dirs *folderDirs, name string, exec bool) (*os.File, error) {
	return dirs.tmp.Create(name, withExec(0o644, exec)) //nolint:wrapcheck // a path error already
}
