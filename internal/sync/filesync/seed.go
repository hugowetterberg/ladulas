package filesync

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
	"github.com/hugowetterberg/ladulas/internal/sync/treefs"
	peerv1 "github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1"
)

// A parent folder joined with "our copy wins" seeds from the machine it
// was shared from. Until it has caught up with that machine:
//
//   - this machine announces nothing for the folder, and says so in its
//     hello (FolderState.seeding), so that no peer waits for an index from
//     it. Every version it holds of the folder is then one that no other
//     machine has seen;
//   - a peer's version that is concurrent with a local one wins, whoever
//     made it and whatever the mtimes say, and is taken as it stands rather
//     than merged: the local version, never announced, can be forgotten.
//     The local content is kept as a conflict loser (ConflictSeed); a local
//     file the peer deleted goes to the trash;
//   - the machine it seeds from sends a RoundDone once everything it had
//     when the stream opened is out. When every project worker has applied
//     what came before it, this machine has caught up;
//   - with mirror, the files that no peer has announced (their version is
//     this machine's alone) then go to the trash, except what a peer may
//     have without announcing it: ignored paths, large files held back by
//     either side, git's own files, projects the seeding peer does not
//     take part in;
//   - the seed row goes, the streams are reopened, and the folder is
//     announced like any other.
//
// The seed is a decision of this machine alone: no peer decides anything
// differently because of it, so a peer on an older build syncs with a
// seeding machine as with any other. It only cannot end the seed, since
// it sends no RoundDone; the seed is then ended by hand (EndSeed).

// ConflictSeed is the reason of a conflict a seed settled: the local
// version lost to a peer's because the folder was joined with "our copy
// wins".
const ConflictSeed = "seed"

// trashSeedMirror is the trash reason of a file the mirror pass removed:
// no peer had it.
const trashSeedMirror = "seed-mirror"

// trashSeedDeleted is the trash reason of a local file a peer had deleted,
// removed during a seed rather than winning as an edit.
const trashSeedDeleted = "seed-deleted"

// SeedInfo describes a folder's seed.
type SeedInfo struct {
	// From is the machine whose copy wins.
	From    string
	Mirror  bool
	Started time.Time
	// Waiting says what the seed waits for, in a few words.
	Waiting string
}

type seedRow struct {
	from    string
	mirror  bool
	started time.Time
}

func (s *store) seed(ctx context.Context, folder int64) (seedRow, bool, error) {
	var (
		r         seedRow
		mirror    int64
		startedNS int64
	)

	err := s.db.QueryRowContext(ctx,
		`SELECT from_peer, mirror, started_ns FROM folder_seed WHERE folder = ?`, folder,
	).Scan(&r.from, &mirror, &startedNS)
	if errors.Is(err, sql.ErrNoRows) {
		return seedRow{}, false, nil
	}

	if err != nil {
		return seedRow{}, false, fmt.Errorf("read seed: %w", err)
	}

	r.mirror = mirror != 0
	r.started = time.Unix(0, startedNS)

	return r, true, nil
}

// seedingFolders returns the parent folders that are seeding, by row ID.
func (s *store) seedingFolders(ctx context.Context) (map[int64]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT folder FROM folder_seed`)
	if err != nil {
		return nil, fmt.Errorf("list seeds: %w", err)
	}

	defer func() { _ = rows.Close() }()

	out := make(map[int64]bool)

	for rows.Next() {
		var id int64

		err := rows.Scan(&id)
		if err != nil {
			return nil, fmt.Errorf("read seed: %w", err)
		}

		out[id] = true
	}

	err = rows.Err()
	if err != nil {
		return nil, fmt.Errorf("list seeds: %w", err)
	}

	return out, nil
}

// StartSeed makes a parent folder seed from a peer. Call it as the folder
// is joined, before the engine is woken for it: a folder takes part in
// sync only after its first scan, so a seed started before then covers
// everything the folder will ever have received.
func (e *Engine) StartSeed(ctx context.Context, folderID, from string, mirror bool) error {
	f, ok, err := e.folder(ctx, folderID)
	if err != nil {
		return err
	}

	if !ok {
		return fmt.Errorf("parent folder %q: %w", folderID, index.ErrNotFound)
	}

	if from == "" || from == e.self {
		return errors.New("a seed needs another machine to seed from")
	}

	_, err = e.st.db.ExecContext(ctx, `
INSERT INTO folder_seed(folder, from_peer, mirror, started_ns) VALUES (?, ?, ?, ?)
ON CONFLICT(folder) DO NOTHING`,
		f.ID, from, boolInt(mirror), time.Now().UnixNano())
	if err != nil {
		return fmt.Errorf("record seed: %w", err)
	}

	e.log.Info("parent folder seeds from a peer", "folder_id", folderID, "peer", from, "mirror", mirror)

	return nil
}

// EndSeed ends a folder's seed now, without the mirror pass. A folder that
// is not seeding is left as it is.
func (e *Engine) EndSeed(ctx context.Context, folderID string) error {
	f, ok, err := e.folder(ctx, folderID)
	if err != nil {
		return err
	}

	if !ok {
		return fmt.Errorf("parent folder %q: %w", folderID, index.ErrNotFound)
	}

	return e.endSeed(ctx, f, "ended by hand")
}

func (e *Engine) endSeed(ctx context.Context, f index.Folder, why string) error {
	res, err := e.st.db.ExecContext(ctx, `DELETE FROM folder_seed WHERE folder = ?`, f.ID)
	if err != nil {
		return fmt.Errorf("end seed: %w", err)
	}

	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("end seed: %w", err)
	}

	if n == 0 {
		return nil
	}

	e.log.Info("parent folder's seed ended", "folder_id", f.FolderID, "how", why)

	// The next hello lists the folder as an ordinary one, and the
	// announcer sends what this machine has.
	e.closeSessions("a parent folder's seed ended")

	return nil
}

// Seed reports a folder's seed, if it is seeding.
func (e *Engine) Seed(ctx context.Context, folderID string) (SeedInfo, bool, error) {
	f, ok, err := e.folder(ctx, folderID)
	if err != nil || !ok {
		return SeedInfo{}, false, err
	}

	r, ok, err := e.st.seed(ctx, f.ID)
	if err != nil || !ok {
		return SeedInfo{}, false, err
	}

	info := SeedInfo{From: r.from, Mirror: r.mirror, Started: r.started}

	ready, err := e.ready(ctx, f.ID)
	if err != nil {
		return SeedInfo{}, false, err
	}

	e.mu.Lock()
	s := e.sessions[r.from]
	waiting := e.seedWaiting[f.ID]
	e.mu.Unlock()

	switch {
	case !ready:
		info.Waiting = "this machine's first scan"
	case waiting != "":
		info.Waiting = waiting
	case s == nil || !s.established.Load():
		info.Waiting = "the machine it seeds from to connect"
	case !s.remoteServesSeeds:
		info.Waiting = "an end by hand: the machine it seeds from cannot end a seed"
	default:
		info.Waiting = "the first round of changes"
	}

	return info, true, nil
}

func (e *Engine) setSeedWaiting(folder int64, what string) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if what == "" {
		delete(e.seedWaiting, folder)
	} else {
		e.seedWaiting[folder] = what
	}

	e.changedLocked()
}

// --- The serving side ------------------------------------------------

// sendRoundDone tells a seeding peer that the first round of
// announcements is out, for the folders in it that were announced whole.
func (s *session) sendRoundDone(announced []string) error {
	var ids []string

	for _, id := range announced {
		if s.remoteSeeding[id] {
			ids = append(ids, id)
		}
	}

	if len(ids) == 0 {
		return nil
	}

	msg := peerv1.RoundDone{FolderIds: ids}

	if s.e.opts.RulePosition != nil {
		indexID, seq, err := s.e.opts.RulePosition(s.ctx)
		if err != nil {
			return err
		}

		msg.RuleIndexId, msg.RuleSeq = indexID, counter(seq)
	}

	return s.send(&peerv1.SyncMessage{Message: &peerv1.SyncMessage_RoundDone{RoundDone: &msg}})
}

// --- The seeding side ------------------------------------------------

// barrier is queued behind a project's batches; it runs once they have
// been applied.
type barrier func()

// onRoundDone starts the end of every seed the round completes: once each
// project worker of the folder has applied what came before the message,
// this machine has caught up with the peer.
func (s *session) onRoundDone(m *peerv1.RoundDone) error {
	e := s.e

	for _, id := range m.GetFolderIds() {
		f, ok, err := e.folder(s.ctx, id)
		if err != nil {
			return err
		}

		if !ok || !s.listed(id) {
			continue
		}

		r, seeding, err := e.st.seed(s.ctx, f.ID)
		if err != nil {
			return err
		}

		if !seeding || r.from != s.peer {
			continue
		}

		projects, err := e.ix.Projects(s.ctx, f.ID)
		if err != nil {
			return err //nolint:wrapcheck // already descriptive
		}

		// What the seed needs of this session, copied now: the session
		// may be gone by the time the workers are through.
		caught := caughtUp{
			folder: f, peer: s.peer, mirror: r.mirror,
			ruleIndexID: m.GetRuleIndexId(), ruleSeq: localSeq(m.GetRuleSeq()),
			remote:   make(map[string]*peerv1.ProjectState),
			withheld: make(map[string]map[string]bool),
		}

		for key, st := range s.remote {
			if key.folderID == id {
				caught.remote[key.name] = st
			}
		}

		s.mu.Lock()

		for key, w := range s.seedWithheld {
			if key.folderID == id {
				caught.withheld[key.name] = maps.Clone(w)
			}
		}

		var workers []*projectWorker

		for _, p := range projects {
			if w := s.workers[p.ID]; w != nil {
				workers = append(workers, w)
			}
		}

		pending := len(workers)

		done := func() {
			e.goTracked(func() { e.seedCaughtUp(caught) })
		}

		if pending == 0 {
			s.mu.Unlock()
			done()

			continue
		}

		for _, w := range workers {
			w.queue = append(w.queue, &batch{barrier: func() {
				s.mu.Lock()
				pending--
				last := pending == 0
				s.mu.Unlock()

				if last {
					done()
				}
			}})

			select {
			case w.signal <- struct{}{}:
			default:
			}
		}

		s.mu.Unlock()

		e.setSeedWaiting(f.ID, "the last of the first round to be applied")
	}

	return nil
}

// caughtUp is a seed whose first round has been applied.
type caughtUp struct {
	folder      index.Folder
	peer        string
	mirror      bool
	ruleIndexID string
	ruleSeq     int64
	// remote is the seeding peer's hello for the folder's projects, by
	// name, and withheld the paths it held back, by project.
	remote   map[string]*peerv1.ProjectState
	withheld map[string]map[string]bool
}

// seedCaughtUp ends a seed whose first round has been applied: after the
// mirror pass, if the seed asked for one.
func (e *Engine) seedCaughtUp(c caughtUp) {
	ctx := e.ctx
	keepWaiting := false

	defer func() {
		if !keepWaiting {
			e.setSeedWaiting(c.folder.ID, "")
		}
	}()

	r, ok, err := e.st.seed(ctx, c.folder.ID)
	if err != nil || !ok || r.from != c.peer {
		// Ended by hand meanwhile, or the folder went.
		return
	}

	how := "caught up"

	if c.mirror {
		err := e.awaitRules(ctx, c)
		if err != nil {
			if ctx.Err() == nil {
				e.log.Warn("seed waits on: the seeding machine's rules", "folder_id", c.folder.FolderID, "err", err)
			}

			return
		}

		moved, err := e.mirror(ctx, c)
		if err != nil {
			if ctx.Err() == nil {
				e.log.Warn("seed's mirror pass failed; the seed stays until it is ended by hand or catches up again",
					"folder_id", c.folder.FolderID, "err", err)
				e.setSeedWaiting(c.folder.ID, "an end by hand: the mirror pass failed ("+err.Error()+")")

				keepWaiting = true
			}

			return
		}

		how = fmt.Sprintf("caught up, %d entries no peer had moved to the trash", moved)
	}

	err = e.endSeed(ctx, c.folder, how)
	if err != nil && ctx.Err() == nil {
		e.log.Warn("end seed", "folder_id", c.folder.FolderID, "err", err)
	}
}

// awaitRules waits until this machine has followed the seeding peer's
// rules as far as they went when its round ended. A path the peer ignores
// is one it never announces, and the mirror pass must know it is ignored
// rather than take it for one the peer does not have.
func (e *Engine) awaitRules(ctx context.Context, c caughtUp) error {
	if e.opts.RulesReached == nil {
		return nil
	}

	e.setSeedWaiting(c.folder.ID, "the rules of the machine it seeds from")

	for {
		ok, err := e.opts.RulesReached(ctx, c.peer, c.ruleIndexID, c.ruleSeq)
		if err != nil {
			return err
		}

		if ok {
			return nil
		}

		select {
		case <-time.After(time.Second):
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
}

// mirror moves to the trash the files and symlinks of the folder that no
// peer has announced, in the projects the seeding peer takes part in, and
// then the directories that are left empty and no peer had either. It
// returns how many entries it moved.
func (e *Engine) mirror(ctx context.Context, c caughtUp) (int, error) {
	e.setSeedWaiting(c.folder.ID, "the mirror pass")

	projects, err := e.ix.Projects(ctx, c.folder.ID)
	if err != nil {
		return 0, err //nolint:wrapcheck // already descriptive
	}

	dirs, err := openFolderDirs(c.folder)
	if err != nil {
		return 0, err
	}

	defer dirs.Close()

	moved := 0

	for _, p := range projects {
		st, ok := c.remote[p.Name]
		if !ok || st.GetOptedOut() || st.GetPaused() {
			// The peer announces nothing of it, so its absence there
			// says nothing.
			continue
		}

		n, err := e.mirrorProject(ctx, c, dirs, p, c.withheld[p.Name])
		moved += n

		if err != nil {
			return moved, fmt.Errorf("%s: %w", p.Name, err)
		}
	}

	return moved, nil
}

func (e *Engine) mirrorProject(
	ctx context.Context, c caughtUp, dirs *folderDirs, p index.Project, withheld map[string]bool,
) (int, error) {
	lock := e.projectLock(p.ID)

	lock.Lock()
	defer lock.Unlock()

	live, _, err := e.st.liveEntries(ctx, p.ID)
	if err != nil {
		return 0, err
	}

	rulesEngine, err := e.rules.Engine(ctx, c.folder.FolderID, p.Name)
	if err != nil {
		return 0, err //nolint:wrapcheck // already descriptive
	}

	gate, err := e.rules.LargeFileGate(ctx, c.folder.FolderID, p.Name)
	if err != nil {
		return 0, err //nolint:wrapcheck // already descriptive
	}

	var files, dirPaths []string

	for p, en := range live {
		switch {
		case !e.onlyOurs(en.Version):
		case hasGitComponent(p) || pathsafe.CheckPath(p) != nil:
		case rulesEngine.Ignored(p, en.Kind == index.Dir):
		case withheld[p]:
		case en.Kind == index.File && gate.Withheld(p, en.Size):
		case en.Kind == index.Dir:
			dirPaths = append(dirPaths, p)
		default:
			files = append(files, p)
		}
	}

	var trash []TrashItem

	now := time.Now()
	folds := e.foldsNames(c.folder.FolderID, dirs)

	for _, rel := range files {
		item, ok, err := e.trashUnannounced(dirs, c.folder.ID, p.Name, rel, live[rel], now, folds)
		if err != nil {
			return len(trash), e.recordTrash(ctx, trash, err)
		}

		if ok {
			trash = append(trash, item)
		}
	}

	// Deepest first, so that a directory emptied by the removal of its
	// own empty directories goes too. One that is not empty stays: it
	// holds something a peer has, or something ignored.
	slices.SortFunc(dirPaths, func(a, b string) int {
		return strings.Count(b, "/") - strings.Count(a, "/")
	})

	removedDirs := 0

	for _, rel := range dirPaths {
		dir, base, err := openAt(dirs, p.Name, rel, false)
		if err != nil {
			continue
		}

		err = dir.Rmdir(base)
		_ = dir.Close()

		if err == nil {
			removedDirs++
		}
	}

	err = e.recordTrash(ctx, trash, nil)
	if err != nil {
		return len(trash), err
	}

	if len(trash) > 0 || removedDirs > 0 {
		// The scanner records what is gone, as for any local deletion.
		e.rescan(ctx, projectRef{Folder: c.folder, Project: p}, "")
	}

	return len(trash) + removedDirs, nil
}

// onlyOurs reports whether a version was made on this machine alone: no
// peer contributed to it, so no peer announced it.
func (e *Engine) onlyOurs(v Version) bool {
	for peer := range v {
		if peer != e.self {
			return false
		}
	}

	return true
}

// trashUnannounced moves one file of the mirror pass to the trash, when it
// is still what the index has: a file edited since the last scan is left
// to the scanner, as an edit.
func (e *Engine) trashUnannounced(
	dirs *folderDirs, folder int64, project, rel string, en Entry, now time.Time, folds bool,
) (TrashItem, bool, error) {
	dir, base, err := openAt(dirs, project, rel, false)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, treefs.ErrNotDir) {
		return TrashItem{}, false, nil
	}

	if err != nil {
		return TrashItem{}, false, err
	}

	defer func() { _ = dir.Close() }()

	d, err := describe(dir, base)
	if err != nil {
		return TrashItem{}, false, err
	}

	if !d.exists || !d.matches(&en) {
		return TrashItem{}, false, nil
	}

	// On a volume that folds names, base can find an entry spelled
	// otherwise — one a peer's spelling was just given (decision BZ), which
	// is no longer the entry this row describes and is not ours to trash.
	if folds {
		real, err := realName(dir, base)
		if err != nil {
			return TrashItem{}, false, err
		}

		if real != base {
			return TrashItem{}, false, nil
		}
	}

	id := newID()

	err = treefs.Rename(dir, base, dirs.trash, id)
	if err != nil {
		return TrashItem{}, false, err //nolint:wrapcheck // a link error already
	}

	return TrashItem{
		ID: id, folder: folder, Project: project, Path: path.Clean(rel),
		Kind: d.kind, Hash: d.hash, Size: d.stat.Size,
		Reason: trashSeedMirror, Trashed: now,
	}, true, nil
}

// recordTrash records what the mirror pass moved, also when it stopped
// on cause: the files are in the trash either way.
func (e *Engine) recordTrash(ctx context.Context, items []TrashItem, cause error) error {
	if len(items) == 0 {
		return cause
	}

	err := e.st.inTx(ctx, func(tx *sql.Tx) error {
		for _, t := range items {
			err := putTrash(ctx, tx, t)
			if err != nil {
				return err
			}
		}

		return nil
	})

	return errors.Join(cause, err)
}

// hasGitComponent reports whether a path lies in or is a .git entry. The
// mirror pass leaves those alone: git sync carries a repository's refs and
// packs, file sync only part of the rest.
func hasGitComponent(p string) bool {
	for part := range strings.SplitSeq(p, "/") {
		if strings.EqualFold(part, ".git") {
			return true
		}
	}

	return false
}

// FolderPeer is how a peer stands with a parent folder.
type FolderPeer struct {
	// Connected: a sync stream with the peer is open, and what follows is
	// from its hello. Otherwise Shares says only that it took part in one
	// of the folder's projects when last connected.
	Connected bool
	Shares    bool
	FirstScan bool
	Seeding   bool
	// Label is what the peer calls the folder.
	Label string
}

// FolderPeers reports, by fingerprint, the peers that have a parent
// folder: those connected now whose hello lists it, and those that took
// part in one of its projects before. A peer that has neither is left out.
func (e *Engine) FolderPeers(ctx context.Context, folderID string) (map[string]FolderPeer, error) {
	f, ok, err := e.folder(ctx, folderID)
	if err != nil {
		return nil, err
	}

	if !ok {
		return nil, fmt.Errorf("parent folder %q: %w", folderID, index.ErrNotFound)
	}

	rows, err := e.st.db.QueryContext(ctx, `
SELECT DISTINCT pp.peer FROM peer_project pp
JOIN project p ON p.id = pp.project
WHERE p.folder = ?`, f.ID)
	if err != nil {
		return nil, fmt.Errorf("list the folder's peers: %w", err)
	}

	defer func() { _ = rows.Close() }()

	out := make(map[string]FolderPeer)

	for rows.Next() {
		var peer string

		err := rows.Scan(&peer)
		if err != nil {
			return nil, fmt.Errorf("read the folder's peer: %w", err)
		}

		out[peer] = FolderPeer{Shares: true}
	}

	err = rows.Err()
	if err != nil {
		return nil, fmt.Errorf("list the folder's peers: %w", err)
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	for id, s := range e.sessions {
		if !s.established.Load() {
			continue
		}

		fp := FolderPeer{
			Connected: true,
			Shares:    s.remoteFolders[folderID],
			FirstScan: s.remoteFirstScan[folderID],
			Seeding:   s.remoteSeeding[folderID],
			Label:     s.remoteLabels[folderID],
		}

		if !fp.Shares && !fp.FirstScan {
			delete(out, id)

			continue
		}

		out[id] = fp
	}

	return out, nil
}
