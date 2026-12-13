package activity

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
	"github.com/hugowetterberg/ladulas/internal/sync/scanner"
	"github.com/hugowetterberg/ladulas/internal/sync/watch"
)

func checkProjectName(name string) bool {
	return pathsafe.CheckProjectName(name) == nil
}

// addWatch watches abs for ref. Watches in active projects count towards
// MaxWatches, and going over it is reported as watch.ErrLimit, like
// ENOSPC.
func (m *Manager) addWatch(abs string, ref *watchRef) error {
	old := m.watches[abs]
	isTree := ref.kind == treeWatch
	wasTree := old != nil && old.kind == treeWatch

	if isTree && !wasTree && m.treeWatches >= m.opts.MaxWatches {
		return watch.ErrLimit
	}

	// Adding a watched directory again is a no-op for the backend, and
	// repairs a watch it dropped behind our back.
	err := m.w.Add(abs)
	if err != nil {
		return fmt.Errorf("add watch: %w", err)
	}

	if old != nil && old.project != nil && old.project != ref.project {
		delete(old.project.watches, abs)
	}

	if isTree && !wasTree {
		m.treeWatches++
	} else if !isTree && wasTree {
		m.treeWatches--
	}

	m.watches[abs] = ref

	if ref.project != nil {
		ref.project.watches[abs] = true
	}

	return nil
}

func (m *Manager) removeWatch(abs string) {
	ref, ok := m.watches[abs]
	if !ok {
		return
	}

	delete(m.watches, abs)

	if ref.kind == treeWatch {
		m.treeWatches--
	}

	if ref.project != nil {
		delete(ref.project.watches, abs)
	}

	err := m.w.Remove(abs)
	if err != nil {
		m.logger.Debug("could not remove watch", "path", abs, "err", err)
	}
}

// dropUnder removes a project's watches at and below abs, and the
// demotions there, because the directory went away or was moved: a watch
// follows the directory, so it would report events under the old name.
func (m *Manager) dropUnder(p *project, rel string) {
	abs := p.abs(rel)

	for w := range p.watches {
		if w == abs || strings.HasPrefix(w, abs+string(filepath.Separator)) || rel == "" {
			m.removeWatch(w)
		}
	}

	kept := p.demoted[:0]

	for _, d := range p.demoted {
		if !isUnder(d.Path, rel) {
			kept = append(kept, d)
		}
	}

	p.demoted = kept
}

// rewatch brings an active project's watches in line with its tree: every
// directory that is neither ignored nor demoted is watched, and watches of
// directories that are gone are removed.
func (m *Manager) rewatch(ctx context.Context, p *project) {
	p.demoted = nil
	p.limited = false

	// The root project's directory is the parent folder, which has its
	// own watch; a tree watch there would take it over, and walk into
	// every project.
	if pathsafe.IsRoot(p.name) {
		return
	}

	seen := make(map[string]bool)

	root, err := os.OpenRoot(p.root())
	if err == nil {
		m.addTree(ctx, p, root, "", seen)

		_ = root.Close()
	}

	for abs := range p.watches {
		if !seen[abs] {
			m.removeWatch(abs)
		}
	}
}

// addTree watches the directory rel and everything below it that is
// neither ignored nor demoted. rel's ancestors are known to be neither.
func (m *Manager) addTree(ctx context.Context, p *project, root *os.Root, rel string, seen map[string]bool) {
	name := rel
	if name == "" {
		name = "."
	}

	info, err := root.Lstat(name)
	if err != nil || !info.IsDir() {
		return
	}

	entries, err := readDir(root, name)
	if err != nil {
		m.logger.DebugContext(ctx, "could not list directory to watch",
			"project", p.name, "dir", rel, "err", err)

		return
	}

	if rel != "" {
		match := p.engine.Demote.Self(rel, true)
		if match.Matched {
			p.demote(scanner.Demotion{
				Path: rel, Reason: scanner.DemotedByRule, Rule: match.String(),
			})

			return
		}
	}

	dataFiles := 0

	for _, de := range entries {
		if de.Type().IsRegular() && scanner.IsDataFile(de.Name()) {
			dataFiles++
		}
	}

	if dataFiles > m.opts.DataFileThreshold {
		p.demote(scanner.Demotion{
			Path: rel, Reason: scanner.DemotedByDataFiles, DataFiles: dataFiles,
		})

		return
	}

	if p.limited {
		p.demote(scanner.Demotion{Path: rel, Reason: DemotedByWatchLimit})

		return
	}

	abs := p.abs(rel)

	err = m.addWatch(abs, &watchRef{kind: treeWatch, folder: p.folder, project: p, rel: rel})

	switch {
	case errors.Is(err, watch.ErrLimit):
		m.logger.WarnContext(ctx, "watch limit reached, demoting the rest of the project",
			"folder_id", p.folder.f.FolderID, "project", p.name, "dir", rel,
			"watches", m.treeWatches, "max_watches", m.opts.MaxWatches)

		p.limited = true
		p.demote(scanner.Demotion{Path: rel, Reason: DemotedByWatchLimit})

		return
	case err != nil:
		m.logger.DebugContext(ctx, "could not watch directory",
			"project", p.name, "dir", rel, "err", err)

		return
	}

	seen[abs] = true

	for _, de := range entries {
		// A symlink to a directory is not a directory here: the scan
		// never follows symlinks, and neither do watches.
		if !de.IsDir() || pathsafe.CheckName(de.Name()) != nil {
			continue
		}

		child := joinRel(rel, de.Name())

		if p.engine.Ignore.Self(child, true).Matched {
			continue
		}

		m.addTree(ctx, p, root, child, seen)
	}
}

// demote records a demoted directory, replacing an earlier record of it.
func (p *project) demote(d scanner.Demotion) {
	for i, o := range p.demoted {
		if o.Path == d.Path {
			p.demoted[i] = d

			return
		}
	}

	p.demoted = append(p.demoted, d)
}

func readDir(root *os.Root, name string) ([]fs.DirEntry, error) {
	f, err := root.Open(name)
	if err != nil {
		return nil, fmt.Errorf("open directory: %w", err)
	}

	defer func() { _ = f.Close() }()

	entries, err := f.ReadDir(-1)
	if err != nil {
		return nil, fmt.Errorf("read directory: %w", err)
	}

	slices.SortFunc(entries, func(a, b fs.DirEntry) int {
		return strings.Compare(a.Name(), b.Name())
	})

	return entries, nil
}

// setSentinels gives a resting project its two sentinel watches, on its
// root and on its .git directory, in place of whatever it had.
func (m *Manager) setSentinels(ctx context.Context, p *project) {
	// The parent folder's watch is the root project's sentinel too.
	if pathsafe.IsRoot(p.name) {
		return
	}

	seen := make(map[string]bool)

	add := func(rel string) {
		abs := p.abs(rel)

		err := m.addWatch(abs, &watchRef{kind: sentinelWatch, folder: p.folder, project: p, rel: rel})
		if err != nil {
			m.logger.WarnContext(ctx, "could not add sentinel watch",
				"folder_id", p.folder.f.FolderID, "project", p.name,
				"dir", rel, "err", err)

			return
		}

		seen[abs] = true
	}

	info, err := os.Lstat(p.root())
	if err == nil && info.IsDir() {
		add("")

		// .git as a file (worktrees, submodules) or a symlink gets no
		// sentinel; the root sentinel and the schedule have to do.
		info, err := os.Lstat(p.abs(".git"))
		if err == nil && info.IsDir() {
			add(".git")
		}
	}

	for abs := range p.watches {
		if !seen[abs] {
			m.removeWatch(abs)
		}
	}
}

func (m *Manager) handleError(ctx context.Context, err error) {
	if !errors.Is(err, watch.ErrOverflow) {
		m.logger.WarnContext(ctx, "watcher error", "err", err)

		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	m.logger.WarnContext(ctx, "watch events were lost, rescanning every active project")

	for _, p := range m.sortedProjects() {
		if p.state != Active {
			continue
		}

		m.rewatch(ctx, p)
		m.enqueue(p, "", 0)
	}
}

func (m *Manager) handleEvent(ctx context.Context, ev watch.Event) {
	m.mu.Lock()
	defer m.mu.Unlock()

	abs := filepath.Clean(ev.Path)

	// Events are named by the watched directory they were reported for,
	// plus the entry's name. An event on a watched directory itself is
	// also reported by its parent's watch, under the same name, so it is
	// handled as that.
	ref, ok := m.watches[filepath.Dir(abs)]
	if !ok {
		return
	}

	name := filepath.Base(abs)

	switch ref.kind {
	case parentWatch:
		m.parentEvent(ctx, ref.folder, name, abs, ev.Op)
	case sentinelWatch:
		m.sentinelEvent(ctx, ref, name, abs)
	case treeWatch:
		m.treeEvent(ctx, ref, name, abs, ev.Op)
	}
}

// parentEvent handles projects appearing in and leaving a parent folder.
func (m *Manager) parentEvent(ctx context.Context, fo *folder, name, abs string, op watch.Op) {
	if !checkProjectName(name) || m.isEcho(abs) {
		return
	}

	info, err := os.Lstat(abs)
	exists := err == nil && info.IsDir()
	p := fo.byName[name]

	// Anything there that is not a directory, and anything gone that was
	// not a project, is a loose file: the root project's.
	if !exists && (err == nil || p == nil) {
		m.rootEvent(ctx, fo)

		return
	}

	switch {
	case exists && p == nil:
		p, err := m.projectFor(ctx, fo, name)
		if err != nil {
			m.logger.WarnContext(ctx, "could not register project",
				"folder_id", fo.f.FolderID, "project", name, "err", err)

			return
		}

		m.activate(ctx, p, ReasonEvent)
	case exists && op&(watch.Create|watch.Rename) != 0:
		// Moved in, or replaced: what is there now is unknown.
		if p.state == Active {
			m.rewatch(ctx, p)
			m.touch(ctx, p, ReasonEvent)
			m.enqueue(p, "", m.opts.Settle)
		} else {
			m.activate(ctx, p, ReasonEvent)
		}
	case !exists && p != nil && op&(watch.Remove|watch.Rename) != 0:
		// The project went away; a scan turns its entries into
		// tombstones.
		m.dropUnder(p, "")
		m.enqueue(p, "", m.opts.Settle)
	}
}

// sentinelEvent wakes a resting project.
// rootEvent is an event on a loose file of a parent folder: the root
// project is active, and scanned whole, which for a flat tree is as cheap as
// scanning the one path.
func (m *Manager) rootEvent(ctx context.Context, fo *folder) {
	p, err := m.projectFor(ctx, fo, pathsafe.RootProject)
	if err != nil {
		m.logger.WarnContext(ctx, "could not register the root project",
			"folder_id", fo.f.FolderID, "err", err)

		return
	}

	m.touch(ctx, p, ReasonEvent)
	m.enqueue(p, "", m.opts.Settle)
}

func (m *Manager) sentinelEvent(ctx context.Context, ref *watchRef, name, abs string) {
	p := ref.project

	if !p.state.Resting() || m.isEcho(abs) {
		return
	}

	// Churn in an ignored top-level entry, such as a log file or a
	// dependency tree, is not someone working on the project. Anything
	// in .git is.
	if ref.rel == "" && name != ".git" {
		info, err := os.Lstat(abs)
		isDir := err == nil && info.IsDir()

		if p.engine.Ignore.Path(name, isDir).Matched {
			return
		}
	}

	m.activate(ctx, p, ReasonSentinel)
}

// treeEvent handles an event in an active project: the path is scanned,
// and a directory that appeared is watched first.
func (m *Manager) treeEvent(ctx context.Context, ref *watchRef, name, abs string, op watch.Op) {
	p := ref.project
	rel := joinRel(ref.rel, name)

	if pathsafe.CheckName(name) != nil {
		return
	}

	if m.isEcho(abs) {
		m.watchEchoDir(ctx, p, rel, abs)

		return
	}

	info, err := os.Lstat(abs)
	exists := err == nil
	isDir := exists && info.IsDir()

	if !exists {
		isDir = m.watches[abs] != nil
	}

	if p.engine.Ignore.Path(rel, isDir).Matched {
		return
	}

	if op&(watch.Remove|watch.Rename) != 0 {
		m.dropUnder(p, rel)
	}

	if isDir && exists && op&(watch.Create|watch.Rename|watch.Remove) != 0 {
		// Watched first, then scanned: files can land in a new
		// directory before its watch exists.
		root, err := os.OpenRoot(p.root())
		if err == nil {
			m.addTree(ctx, p, root, rel, make(map[string]bool))

			_ = root.Close()
		}
	}

	m.touch(ctx, p, ReasonEvent)
	m.enqueue(p, rel, m.opts.Settle)
}

// watchEchoDir watches a directory ladulas-sync itself made in an active
// project, such as one file sync created for a peer's files. Its creation
// is neither activity nor a reason to scan, but what the user does in it
// later has to be seen.
func (m *Manager) watchEchoDir(ctx context.Context, p *project, rel, abs string) {
	if m.watches[abs] != nil {
		return
	}

	info, err := os.Lstat(abs)
	if err != nil || !info.IsDir() || p.engine.Ignore.Path(rel, true).Matched {
		return
	}

	root, err := os.OpenRoot(p.root())
	if err != nil {
		return
	}

	m.addTree(ctx, p, root, rel, make(map[string]bool))

	_ = root.Close()
}
