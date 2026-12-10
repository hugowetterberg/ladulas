package activity

import (
	"context"
	"slices"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/scanner"
)

// enqueue asks for dir ("" for the whole project) to be scanned once delay
// has passed. Requests for the same project are collected until then and
// scanned together.
func (m *Manager) enqueue(p *project, dir string, delay time.Duration) {
	ps := m.pending[p]
	if ps == nil {
		ps = &pendingScan{dirs: make(map[string]bool)}
		m.pending[p] = ps
	}

	if dir == "" {
		ps.whole = true
	} else {
		ps.dirs[dir] = true
	}

	if ps.queued {
		return
	}

	if delay <= 0 {
		if ps.timer != nil {
			ps.timer.Stop()
		}

		m.markReady(p, ps)

		return
	}

	if ps.timer == nil {
		ps.timer = time.AfterFunc(delay, func() {
			m.mu.Lock()
			defer m.mu.Unlock()

			if m.pending[p] == ps && !ps.queued {
				m.markReady(p, ps)
			}
		})
	}
}

func (m *Manager) markReady(p *project, ps *pendingScan) {
	ps.queued = true

	m.ready = append(m.ready, p)

	select {
	case m.readyCh <- struct{}{}:
	default:
	}
}

// worker runs the scans that are ready, one at a time.
func (m *Manager) worker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.readyCh:
		}

		for ctx.Err() == nil {
			m.mu.Lock()

			if len(m.ready) == 0 {
				m.mu.Unlock()

				break
			}

			p := m.ready[0]
			m.ready = m.ready[1:]
			ps := m.pending[p]
			delete(m.pending, p)

			scanned := p.scanned
			f := p.folder.f
			name := p.name

			m.mu.Unlock()

			m.runScan(ctx, p, ps, scanned, f.FolderID, name)
		}
	}
}

// scanDirs collapses the requested paths: one under another is covered by
// it, and too many are scanned as the whole project.
func scanDirs(ps *pendingScan) []string {
	if ps.whole || len(ps.dirs) > maxScanDirs {
		return []string{""}
	}

	dirs := make([]string, 0, len(ps.dirs))

	for d := range ps.dirs {
		dirs = append(dirs, d)
	}

	slices.Sort(dirs)

	out := dirs[:0]

	for _, d := range dirs {
		if len(out) > 0 && isUnder(d, out[len(out)-1]) {
			continue
		}

		out = append(out, d)
	}

	return out
}

func (m *Manager) runScan(
	ctx context.Context, p *project, ps *pendingScan, scanned bool,
	folderID, name string,
) {
	dirs := scanDirs(ps)

	m.mu.Lock()
	f := p.folder.f
	m.mu.Unlock()

	var (
		changes  int
		firstErr error
		demoted  []scanner.Demotion
	)

	for _, dir := range dirs {
		res, err := m.sc.ScanDir(ctx, f, name, dir)
		if ctx.Err() != nil {
			return
		}

		if err != nil {
			m.logger.WarnContext(ctx, "scan failed",
				"folder_id", folderID, "project", name, "dir", dir, "err", err)

			if firstErr == nil {
				firstErr = err
			}

			continue
		}

		changes += len(res.Changes)
		demoted = append(demoted, res.Demoted...)
	}

	m.mu.Lock()

	if ps.scheduled {
		m.scheduledInFlight = false
	}

	if len(dirs) > 0 && dirs[0] == "" && firstErr == nil {
		p.scanned = true
	}

	// The first scan of a project indexes everything as new; that is
	// not someone working on it.
	if changes > 0 && scanned {
		m.touch(ctx, p, ReasonLocalChange)
	}

	if p.state == Active {
		m.demoteDataDirs(p, demoted)
	}

	m.mu.Unlock()

	if m.opts.OnScan != nil {
		m.opts.OnScan(ScanEvent{
			FolderID:  folderID,
			Project:   name,
			Dirs:      dirs,
			Scheduled: ps.scheduled,
			Changes:   changes,
			Err:       firstErr,
		})
	}
}

// demoteDataDirs demotes the directories a scan found holding more data
// files than the threshold, if they are still watched: they filled up
// since their watches were added.
func (m *Manager) demoteDataDirs(p *project, found []scanner.Demotion) {
	for _, d := range found {
		if d.Reason != scanner.DemotedByDataFiles {
			continue
		}

		known := slices.ContainsFunc(p.demoted, func(o scanner.Demotion) bool {
			return isUnder(d.Path, o.Path)
		})
		if known {
			continue
		}

		m.dropUnder(p, d.Path)
		p.demoted = append(p.demoted, d)
	}
}
