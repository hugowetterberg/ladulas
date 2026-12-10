package replica

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"connectrpc.com/connect"

	"github.com/hugowetterberg/ladulas/pkg/peer"
	peerv1 "github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1"
	"github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1/peerv1connect"
)

// MaxMessageBytes bounds a message from the source, as it bounds one between
// two sync daemons.
const MaxMessageBytes = 4 << 20

// ErrBusy is Sync called while another stream of the same replica runs.
var ErrBusy = errors.New("replica: a sync is already running")

// Options configure a replica.
type Options struct {
	// Dir holds the replica's database and its tree. It is made if it
	// does not exist.
	Dir string
	// Include are the patterns for projects not taken in full; empty
	// means DefaultInclude.
	Include []string
	// FetchTimeout bounds the wait for each answer from the source.
	// Zero means a minute.
	FetchTimeout time.Duration
	// SmallFileLimit is the size up to which a file is fetched whole;
	// zero means SmallFileLimit. Tests lower it to exercise ranges.
	SmallFileLimit int64
	// Log receives what the replica has to say. Nil discards it.
	Log *slog.Logger
}

// Replica is a read-only, filtered copy of the projects one or more trusted
// machines sync.
type Replica struct {
	opts Options
	st   *store
	tree tree
	log  *slog.Logger

	busy sync.Mutex

	mu      sync.Mutex
	changed chan struct{}
}

// Open opens or makes the replica in opts.Dir.
func Open(ctx context.Context, opts Options) (*Replica, error) {
	if opts.Dir == "" {
		return nil, errors.New("replica: no directory")
	}

	if opts.FetchTimeout <= 0 {
		opts.FetchTimeout = time.Minute
	}

	if opts.SmallFileLimit <= 0 || opts.SmallFileLimit > SmallFileLimit {
		opts.SmallFileLimit = SmallFileLimit
	}

	log := opts.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}

	root := filepath.Join(opts.Dir, "tree")

	err := os.MkdirAll(root, 0o700)
	if err != nil {
		return nil, fmt.Errorf("replica: make directory: %w", err)
	}

	st, err := openStore(ctx, filepath.Join(opts.Dir, "replica.db"))
	if err != nil {
		return nil, err
	}

	return &Replica{
		opts:    opts,
		st:      st,
		tree:    tree{root: root},
		log:     log,
		changed: make(chan struct{}),
	}, nil
}

// Close closes the replica's database. A running Sync should be stopped
// first.
func (r *Replica) Close() error {
	return r.st.Close()
}

// Changed is closed the next time the replica's content changes: an update
// applied, or a project switched to or from full.
func (r *Replica) Changed() <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.changed
}

func (r *Replica) signal() {
	r.mu.Lock()
	defer r.mu.Unlock()

	close(r.changed)
	r.changed = make(chan struct{})
}

// Caller runs fn against a source's sync procedures, the way
// peer.Node.CallSync does: bulk refuses a relayed path and fails with
// peer.ErrRelayedOnly when that is the only one.
type Caller func(
	ctx context.Context, bulk bool,
	fn func(ctx context.Context, client *http.Client, baseURL string) error,
) error

// Sync opens a stream to a source and applies what it announces until ctx
// ends or the stream does. It returns nil when ctx ended it.
//
// A stream that takes a project in full is bulk, and takes no relayed path
// (decision BI). When a relay is the only path, Sync opens the stream again
// with every project at the include patterns, which is small enough for a
// relay: what full sync left on the replica stays, unchanged until a direct
// path is back.
func (r *Replica) Sync(ctx context.Context, call Caller) error {
	if !r.busy.TryLock() {
		return ErrBusy
	}

	defer r.busy.Unlock()

	projects, err := r.st.projects(ctx)
	if err != nil {
		return err
	}

	bulk := false

	for _, p := range projects {
		bulk = bulk || p.Full
	}

	err = r.stream(ctx, call, bulk)
	if bulk && errors.Is(err, peer.ErrRelayedOnly) {
		r.log.Info("only a relayed path to the source: syncing the include patterns alone")

		err = r.stream(ctx, call, false)
	}

	if ctx.Err() != nil {
		return nil
	}

	return err
}

func (r *Replica) stream(ctx context.Context, call Caller, allowFull bool) error {
	outer := ctx

	return call(ctx, allowFull, func(ctx context.Context, hc *http.Client, baseURL string) error {
		client := peerv1connect.NewSyncServiceClient(hc, baseURL,
			connect.WithReadMaxBytes(MaxMessageBytes))

		ctx, cancel := context.WithCancelCause(ctx)
		defer cancel(nil)

		st, err := client.Sync(ctx)
		if err != nil {
			return fmt.Errorf("replica: open stream: %w", err)
		}

		s := &session{
			r:         r,
			stream:    st,
			ctx:       ctx,
			cancel:    cancel,
			allowFull: allowFull,
			out:       make(chan *peerv1.SyncMessage, 16),
			updates:   make(chan *peerv1.IndexUpdate, 64),
			pending:   make(map[uint64]chan *peerv1.SyncMessage),
			filters:   make(map[projectKey]Filter),
		}

		err = s.run()

		if outer.Err() != nil {
			// Ended from outside, which is not the stream's failure.
			return nil
		}

		return err
	})
}

// Project is a project the replica holds.
type Project struct {
	FolderID string
	// FolderLabel is the base name of the folder's path on the source.
	FolderLabel string
	Name        string
	// Full is the project taken in full rather than by the include
	// patterns.
	Full bool
	// Synced is when an update from the source was last applied; zero
	// if never.
	Synced time.Time
}

// Projects lists the projects the replica holds.
func (r *Replica) Projects(ctx context.Context) ([]Project, error) {
	rows, err := r.st.projects(ctx)
	if err != nil {
		return nil, err
	}

	out := make([]Project, 0, len(rows))

	for _, p := range rows {
		pr := Project{
			FolderID: p.FolderID, FolderLabel: p.Label, Name: p.Name, Full: p.Full,
		}

		if p.SyncedNS > 0 {
			pr.Synced = time.Unix(0, p.SyncedNS)
		}

		out = append(out, pr)
	}

	return out, nil
}

// File is a file the replica holds.
type File struct {
	// Path is slash-separated, relative to the project root.
	Path     string
	Size     int64
	Modified time.Time
}

// Files lists the files the replica holds of a project.
func (r *Replica) Files(ctx context.Context, folderID, project string) ([]File, error) {
	rows, err := r.st.files(ctx, folderID, project)
	if err != nil {
		return nil, err
	}

	out := make([]File, 0, len(rows))

	for _, f := range rows {
		out = append(out, File{Path: f.Path, Size: f.Size, Modified: time.Unix(0, f.MtimeNS)})
	}

	return out, nil
}

// ErrNotHeld is a file the replica does not hold.
var ErrNotHeld = errors.New("replica: no such file")

// Read returns the content of a file the replica holds.
func (r *Replica) Read(ctx context.Context, folderID, project, p string) ([]byte, error) {
	_, ok, err := r.st.file(ctx, folderID, project, p)
	if err != nil {
		return nil, err
	}

	if !ok {
		return nil, ErrNotHeld
	}

	return r.tree.read(folderID, project, p)
}

// SetFull switches a project between full and the include patterns. Turning
// full on makes the next stream send the project from the start, fetching
// only what the replica lacks; turning it off removes what the patterns do
// not match. A stream already running carries on under its old filter until
// it is opened again.
func (r *Replica) SetFull(ctx context.Context, folderID, project string, full bool) error {
	err := checkName("folder ID", folderID)
	if err == nil {
		err = checkName("project name", project)
	}

	if err != nil {
		return err
	}

	err = r.st.setFull(ctx, folderID, project, full)
	if err != nil {
		return err
	}

	if full {
		err = r.st.forgetResume(ctx, folderID, project)
		if err != nil {
			return err
		}

		r.signal()

		return nil
	}

	err = r.prune(ctx, folderID, project, Filter{Include: r.opts.Include})
	if err != nil {
		return err
	}

	r.signal()

	return nil
}

// prune removes the files of a project a filter does not match.
func (r *Replica) prune(ctx context.Context, folderID, project string, f Filter) error {
	files, err := r.st.files(ctx, folderID, project)
	if err != nil {
		return err
	}

	var gone []string

	for _, file := range files {
		if f.Matches(file.Path) {
			continue
		}

		err := r.tree.remove(folderID, project, file.Path)
		if err != nil {
			return err
		}

		gone = append(gone, file.Path)
	}

	if len(gone) == 0 {
		return nil
	}

	return r.st.removeFiles(ctx, folderID, project, gone)
}
