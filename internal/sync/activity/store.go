package activity

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

type storedProject struct {
	id           int64
	name         string
	scanned      bool
	state        State
	since        time.Time
	lastActivity time.Time
	nextScan     time.Time
}

// load reads a parent folder's projects and their stored activity; state
// is empty for a project that has none yet.
func (m *Manager) load(ctx context.Context, folder int64) ([]storedProject, error) {
	rows, err := m.db.QueryContext(ctx, `
SELECT p.id, p.name, p.scanned_ns, a.state, a.state_since_ns,
       a.last_activity_ns, a.next_scan_ns
FROM project AS p LEFT JOIN project_activity AS a ON a.project = p.id
WHERE p.folder = ? ORDER BY p.id`, folder)
	if err != nil {
		return nil, fmt.Errorf("load project activity: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var out []storedProject

	for rows.Next() {
		var (
			sp                             storedProject
			scanned, since, last, nextScan sql.NullInt64
			state                          sql.NullString
		)

		err := rows.Scan(&sp.id, &sp.name, &scanned, &state, &since, &last, &nextScan)
		if err != nil {
			return nil, fmt.Errorf("read project activity: %w", err)
		}

		sp.scanned = scanned.Valid
		sp.state = State(state.String)
		sp.since = fromNS(since.Int64)
		sp.lastActivity = fromNS(last.Int64)
		sp.nextScan = fromNS(nextScan.Int64)

		out = append(out, sp)
	}

	err = rows.Err()
	if err != nil {
		return nil, fmt.Errorf("read project activity: %w", err)
	}

	return out, nil
}

// save stores a project's activity. A failure is logged: the state in
// memory is what runs, and the next save catches up.
func (m *Manager) save(ctx context.Context, p *project) {
	_, err := m.db.ExecContext(ctx, `
INSERT INTO project_activity(project, state, state_since_ns, last_activity_ns, next_scan_ns)
VALUES (?, ?, ?, ?, ?)
ON CONFLICT(project) DO UPDATE SET
       state = excluded.state, state_since_ns = excluded.state_since_ns,
       last_activity_ns = excluded.last_activity_ns,
       next_scan_ns = excluded.next_scan_ns`,
		p.id, string(p.state), toNS(p.since), toNS(p.lastActivity), toNS(p.nextScan))
	if err != nil {
		m.logger.WarnContext(ctx, "could not store project activity",
			"project", p.name, "err", err)

		return
	}

	p.savedActivity = p.lastActivity
}

func toNS(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}

	return t.UnixNano()
}

func fromNS(ns int64) time.Time {
	if ns == 0 {
		return time.Time{}
	}

	return time.Unix(0, ns)
}
