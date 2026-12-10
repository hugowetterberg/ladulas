package gitsync

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"
)

type store struct {
	db *sql.DB
}

// stashBasePrefix names the rows of git_ref_base that hold stash entries
// rather than refs. No ref name starts with it.
const stashBasePrefix = "stash@"

// repoRow is a repository as the index has it.
type repoRow struct {
	key        RepoKey
	folderPath string
	project    int64
}

const repoSelect = `
SELECT DISTINCT f.folder_id, f.path, p.id, p.name, e.path
FROM entry e
JOIN project p ON p.id = e.project
JOIN parent_folder f ON f.id = p.folder`

func scanRepoRows(rows *sql.Rows) ([]repoRow, []string, error) {
	defer func() { _ = rows.Close() }()

	var (
		out   []repoRow
		paths []string
	)

	for rows.Next() {
		var (
			r repoRow
			p string
		)

		err := rows.Scan(&r.key.FolderID, &r.folderPath, &r.project, &r.key.Project, &p)
		if err != nil {
			return nil, nil, fmt.Errorf("read repository row: %w", err)
		}

		out = append(out, r)
		paths = append(paths, p)
	}

	err := rows.Err()
	if err != nil {
		return nil, nil, fmt.Errorf("read repository rows: %w", err)
	}

	return out, paths, nil
}

// repos lists every live .git directory in the index.
func (s *store) repos(ctx context.Context) ([]repoRow, error) {
	rows, err := s.db.QueryContext(ctx, repoSelect+`
WHERE e.kind = 'dir' AND e.deleted = 0
AND (e.path = '.git' OR e.path LIKE '%/.git')`)
	if err != nil {
		return nil, fmt.Errorf("list repositories: %w", err)
	}

	out, paths, err := scanRepoRows(rows)
	if err != nil {
		return nil, err
	}

	for i := range out {
		out[i].key.GitDir = paths[i]
	}

	return out, nil
}

// changedRepos lists the repositories in which the index has seen a
// change to something that is replicated since the sequence number
// after: a ref, HEAD, the stash, or the .git directory itself. The index
// file, objects and the other reflogs are not among them, so a
// "git status" or a gc leads to nothing.
func (s *store) changedRepos(ctx context.Context, after int64) ([]repoRow, error) {
	rows, err := s.db.QueryContext(ctx, repoSelect+`
WHERE e.seq > ?
AND (e.path = '.git' OR e.path LIKE '.git/%'
     OR e.path LIKE '%/.git' OR e.path LIKE '%/.git/%')`, after)
	if err != nil {
		return nil, fmt.Errorf("list changed repositories: %w", err)
	}

	all, paths, err := scanRepoRows(rows)
	if err != nil {
		return nil, err
	}

	var (
		out  []repoRow
		seen = make(map[RepoKey]bool)
	)

	for i, r := range all {
		gitDir, inside, ok := splitGitPath(paths[i])
		if !ok || !refRelevant(inside) {
			continue
		}

		r.key.GitDir = gitDir
		if seen[r.key] {
			continue
		}

		seen[r.key] = true

		out = append(out, r)
	}

	return out, nil
}

// splitGitPath splits a path at its .git component: "sub/.git/refs/x"
// gives "sub/.git" and "refs/x".
func splitGitPath(p string) (gitDir, inside string, ok bool) {
	parts := strings.Split(p, "/")

	for i, c := range parts {
		if c == ".git" {
			return strings.Join(parts[:i+1], "/"), strings.Join(parts[i+1:], "/"), true
		}
	}

	return "", "", false
}

// refRelevant reports whether a change at a path inside a .git directory
// can change what is replicated.
func refRelevant(inside string) bool {
	switch {
	case inside == "", inside == headRef, inside == "packed-refs",
		inside == "reftable", inside == objectsDir, inside == refsDir,
		inside == "logs/refs/stash":
		return true
	case path.Ext(inside) == ".lock":
		return false
	default:
		return strings.HasPrefix(inside, "refs/")
	}
}

// signature summarises what the index holds of a repository's refs: how
// many live entries, and the highest sequence number among them. It
// changes when a ref, HEAD or the stash is written, added or removed.
type signature struct {
	count  int64
	maxSeq int64
}

// repoSignature computes a repository's signature from live entries
// only, so that it does not depend on tombstones still being there.
func (s *store) repoSignature(ctx context.Context, project int64, gitDir string) (signature, error) {
	var sig signature

	err := s.db.QueryRowContext(ctx, `
SELECT count(*), coalesce(max(seq), 0) FROM entry
WHERE project = ? AND deleted = 0
AND ((path >= ? AND path < ?) OR path IN (?, ?, ?, ?, ?, ?, ?))`,
		project, gitDir+"/refs/", gitDir+"/refs0",
		gitDir, gitDir+"/HEAD", gitDir+"/packed-refs", gitDir+"/logs/refs/stash",
		gitDir+"/reftable", gitDir+"/objects", gitDir+"/refs",
	).Scan(&sig.count, &sig.maxSeq)
	if err != nil {
		return sig, fmt.Errorf("read repository signature: %w", err)
	}

	return sig, nil
}

// currentSeq is the index's sequence number.
func (s *store) currentSeq(ctx context.Context) (int64, error) {
	var seq int64

	err := s.db.QueryRowContext(ctx, `SELECT seq FROM index_seq WHERE id = 1`).Scan(&seq)
	if err != nil {
		return 0, fmt.Errorf("read sequence: %w", err)
	}

	return seq, nil
}

// project finds a project by its parent folder's shared ID and its name.
func (s *store) project(ctx context.Context, folderID, name string) (id int64, folderPath string, ok bool, _ error) {
	err := s.db.QueryRowContext(ctx, `
SELECT p.id, f.path FROM project p JOIN parent_folder f ON f.id = p.folder
WHERE f.folder_id = ? AND p.name = ?`, folderID, name).Scan(&id, &folderPath)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", false, nil
	}

	if err != nil {
		return 0, "", false, fmt.Errorf("find project: %w", err)
	}

	return id, folderPath, true, nil
}

// paused reports whether this machine paused a project.
func (s *store) paused(ctx context.Context, project int64) (bool, error) {
	var paused bool

	err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM project_pause WHERE project = ?)`, project).Scan(&paused)
	if err != nil {
		return false, fmt.Errorf("read project pause: %w", err)
	}

	return paused, nil
}

// projectSeq is the highest sequence number among a project's entries.
func (s *store) projectSeq(ctx context.Context, project int64) (int64, error) {
	var seq int64

	err := s.db.QueryRowContext(ctx,
		`SELECT coalesce(max(seq), 0) FROM entry WHERE project = ?`, project).Scan(&seq)
	if err != nil {
		return 0, fmt.Errorf("read project sequence: %w", err)
	}

	return seq, nil
}

// base reads what this machine and a peer last agreed on for a
// repository: the refs, and the stash entries.
func (s *store) base(
	ctx context.Context, peer string, project int64, gitDir string,
) (refs map[string]string, stash map[string]bool, _ error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT name, value FROM git_ref_base WHERE peer = ? AND project = ? AND repo = ?`,
		peer, project, gitDir)
	if err != nil {
		return nil, nil, fmt.Errorf("read ref base: %w", err)
	}

	defer func() { _ = rows.Close() }()

	refs = make(map[string]string)
	stash = make(map[string]bool)

	for rows.Next() {
		var name, value string

		err := rows.Scan(&name, &value)
		if err != nil {
			return nil, nil, fmt.Errorf("read ref base: %w", err)
		}

		if oid, ok := strings.CutPrefix(name, stashBasePrefix); ok {
			stash[oid] = true
		} else {
			refs[name] = value
		}
	}

	err = rows.Err()
	if err != nil {
		return nil, nil, fmt.Errorf("read ref base: %w", err)
	}

	return refs, stash, nil
}

// setBase replaces the base of a repository with a peer. A peer that
// has been forgotten meanwhile has no row to hang it on; that is not an
// error.
func (s *store) setBase(
	ctx context.Context, peer string, project int64, gitDir string,
	refs map[string]string, stash map[string]bool,
) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}

	defer func() { _ = tx.Rollback() }()

	var known int

	err = tx.QueryRowContext(ctx,
		`SELECT count(*) FROM peer WHERE id = ?`, peer).Scan(&known)
	if err != nil {
		return fmt.Errorf("find peer: %w", err)
	}

	if known == 0 {
		return nil
	}

	_, err = tx.ExecContext(ctx, `
DELETE FROM git_ref_base WHERE peer = ? AND project = ? AND repo = ?`,
		peer, project, gitDir)
	if err != nil {
		return fmt.Errorf("clear ref base: %w", err)
	}

	stmt, err := tx.PrepareContext(ctx, `
INSERT INTO git_ref_base(peer, project, repo, name, value) VALUES (?, ?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("prepare ref base write: %w", err)
	}

	defer func() { _ = stmt.Close() }()

	for name, value := range refs {
		_, err := stmt.ExecContext(ctx, peer, project, gitDir, name, value)
		if err != nil {
			return fmt.Errorf("write ref base: %w", err)
		}
	}

	for oid := range stash {
		_, err := stmt.ExecContext(ctx, peer, project, gitDir, stashBasePrefix+oid, oid)
		if err != nil {
			return fmt.Errorf("write stash base: %w", err)
		}
	}

	err = tx.Commit()
	if err != nil {
		return fmt.Errorf("commit: %w", err)
	}

	return nil
}

// dropBase forgets what was agreed on for a repository: with one peer,
// or with every peer when peer is empty. A repository that is deleted
// and made again starts from nothing.
func (s *store) dropBase(ctx context.Context, peer string, project int64, gitDir string) error {
	q := `DELETE FROM git_ref_base WHERE project = ? AND repo = ?`
	args := []any{project, gitDir}

	if peer != "" {
		q += ` AND peer = ?`

		args = append(args, peer)
	}

	_, err := s.db.ExecContext(ctx, q, args...)
	if err != nil {
		return fmt.Errorf("drop ref base: %w", err)
	}

	return nil
}

// setIndexPending records that a repository's index has to be rebuilt.
func (s *store) setIndexPending(ctx context.Context, project int64, gitDir string) error {
	_, err := s.db.ExecContext(ctx, `
INSERT INTO git_index_pending(project, repo, created_ns) VALUES (?, ?, ?)
ON CONFLICT DO NOTHING`, project, gitDir, time.Now().UnixNano())
	if err != nil {
		return fmt.Errorf("record pending index rebuild: %w", err)
	}

	return nil
}

func (s *store) clearIndexPending(ctx context.Context, project int64, gitDir string) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM git_index_pending WHERE project = ? AND repo = ?`, project, gitDir)
	if err != nil {
		return fmt.Errorf("clear pending index rebuild: %w", err)
	}

	return nil
}

// indexPending lists the repositories whose index has to be rebuilt.
func (s *store) indexPending(ctx context.Context) ([]repoRow, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT f.folder_id, f.path, p.id, p.name, g.repo
FROM git_index_pending g
JOIN project p ON p.id = g.project
JOIN parent_folder f ON f.id = p.folder`)
	if err != nil {
		return nil, fmt.Errorf("list pending index rebuilds: %w", err)
	}

	out, paths, err := scanRepoRows(rows)
	if err != nil {
		return nil, err
	}

	for i := range out {
		out[i].key.GitDir = paths[i]
	}

	return out, nil
}
