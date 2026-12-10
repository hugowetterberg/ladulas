// Package conflictview reads both versions of a file sync conflict and
// diffs them, for the MCP server's show_conflict tool and the local API's
// GetConflict, which the desktop app uses.
package conflictview

import (
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strings"

	"github.com/hugowetterberg/ladulas/internal/sync/filesync"
	"github.com/hugowetterberg/ladulas/internal/sync/index"
	"github.com/hugowetterberg/ladulas/internal/sync/treefs"
)

// DefaultMaxBytes is how much of each version of a conflicting file is
// read to build a diff.
const DefaultMaxBytes = 1 << 20

// Version describes one version of a conflicting file.
type Version struct {
	Exists bool   `json:"exists"`
	Kind   string `json:"kind,omitempty"`
	Size   int64  `json:"size,omitempty"`
	Binary bool   `json:"binary,omitempty"`
	Hash   string `json:"blake3,omitempty"`
	Target string `json:"symlink_target,omitempty"`
}

// Detail is both versions of a conflict and the diff between them.
type Detail struct {
	// Current is the version in place, Loser the losing version.
	Current Version
	Loser   Version
	// Diff is a unified diff from the version in place to the loser. It
	// is empty when either version is binary or not a file, or when they
	// are equal.
	Diff string
	// Truncated: a version was larger than the limit, and only its start
	// was compared.
	Truncated bool
}

// Read reads both versions of the conflict c in the parent folder f,
// reading at most maxBytes of each (DefaultMaxBytes when 0 or less).
func Read(
	ctx context.Context, sync *filesync.Engine, f index.Folder, c filesync.Conflict, maxBytes int64,
) (Detail, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}

	var out Detail

	current, curData, curTrunc, err := readCurrent(f, c.Project, c.Path, maxBytes)
	if err != nil {
		return Detail{}, err
	}

	out.Current = current

	var (
		loserData  []byte
		loserTrunc bool
	)

	if c.Stored {
		out.Loser, loserData, loserTrunc, err = readLoser(ctx, sync, c, maxBytes)
		if err != nil {
			return Detail{}, err
		}
	} else {
		out.Loser = Version{Exists: false, Kind: string(c.Kind)}
		if len(c.LoserHash) > 0 {
			out.Loser.Hash = hex.EncodeToString(c.LoserHash)
		}
	}

	out.Truncated = curTrunc || loserTrunc

	if (current.Kind == string(index.File) || !current.Exists) &&
		(out.Loser.Kind == string(index.File) || !out.Loser.Exists) &&
		!current.Binary && !out.Loser.Binary {
		out.Diff = UnifiedDiff("current/"+c.Path, string(curData), "loser/"+c.Path, string(loserData))
	}

	return out, nil
}

// readCurrent reads the version of a file in the tree, without following
// a symlink anywhere on the way.
func readCurrent(f index.Folder, project, p string, maxBytes int64) (Version, []byte, bool, error) {
	root, err := treefs.Open(f.Path)
	if err != nil {
		return Version{}, nil, false, fmt.Errorf("open parent folder: %w", err)
	}

	defer func() { _ = root.Close() }()

	dirRel, base := path.Split(path.Join(project, p))

	dir, err := root.OpenDir(strings.TrimSuffix(dirRel, "/"), false)
	if err != nil {
		// A missing directory, or one replaced by a symlink: there is
		// no version in place to compare.
		return Version{}, nil, false, nil //nolint:nilerr // absence is the answer
	}

	defer func() { _ = dir.Close() }()

	st, err := dir.Lstat(base)
	if err != nil {
		return Version{}, nil, false, nil //nolint:nilerr // absence is the answer
	}

	v := Version{Exists: true, Size: st.Size}

	switch {
	case st.Mode.IsDir():
		v.Kind = string(index.Dir)

		return v, nil, false, nil
	case st.Mode.IsRegular():
		v.Kind = string(index.File)
	case st.Mode&fs.ModeSymlink != 0:
		v.Kind = string(index.Symlink)
		v.Target, _ = dir.Readlink(base)

		return v, nil, false, nil
	default:
		v.Kind = "other"

		return v, nil, false, nil
	}

	file, err := dir.OpenFile(base)
	if err != nil {
		return Version{}, nil, false, fmt.Errorf("open %s: %w", p, err)
	}

	defer func() { _ = file.Close() }()

	data, trunc, err := readLimited(file, maxBytes)
	if err != nil {
		return Version{}, nil, false, err
	}

	v.Binary = IsBinary(data)

	return v, data, trunc, nil
}

// readLoser reads the kept loser of a conflict.
func readLoser(
	ctx context.Context, sync *filesync.Engine, c filesync.Conflict, maxBytes int64,
) (Version, []byte, bool, error) {
	v := Version{Exists: true, Kind: string(c.Kind)}
	if len(c.LoserHash) > 0 {
		v.Hash = hex.EncodeToString(c.LoserHash)
	}

	if c.Kind != index.File {
		return v, nil, false, nil
	}

	file, err := sync.ConflictLoser(ctx, c.ID)
	if err != nil {
		return Version{}, nil, false, fmt.Errorf("open the loser: %w", err)
	}

	defer func() { _ = file.Close() }()

	if st, err := file.Stat(); err == nil {
		v.Size = st.Size()
	}

	data, trunc, err := readLimited(file, maxBytes)
	if err != nil {
		return Version{}, nil, false, err
	}

	v.Binary = IsBinary(data)

	return v, data, trunc, nil
}

func readLimited(r io.Reader, maxBytes int64) ([]byte, bool, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return nil, false, fmt.Errorf("read: %w", err)
	}

	if int64(len(data)) > maxBytes {
		return data[:maxBytes], true, nil
	}

	return data, false, nil
}
