package filesync

import (
	"context"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/hugowetterberg/ladulas/internal/sync/index"
)

// The agent-machine hold (decision BJ).
//
// An update from an agent machine to a repository's .git/hooks, .git/config
// or .git/info is fetched like any other and then not applied: the content
// goes into the git_hold table, the tree and the index keep what this
// machine had, and the received watermark moves on as usual. Something
// outside the engine (internal/sync/githold) asks a person, and on a yes
// writes the content into the tree, where the scanner finds it as a local
// change. Its version is then concurrent with the agent's with the same
// content, which merges without a conflict.
//
// A file in a directory this machine's own core.hooksPath names inside the
// project, as husky's are, is held as well (hooksDirs).
//
// Updates from trusted machines are not held: the tiers already trust each
// other with a shell. A peer whose row cannot be read is held, since a hold
// is the safe side of not knowing.

// maxHeldSize bounds what is held. Hooks, configs and info files are small;
// one larger than this is still held, with no content to apply, and a person
// is asked about a file the card cannot show.
const maxHeldSize = 1 << 20

// Holdable reports whether a path is git configuration that an agent
// machine's update to is held: .git/config, .git/hooks and .git/info
// themselves, and anything below the last two, in a repository at any depth
// of the project. The hooks and info entries are held as well as their
// contents because one can be replaced by a symlink: a .git/hooks that
// points at an ordinary directory of the project would make every file in
// that directory a hook, and none of them is below .git. markHolds lets the
// plain creation of either directory through.
func Holdable(p string) bool {
	parts := strings.Split(p, "/")

	for i, part := range parts {
		if part != ".git" {
			continue
		}

		rest := parts[i+1:]

		switch {
		case len(rest) == 1 && rest[0] == "config":
			return true
		case len(rest) >= 1 && (rest[0] == "hooks" || rest[0] == "info"):
			return true
		}
	}

	return false
}

// hooksDirs finds the directories this machine's own repositories point
// core.hooksPath at inside the project, as husky's .husky/_ is: a file there
// is a hook as much as one in .git/hooks is, though it is an ordinary file
// of the project. It reads the local .git/config of every repository that
// is an ancestor of a path in the batch, through treefs, so a symlink in the
// tree is never followed. The agent machine's own config says nothing here:
// what runs on this machine is what this machine's config names.
type hooksDirs struct {
	ap      *applier
	byRepo  map[string]string
	project string
}

func (ap *applier) hooksDirs() *hooksDirs {
	return &hooksDirs{
		ap: ap, byRepo: map[string]string{},
		project: filepath.Join(ap.dirs.parent.Name(), ap.b.ref.Project.Name),
	}
}

// holds reports whether p is in, or is, a hooks directory a repository
// here names.
func (h *hooksDirs) holds(p string) bool {
	for repo := p; repo != "."; {
		repo = path.Dir(repo)

		dir := h.dir(repo)
		if dir != "" && (p == dir || strings.HasPrefix(p, dir+"/")) {
			return true
		}

		if repo == "." || repo == "/" {
			break
		}
	}

	return false
}

// dir is the project-relative hooks directory the repository at repo names,
// or "" for none, or none inside the project.
func (h *hooksDirs) dir(repo string) string {
	if d, ok := h.byRepo[repo]; ok {
		return d
	}

	d := h.read(repo)
	h.byRepo[repo] = d

	return d
}

func (h *hooksDirs) read(repo string) string {
	proj, err := h.ap.projectDir(false)
	if err != nil {
		return ""
	}

	gitDir := ".git"
	if repo != "." {
		gitDir = repo + "/.git"
	}

	dir, err := proj.OpenDir(gitDir, false)
	if err != nil {
		return ""
	}

	defer func() { _ = dir.Close() }()

	f, err := dir.OpenFile("config")
	if err != nil {
		return ""
	}

	text, err := io.ReadAll(io.LimitReader(f, maxHeldSize))
	_ = f.Close()

	if err != nil {
		return ""
	}

	hp := HooksPath(string(text))
	if hp == "" {
		return ""
	}

	var rel string

	switch {
	case filepath.IsAbs(hp):
		r, err := filepath.Rel(h.project, filepath.Clean(hp))
		if err != nil {
			return ""
		}

		rel = filepath.ToSlash(r)
	default:
		// Relative to the working tree, which is the repository.
		rel = path.Join(repo, filepath.ToSlash(hp))
	}

	rel = path.Clean(rel)
	if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		// The whole project, or outside it: what is outside sync does not
		// carry, and a hooks path that is the whole tree is not one to
		// hold every file of.
		return ""
	}

	return rel
}

// HooksPath is core.hooksPath in a git config's text, the last one set, or
// "" for none. Includes are not followed.
func HooksPath(text string) string {
	var (
		section string
		value   string
	)

	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)

		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}

		if line[0] == '[' {
			end := strings.IndexByte(line, ']')
			if end < 0 {
				continue
			}

			section = strings.ToLower(strings.TrimSpace(line[1:end]))
			line = strings.TrimSpace(line[end+1:])
		}

		if section != "core" || line == "" {
			continue
		}

		key, v, ok := strings.Cut(line, "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(key), "hookspath") {
			continue
		}

		v = strings.TrimSpace(v)

		switch quoted, ok := strings.CutPrefix(v, `"`); {
		case ok:
			v, _, _ = strings.Cut(quoted, `"`)
		default:
			if i := strings.IndexAny(v, "#;"); i >= 0 {
				v = strings.TrimSpace(v[:i])
			}
		}

		value = v
	}

	return value
}

// holdsFrom reports whether updates from a peer are held here.
func (e *Engine) holdsFrom(ctx context.Context, peer string) bool {
	p, err := e.peers.Store().Get(ctx, peer)
	if err != nil {
		e.log.Warn("read the peer's tier; holding its git configuration",
			"peer", peer, "err", err)

		return true
	}

	return !p.Trusted
}

// markHolds turns the batch's updates to git configuration from an agent
// machine into holds. It runs after classify, which decided they would
// change the tree. A new directory is not held: it runs nothing, and a held
// file below it would need it.
func (ap *applier) markHolds(ctx context.Context) {
	var (
		from  *bool
		hooks *hooksDirs
	)

	for _, a := range ap.acts {
		if a.op != opApply || a.force || a.unit || a.implicit ||
			(a.remote.Kind == index.Dir && !a.remote.Deleted) {
			continue
		}

		if from == nil {
			held := ap.e.holdsFrom(ctx, ap.b.peer)
			from = &held
		}

		if !*from {
			return
		}

		if !Holdable(a.remote.Path) {
			if hooks == nil {
				hooks = ap.hooksDirs()
			}

			if !hooks.holds(a.remote.Path) {
				continue
			}
		}

		a.held = true
		a.op = opSkip
		a.loser = false
		a.conflicts = nil
		a.children = nil
	}
}

// storeHolds records the held updates, with the content fetch brought into
// the temporary directory, replacing any older hold of the same path.
func (ap *applier) storeHolds(ctx context.Context) error {
	now := time.Now().UnixNano()

	for _, a := range ap.acts {
		if !a.held || a.unavailable {
			continue
		}

		r := a.remote

		var content []byte

		switch {
		case r.Deleted:
		case r.Kind == index.Symlink:
			content = []byte(r.Target)
		case r.Kind == index.File && a.tmpName != "" && r.Size <= maxHeldSize:
			f, err := ap.dirs.tmp.OpenFile(a.tmpName)
			if err != nil {
				return fmt.Errorf("read held %s: %w", r.Path, err)
			}

			content, err = io.ReadAll(io.LimitReader(f, maxHeldSize+1))
			_ = f.Close()

			if err != nil {
				return fmt.Errorf("read held %s: %w", r.Path, err)
			}
		}

		_, err := ap.e.st.db.ExecContext(ctx, `
INSERT INTO git_hold(project, path, peer, kind, deleted, exec, content, received_ns)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(project, path) DO UPDATE SET
       peer = excluded.peer, kind = excluded.kind, deleted = excluded.deleted,
       exec = excluded.exec, content = excluded.content,
       received_ns = excluded.received_ns, generation = generation + 1,
       state = 'pending', decided_ns = NULL, reason = ''`,
			ap.b.ref.Project.ID, r.Path, ap.b.peer, string(r.Kind), r.Deleted, r.Exec,
			content, now)
		if err != nil {
			return fmt.Errorf("hold %s: %w", r.Path, err)
		}

		ap.e.log.Info("held an agent machine's update to git configuration",
			"peer", ap.b.peer, "project", ap.b.ref.Project.Name, "path", r.Path)

		if ap.e.opts.OnHeld != nil {
			ap.e.opts.OnHeld()
		}
	}

	return nil
}
