package filesync

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"
	"time"

	"golang.org/x/text/unicode/norm"

	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
	"github.com/hugowetterberg/ladulas/internal/sync/treefs"
)

// A volume that cannot tell two names apart (decision BZ).
//
// A Mac's APFS volume is case-insensitive and normalisation-insensitive by
// default: `Notes` and `notes` are one entry there, and so are the composed
// and decomposed spellings of `é`. A Linux peer can hold both side by side.
// Applied as if they were different, the second would be swapped with the
// first — the same entry — and a different file's content would replace it.
//
// So on such a volume a peer's new path that folds to the same key as a
// different live path here, or has a directory on the way that does, is not
// applied. The local entry stays as it is. The peer's version is fetched and
// kept among the conflicts, with the reason, and the peers keep their copy:
// the clash is resolved on a machine that can hold both names, by renaming
// one. Resolving such a conflict here into the path is refused, for the same
// reason the apply is.

// ConflictCase: a peer's path differs only in case or Unicode normalisation
// from a different one here, on a volume that cannot hold both. This
// machine's entry stays; the peer's is kept among the conflicts.
const ConflictCase = "case"

// errSpelledOtherwise is a path that exists here under another spelling.
var errSpelledOtherwise = errors.New("a different entry here differs from it only in case or Unicode normalisation")

// foldsNames reports whether the folder's volume folds names, by creating
// a file in its temporary directory and looking it up in another case. The
// answer is the engine's to remember per folder; a folder does not change
// volumes under a running daemon.
func (e *Engine) foldsNames(folderID string, dirs *folderDirs) bool {
	if e.opts.FoldsNames != nil {
		return e.opts.FoldsNames(folderID)
	}

	e.foldMu.Lock()
	defer e.foldMu.Unlock()

	if folds, ok := e.folds[folderID]; ok {
		return folds
	}

	folds, err := probeFolds(dirs.tmp)
	if err != nil {
		e.log.Warn("could not tell whether the folder's volume folds names; taking it as case-sensitive",
			"folder_id", folderID, "error", err.Error())

		return false
	}

	if e.folds == nil {
		e.folds = make(map[string]bool)
	}

	e.folds[folderID] = folds

	if folds {
		e.log.Info("the folder's volume folds names: paths differing only in case are kept apart as conflicts",
			"folder_id", folderID)
	}

	return folds
}

func probeFolds(dir *treefs.Dir) (bool, error) {
	name := "Case-Probe-" + newID() + tmpSuffix

	f, err := dir.Create(name, 0o600)
	if err != nil {
		return false, fmt.Errorf("create a probe: %w", err)
	}

	_ = f.Close()

	defer func() { _ = dir.Remove(name) }()

	_, err = dir.Lstat(strings.ToLower(name))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("look up the probe in another case: %w", err)
	}

	return true, nil
}

// markCaseClashes turns the batch's new paths that would land on a
// different entry here into clashes, fetched and kept as conflicts rather
// than applied. It runs after classify, on a volume that folds names.
func (ap *applier) markCaseClashes(ctx context.Context) error {
	if !ap.folds {
		return nil
	}

	// The spelling each fold key has here: what the index holds, then what
	// this batch has already let through.
	seen := make(map[string]string)

	for _, a := range ap.acts {
		if a.op != opApply || a.remote.Deleted || a.local != nil || a.force || a.held {
			continue
		}

		clash, err := ap.spelledOtherwise(ctx, a.remote.Path, seen)
		if err != nil {
			return err
		}

		if clash == "" {
			continue
		}

		// The same name in another Unicode normalisation is one entry under
		// two spellings, not two entries: this machine's takes the peer's,
		// and the peer's version is applied over it as usual.
		adopted, err := ap.adoptSpelling(ctx, a, clash, seen)
		if err != nil {
			return err
		}

		if adopted {
			continue
		}

		ap.e.log.Warn("a peer's path differs only in case from one here, which this volume cannot hold apart",
			"peer", ap.b.peer, "project", ap.b.ref.Project.Name,
			"path", a.remote.Path, "here", clash)

		a.caseClash = clash
		a.op = opSkip
		a.loser = false
		a.conflicts = nil
		a.children = nil
	}

	return nil
}

// adoptSpelling renames this machine's entry to the peer's spelling when the
// two differ only in Unicode normalisation — the composed and decomposed
// forms of å, which a Mac's volume holds as one name (decision BZ). Composed
// is what Linux, git and the web write, and a decomposed name here is
// usually a copy that came from somewhere else; there is nothing to keep
// apart. It reports whether it did: case is a real difference and is left to
// the clash.
func (ap *applier) adoptSpelling(ctx context.Context, a *action, here string, seen map[string]string) (bool, error) {
	depth := strings.Count(here, "/") + 1
	parts := strings.SplitN(a.remote.Path, "/", depth+1)
	theirs := strings.Join(parts[:depth], "/")

	if here == theirs || norm.NFC.String(here) != norm.NFC.String(theirs) {
		return false, nil
	}

	dir, base, err := openAt(ap.dirs, ap.b.ref.Project.Name, theirs, false)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}

	if err != nil {
		return false, err
	}

	defer func() { _ = dir.Close() }()

	err = treefs.Rename(dir, path.Base(here), dir, base)
	if err != nil {
		return false, err //nolint:wrapcheck // a link error already
	}

	real, err := realName(dir, base)
	if err != nil || real != base {
		// The volume kept its spelling; this is a clash after all.
		return false, err
	}

	ap.e.log.Info("renamed an entry to a peer's spelling of the same name",
		"peer", ap.b.peer, "project", ap.b.ref.Project.Name, "from", here, "to", theirs)

	seen[pathsafe.FoldKey(theirs)] = theirs

	// The scanner turns the old spelling's rows into tombstones.
	a.rescan = true

	// When the renamed entry is the path itself, it is what the peer's
	// version replaces: the local row, under the new spelling, lets the
	// fetch reuse what is already here and the swap put the old content in
	// the trash as overwritten rather than among the conflicts.
	if theirs == a.remote.Path {
		locals, _, err := ap.e.st.localEntries(ctx, ap.b.ref.Project.ID, []string{here})
		if err != nil {
			return false, err
		}

		if local := locals[here]; local != nil && !local.Deleted {
			moved := *local
			moved.Path = theirs
			a.local = &moved
		}
	}

	return true, nil
}

// spelledOtherwise returns the live path here that p, or a directory on the
// way to it, folds onto under a different spelling, or "" when there is
// none.
func (ap *applier) spelledOtherwise(ctx context.Context, p string, seen map[string]string) (string, error) {
	var prefixes []string

	for dir := p; dir != "." && dir != "/" && dir != ""; dir = path.Dir(dir) {
		prefixes = append(prefixes, dir)
	}

	// Shortest first, so that a directory's clash is the one named.
	for i := len(prefixes) - 1; i >= 0; i-- {
		prefix := prefixes[i]
		key := pathsafe.FoldKey(prefix)

		spelled, known := seen[key]
		if !known {
			err := ap.e.st.db.QueryRowContext(ctx, `
SELECT path FROM entry
WHERE project = ? AND deleted = 0 AND fold_key = ? AND path <> ?
LIMIT 1`, ap.b.ref.Project.ID, key, prefix).Scan(&spelled)

			switch {
			case errors.Is(err, sql.ErrNoRows):
				spelled = prefix
			case err != nil:
				return "", fmt.Errorf("look for %q under another spelling: %w", prefix, err)
			}

			seen[key] = spelled
		}

		if spelled != prefix {
			return spelled, nil
		}
	}

	return "", nil
}

// storeCaseClashes keeps the peer's version of each clash among the
// conflicts, with the content the fetch brought into the temporary
// directory.
func (ap *applier) storeCaseClashes() error {
	for _, a := range ap.acts {
		if a.caseClash == "" {
			continue
		}

		err := ap.keepClash(a)
		if err != nil {
			return err
		}
	}

	return nil
}

// keepClash keeps a clash's version among the conflicts: the fetched file
// itself, or — for a directory, a symlink, or content the peer no longer
// had — the record alone.
func (ap *applier) keepClash(a *action) error {
	r := a.remote

	c := Conflict{
		ID: newID(), folder: ap.b.ref.Folder.ID, Project: ap.b.ref.Project.Name,
		Path: r.Path, Kind: r.Kind, Reason: ConflictCase,
		LoserHash: r.Hash, LoserMtimeNS: r.MtimeNS,
		LoserPeer: r.ModifiedBy, WinnerPeer: ap.e.self, Created: time.Now(),
	}

	if r.Kind == index.File && a.tmpName != "" && !a.unavailable {
		c.ID = strings.TrimSuffix(a.tmpName, tmpSuffix)

		err := treefs.Rename(ap.dirs.tmp, a.tmpName, ap.dirs.conflicts, c.ID)
		if err != nil {
			return err //nolint:wrapcheck // a link error already
		}

		a.tmpName = ""
		c.Stored = true
	} else {
		// A directory or a symlink has nothing to keep; the peers keep
		// theirs.
		c.Resolved = true
	}

	a.conflicts = append(a.conflicts, c)

	return nil
}

// realName is the spelling an existing entry has in its directory, when
// name finds it on a volume that folds names. It is name itself on any
// other, and when the entry is spelled that way.
func realName(dir *treefs.Dir, name string) (string, error) {
	names, err := dir.ReadNames()
	if err != nil {
		return "", err //nolint:wrapcheck // a path error already
	}

	key := pathsafe.FoldKey(name)
	found := name

	for _, n := range names {
		if n == name {
			return name, nil
		}

		if pathsafe.FoldKey(n) == key {
			found = n
		}
	}

	return found, nil
}
