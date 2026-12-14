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
