// Package replica is the portable half of sync (decision BL): a read-only,
// filtered replica of the projects a trusted machine syncs, as a phone keeps
// one.
//
// It speaks sync's own stream, SyncService.Sync in pkg/protocol/syncpeerv1,
// as the dialling side, and says in its hello that it is a replica. The
// serving side — ladulas-sync's engine, which wraps the same protocol package
// and this package's Filter — announces only the entries the filter matches,
// serves only their content, and ends the stream if a replica announces
// anything. So a replica receives and never sends: it cannot be a way for an
// agent machine's files to reach a trusted one, and it needs no conflict
// handling of its own.
//
// What is here is the protocol client, the replica's index (SQLite through
// modernc's pure-Go driver, which builds for every phone platform), and the
// content-addressed fetch: whole files, or byte ranges of a large one, each
// verified against the BLAKE3 hash the index announced before it is renamed
// into place. What is not here is everything that makes sync two-way and
// Linux-only — the watcher, the crash-safe tree writes, conflicts, the trash
// and git sync — which stays in internal/sync.
package replica

import (
	"path"
	"strings"

	peerv1 "github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1"
)

// DefaultInclude is what a replica takes from a project it does not take in
// full: the project's markdown, which is what a phone reads.
const DefaultInclude = "*.md"

// SmallFileLimit is the size up to which a file is fetched whole. A larger
// file is fetched in byte ranges. It is the serving side's default as well
// (filesync.DefaultSmallFileLimit), so a whole-file request is never refused
// for its size.
const SmallFileLimit = 16 << 20

// Filter is what a replica takes from one project.
type Filter struct {
	// Full takes every file.
	Full bool
	// Include are patterns matched against a file's base name with
	// path.Match, when Full is not set. Empty means DefaultInclude.
	Include []string
}

// FilterFor is the filter a replica's hello asks for on a project.
func FilterFor(r *peerv1.Replica, project *peerv1.ProjectState) Filter {
	return Filter{
		Full:    project.GetFull(),
		Include: r.GetInclude(),
	}
}

// Matches reports whether a replica with this filter is sent the file at a
// slash-separated path relative to the project root.
//
// Nothing under a .git directory matches, whatever the filter: a replica is
// for reading, and git's own files are the ones that run something (decision
// BJ). Neither does a path that is not clean and relative, which no index
// holds.
func (f Filter) Matches(p string) bool {
	if p == "" || p != path.Clean(p) || path.IsAbs(p) || strings.HasPrefix(p, "../") || p == ".." {
		return false
	}

	for part := range strings.SplitSeq(p, "/") {
		if part == ".git" {
			return false
		}
	}

	if f.Full {
		return true
	}

	include := f.Include
	if len(include) == 0 {
		include = []string{DefaultInclude}
	}

	base := path.Base(p)

	for _, pattern := range include {
		ok, err := path.Match(pattern, base)
		if err == nil && ok {
			return true
		}
	}

	return false
}

// Sends reports whether an index entry is announced to a replica with this
// filter: a file, or a file's tombstone, at a path the filter matches.
// Directories and symlinks are never sent; a replica makes the directories
// its files need, and has no use for a link.
func (f Filter) Sends(e *peerv1.Entry) bool {
	return e.GetKind() == peerv1.EntryKind_ENTRY_KIND_FILE && f.Matches(e.GetPath())
}
