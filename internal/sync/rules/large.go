package rules

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/hugowetterberg/ladulas/internal/sync/index"
)

// Gate decides which large files of one project are synced: a file over
// the limit only when an approval matches it.
type Gate struct {
	limit   int64
	approve *Matcher
}

// LargeFileGate loads the gate of a project.
func (s *Store) LargeFileGate(ctx context.Context, folderID, project string) (*Gate, error) {
	m, err := s.Matcher(ctx, Approve, folderID, project)
	if err != nil {
		return nil, err
	}

	return &Gate{limit: s.limit, approve: m}, nil
}

// Withheld reports whether a live file of the given size is held back:
// it is over the limit and no approval matches it. Deletions, directories
// and symlinks are never held back, and neither is anything in .git,
// whose objects travel as packs.
func (g *Gate) Withheld(path string, size int64) bool {
	if g == nil || size <= g.limit || hasGitComponent(path) {
		return false
	}

	return !g.approve.Path(path, false).Matched
}

func hasGitComponent(p string) bool {
	for part := range strings.SplitSeq(p, "/") {
		if strings.EqualFold(part, ".git") {
			return true
		}
	}

	return false
}

// PendingFile is a large file waiting for an approval.
type PendingFile struct {
	FolderID string
	Project  string
	Path     string
	Size     int64
}

// PendingLargeFiles lists the large files that are held back for want of
// an approval, in one project, one parent folder (project "") or
// everywhere (both "").
func (s *Store) PendingLargeFiles(ctx context.Context, folderID, project string) ([]PendingFile, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT f.folder_id, p.name, e.path, e.size
FROM entry e
JOIN project p ON p.id = e.project
JOIN parent_folder f ON f.id = p.folder
WHERE e.kind = 'file' AND e.deleted = 0 AND e.size > ?
AND (? = '' OR f.folder_id = ?) AND (? = '' OR p.name = ?)
ORDER BY f.folder_id, p.name, e.path`,
		s.limit, folderID, folderID, project, project)
	if err != nil {
		return nil, fmt.Errorf("find large files: %w", err)
	}

	var found []PendingFile

	for rows.Next() {
		var pf PendingFile

		err := rows.Scan(&pf.FolderID, &pf.Project, &pf.Path, &pf.Size)
		if err != nil {
			_ = rows.Close()

			return nil, fmt.Errorf("read large file: %w", err)
		}

		found = append(found, pf)
	}

	err = errors.Join(rows.Err(), rows.Close())
	if err != nil {
		return nil, fmt.Errorf("find large files: %w", err)
	}

	gates := make(map[Scope]*Gate)

	var out []PendingFile

	for _, pf := range found {
		sc := ProjectScope(pf.FolderID, pf.Project)

		g, ok := gates[sc]
		if !ok {
			g, err = s.LargeFileGate(ctx, pf.FolderID, pf.Project)
			if err != nil {
				return nil, err
			}

			gates[sc] = g
		}

		if g.Withheld(pf.Path, pf.Size) {
			out = append(out, pf)
		}
	}

	return out, nil
}

// noteApprovals remembers a project's approvals as they are before this
// transaction changes them.
func (w *writer) noteApprovals(scope Scope) error {
	if scope.Tier != TierProject {
		return nil
	}

	if _, ok := w.approvals[scope]; ok {
		return nil
	}

	m, err := matcher(w.ctx, w.tx, Approve, scope.FolderID, scope.Project)
	if err != nil {
		return err
	}

	w.approvals[scope] = m

	return nil
}

// releaseApproved gives every large file that an approval in this
// transaction releases a new sequence number. File sync held it back and
// moved on; the new number makes file sync stamp it with a new version and
// send it, as it does any local change.
func (w *writer) releaseApproved() error {
	for scope, before := range w.approvals {
		after, err := matcher(w.ctx, w.tx, Approve, scope.FolderID, scope.Project)
		if err != nil {
			return err
		}

		was := &Gate{limit: w.s.limit, approve: before}
		now := &Gate{limit: w.s.limit, approve: after}

		err = w.releaseProject(scope, was, now)
		if err != nil {
			return err
		}
	}

	return nil
}

func (w *writer) releaseProject(scope Scope, was, now *Gate) error {
	ctx := w.ctx

	var project int64

	err := w.tx.QueryRowContext(ctx, `
SELECT p.id FROM project p JOIN parent_folder f ON f.id = p.folder
WHERE f.folder_id = ? AND p.name = ?`, scope.FolderID, scope.Project).Scan(&project)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("find project %s: %w", scope.Project, err)
	}

	// A path with an intent row is being applied from a peer, which has
	// it already.
	rows, err := w.tx.QueryContext(ctx, `
SELECT e.path, e.size FROM entry e
WHERE e.project = ? AND e.kind = 'file' AND e.deleted = 0 AND e.size > ?
AND NOT EXISTS (SELECT 1 FROM intent i WHERE i.project = e.project AND i.path = e.path)`,
		project, w.s.limit)
	if err != nil {
		return fmt.Errorf("find large files: %w", err)
	}

	var released []string

	for rows.Next() {
		var (
			path string
			size int64
		)

		err := rows.Scan(&path, &size)
		if err != nil {
			_ = rows.Close()

			return fmt.Errorf("read large file: %w", err)
		}

		if was.Withheld(path, size) && !now.Withheld(path, size) {
			released = append(released, path)
		}
	}

	err = errors.Join(rows.Err(), rows.Close())
	if err != nil {
		return fmt.Errorf("find large files: %w", err)
	}

	for _, path := range released {
		seq, err := index.NextSeq(ctx, w.tx)
		if err != nil {
			return err //nolint:wrapcheck // already descriptive
		}

		_, err = w.tx.ExecContext(ctx,
			`UPDATE entry SET seq = ? WHERE project = ? AND path = ?`, seq, project, path)
		if err != nil {
			return fmt.Errorf("release large file %q: %w", path, err)
		}
	}

	if len(released) > 0 {
		w.s.log.Info("approval released large files",
			"folder_id", scope.FolderID, "project", scope.Project, "files", len(released))
	}

	return nil
}
