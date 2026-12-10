package filesync

import (
	"context"
	"fmt"
	"io"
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
	var from *bool

	for _, a := range ap.acts {
		if a.op != opApply || a.force || a.unit || a.implicit || !Holdable(a.remote.Path) ||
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
