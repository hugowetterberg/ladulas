// Package githold asks a person about the updates to git configuration that
// file sync held back from an agent machine, and applies the ones approved
// (decision BJ).
//
// File sync records a held update in git_hold and leaves the tree and the
// index as they were (see filesync.Holdable). The manager takes one hold at
// a time, shows the newest content against what this machine has, and asks
// the approval engine through ladulasd: a person answers, never a rule. A
// yes writes the content into the tree, where the scanner finds it as a
// local change; a no leaves the hold declined, and this machine's version
// stays. A newer update to the same path replaces a hold that is still
// waiting, and an answer about the older one is dropped.
package githold

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/hugowetterberg/ladulas/internal/sync/conflictview"
	"github.com/hugowetterberg/ladulas/internal/sync/pathsafe"
	"github.com/hugowetterberg/ladulas/internal/sync/treefs"
	ladulasv1 "github.com/hugowetterberg/ladulas/pkg/protocol/ladulasv1"
	peerv1 "github.com/hugowetterberg/ladulas/pkg/protocol/syncpeerv1"
)

// Decision is the engine's answer about one hold.
type Decision struct {
	Approved bool
	// Unanswered: nobody decided (a timeout, no approver reachable), which
	// is not a refusal; the hold is asked about again later.
	Unanswered bool
	Reason     string
}

// Decider asks the approval engine. It is ladulasd's sync route in the
// daemon (peering.LadulasdRoute), and a fake in tests.
type Decider interface {
	DecideGitHold(ctx context.Context, req *ladulasv1.GitHoldRequest) (*ladulasv1.DecideGitHoldResponse, error)
}

// DecisionOf reads the engine's answer: a timeout, or nobody to ask, is not
// a refusal, and the hold is asked about again.
func DecisionOf(resp *ladulasv1.DecideGitHoldResponse) Decision {
	d := Decision{
		Approved: resp.GetDecision() == ladulasv1.Decision_DECISION_APPROVE,
		Reason:   resp.GetReason(),
	}

	switch resp.GetSource() {
	case ladulasv1.DecisionSource_DECISION_SOURCE_TIMEOUT,
		ladulasv1.DecisionSource_DECISION_SOURCE_NO_APPROVER,
		ladulasv1.DecisionSource_DECISION_SOURCE_CANCELLED,
		ladulasv1.DecisionSource_DECISION_SOURCE_ERROR:
		d.Unanswered = !d.Approved
	case ladulasv1.DecisionSource_DECISION_SOURCE_UNSPECIFIED,
		ladulasv1.DecisionSource_DECISION_SOURCE_USER,
		ladulasv1.DecisionSource_DECISION_SOURCE_POLICY,
		ladulasv1.DecisionSource_DECISION_SOURCE_GRANT,
		ladulasv1.DecisionSource_DECISION_SOURCE_HARD_RULE:
	}

	return d
}

// Options configures a Manager.
type Options struct {
	DB      *sql.DB
	Decider Decider
	Logger  *slog.Logger
	// ExpectWrite, if set, announces the manager's own writes to the
	// watcher, as file sync's are.
	ExpectWrite func(abs string) (done func())
	// Retry is how long an unanswered hold waits before it is asked about
	// again. Zero is an hour.
	Retry time.Duration
	// Settled, if set, tells the agent machine a hold came from what
	// became of it: declined, or applied (which clears an earlier
	// decline). It is best effort, and runs beside the manager.
	Settled func(ctx context.Context, peer string, req *peerv1.SettledRequest) error
}

// Manager asks about and applies held updates.
type Manager struct {
	opts Options
	log  *slog.Logger
	wake chan struct{}
	mu   sync.Mutex
}

// New makes a Manager.
func New(opts Options) *Manager {
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}

	if opts.Retry == 0 {
		opts.Retry = time.Hour
	}

	return &Manager{opts: opts, log: log, wake: make(chan struct{}, 1)}
}

// Wake says a hold was recorded.
func (m *Manager) Wake() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

// Hold is one held update.
type Hold struct {
	ProjectID  int64
	FolderPath string
	// FolderID is the parent folder's shared ID.
	FolderID   string
	Project    string
	Path       string
	Peer       string
	Kind       string
	Deleted    bool
	Exec       bool
	Content    []byte
	Generation int64
	State      string
	Reason     string
	ReceivedAt time.Time
}

// The states a hold is in.
const (
	StatePending    = "pending"
	StateAsked      = "asked"
	StateDeclined   = "declined"
	StateUnanswered = "unanswered"
)

// Run asks about holds until ctx is done. A hold that was being asked
// about when the daemon stopped is asked about again.
func (m *Manager) Run(ctx context.Context) error {
	_, err := m.opts.DB.ExecContext(ctx,
		`UPDATE git_hold SET state = 'pending' WHERE state IN ('asked', 'unanswered')`)
	if err != nil {
		return fmt.Errorf("reset holds: %w", err)
	}

	retry := time.NewTicker(m.opts.Retry)
	defer retry.Stop()

	for {
		for {
			h, ok, err := m.next(ctx)
			if err != nil {
				return err
			}

			if !ok {
				break
			}

			err = m.handle(ctx, h)
			if ctx.Err() != nil {
				return nil //nolint:nilerr // stopping, not failing
			}

			if err != nil {
				m.log.Warn("ask about a held git update", "path", h.Path, "err", err)

				m.setState(ctx, h, StateUnanswered, err.Error())
			}
		}

		select {
		case <-ctx.Done():
			return nil
		case <-m.wake:
		case <-retry.C:
			_, err := m.opts.DB.ExecContext(ctx,
				`UPDATE git_hold SET state = 'pending' WHERE state = 'unanswered'`)
			if err != nil {
				return fmt.Errorf("retry holds: %w", err)
			}
		}
	}
}

const holdColumns = `h.project, f.path, f.folder_id, p.name, h.path, h.peer, h.kind, h.deleted, h.exec,
h.content, h.generation, h.state, h.reason, h.received_ns`

func scanHold(rows interface{ Scan(dest ...any) error }) (Hold, error) {
	var (
		h        Hold
		received int64
	)

	err := rows.Scan(&h.ProjectID, &h.FolderPath, &h.FolderID, &h.Project, &h.Path, &h.Peer, &h.Kind,
		&h.Deleted, &h.Exec, &h.Content, &h.Generation, &h.State, &h.Reason, &received)
	h.ReceivedAt = time.Unix(0, received)

	return h, err //nolint:wrapcheck // the callers say what they were reading
}

func (m *Manager) next(ctx context.Context) (Hold, bool, error) {
	row := m.opts.DB.QueryRowContext(ctx, `
SELECT `+holdColumns+`
FROM git_hold h JOIN project p ON p.id = h.project JOIN parent_folder f ON f.id = p.folder
WHERE h.state = 'pending' ORDER BY h.received_ns LIMIT 1`)

	h, err := scanHold(row)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		return Hold{}, false, nil
	case err != nil:
		return Hold{}, false, fmt.Errorf("read the next hold: %w", err)
	}

	return h, true, nil
}

// List returns every hold, oldest first.
func (m *Manager) List(ctx context.Context) ([]Hold, error) {
	return List(ctx, m.opts.DB)
}

// List returns every hold in db, oldest first.
func List(ctx context.Context, db *sql.DB) ([]Hold, error) {
	rows, err := db.QueryContext(ctx, `
SELECT `+holdColumns+`
FROM git_hold h JOIN project p ON p.id = h.project JOIN parent_folder f ON f.id = p.folder
ORDER BY h.received_ns`)
	if err != nil {
		return nil, fmt.Errorf("list holds: %w", err)
	}

	defer func() { _ = rows.Close() }()

	var out []Hold

	for rows.Next() {
		h, err := scanHold(rows)
		if err != nil {
			return nil, fmt.Errorf("list holds: %w", err)
		}

		out = append(out, h)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list holds: %w", err)
	}

	return out, nil
}

// parent opens the directory that holds the held path, never following a
// symlink below the parent folder: the agent machine whose update is held
// could have replaced any directory of the project with a symlink by an
// update that was not held, and the path a person approved must not land
// outside the tree. With create, missing directories are made.
func (h Hold) parent(create bool) (*treefs.Dir, string, error) {
	folder, err := treefs.Open(h.FolderPath)
	if err != nil {
		return nil, "", fmt.Errorf("open the parent folder: %w", err)
	}

	defer func() { _ = folder.Close() }()

	rel := path.Join(h.Project, h.Path)

	dir, err := folder.OpenDir(path.Dir(rel), create)
	if err != nil {
		return nil, "", fmt.Errorf("open the directory of %s: %w", h.Path, err)
	}

	return dir, path.Base(rel), nil
}

// local is what this machine has at the path.
type local struct {
	exists  bool
	kind    string
	exec    bool
	content []byte
}

func (h Hold) readLocal() (local, error) {
	dir, name, err := h.parent(false)

	switch {
	case errors.Is(err, fs.ErrNotExist):
		return local{}, nil
	case err != nil:
		return local{}, err
	}

	defer func() { _ = dir.Close() }()

	st, err := dir.Lstat(name)

	switch {
	case errors.Is(err, fs.ErrNotExist):
		return local{}, nil
	case err != nil:
		return local{}, fmt.Errorf("look at %s: %w", h.Path, err)
	}

	l := local{exists: true}

	switch {
	case st.Mode&fs.ModeSymlink != 0:
		l.kind = "symlink"

		target, err := dir.Readlink(name)
		if err != nil {
			return local{}, fmt.Errorf("read %s: %w", h.Path, err)
		}

		l.content = []byte(target)
	case st.IsDir():
		l.kind = "dir"
	case !st.Mode.IsRegular():
		l.kind = "other"
	default:
		l.kind = "file"
		l.exec = st.Mode&0o100 != 0

		if st.Size <= 1<<20 {
			f, err := dir.OpenFile(name)
			if err != nil {
				return local{}, fmt.Errorf("read %s: %w", h.Path, err)
			}

			l.content, err = io.ReadAll(io.LimitReader(f, 1<<20))
			_ = f.Close()

			if err != nil {
				return local{}, fmt.Errorf("read %s: %w", h.Path, err)
			}
		}
	}

	return l, nil
}

// inPlace reports whether the tree already has what the hold would apply,
// as when another trusted machine's approval of the same update arrived.
func (h Hold) inPlace(l local) bool {
	if h.Deleted {
		return !l.exists
	}

	return l.exists && l.kind == h.Kind && l.exec == h.Exec && bytes.Equal(l.content, h.Content)
}

func (m *Manager) handle(ctx context.Context, h Hold) error {
	if pathsafe.CheckPath(h.Path) != nil {
		return m.drop(ctx, h, "the path is not one a tree may hold")
	}

	l, err := h.readLocal()
	if err != nil {
		return err
	}

	if h.inPlace(l) {
		return m.drop(ctx, h, "already in place")
	}

	m.setState(ctx, h, StateAsked, "")

	req := request(h, l)

	resp, err := m.opts.Decider.DecideGitHold(ctx, req)
	if err != nil {
		return fmt.Errorf("ask: %w", err)
	}

	d := DecisionOf(resp)

	m.mu.Lock()
	defer m.mu.Unlock()

	current, ok, err := m.generation(ctx, h)
	if err != nil {
		return err
	}

	if !ok || current != h.Generation {
		// Superseded while the card was up: the newer update is asked
		// about in its turn, and this answer was not about it.
		m.log.Info("a held git update was replaced while it was being asked about",
			"path", h.Path)

		return nil
	}

	switch {
	case d.Unanswered:
		m.setState(ctx, h, StateUnanswered, d.Reason)

		return nil
	case !d.Approved:
		m.log.Info("declined an agent machine's update to git configuration",
			"peer", h.Peer, "project", h.Project, "path", h.Path, "reason", d.Reason)

		m.setState(ctx, h, StateDeclined, d.Reason)
		m.settle(h, true, d.Reason)

		return nil
	}

	err = m.apply(h)
	if err != nil {
		return err
	}

	m.log.Info("applied an agent machine's update to git configuration",
		"peer", h.Peer, "project", h.Project, "path", h.Path)
	m.settle(h, false, "")

	return m.remove(ctx, h)
}

// settleTimeout bounds telling the agent machine; one that is away hears
// nothing, and its copy and this one differ as before.
const settleTimeout = 30 * time.Second

// settle tells the agent machine the hold came from what became of it
// (decision BJ: "the agent machine is told"), without holding up the next
// hold.
func (m *Manager) settle(h Hold, declined bool, reason string) {
	if m.opts.Settled == nil {
		return
	}

	req := &peerv1.SettledRequest{
		FolderId: h.FolderID, Project: h.Project, Path: h.Path,
		Declined: declined, Reason: reason,
	}

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), settleTimeout)
		defer cancel()

		err := m.opts.Settled(ctx, h.Peer, req)
		if err != nil {
			m.log.Info("tell the agent machine about its held git update",
				"peer", h.Peer, "path", h.Path, "err", err)
		}
	}()
}

func (m *Manager) generation(ctx context.Context, h Hold) (int64, bool, error) {
	var g int64

	err := m.opts.DB.QueryRowContext(ctx,
		`SELECT generation FROM git_hold WHERE project = ? AND path = ?`,
		h.ProjectID, h.Path).Scan(&g)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		return 0, false, nil
	case err != nil:
		return 0, false, fmt.Errorf("read the hold: %w", err)
	}

	return g, true, nil
}

func (m *Manager) setState(ctx context.Context, h Hold, state, reason string) {
	_, err := m.opts.DB.ExecContext(context.WithoutCancel(ctx), `
UPDATE git_hold SET state = ?, reason = ?, decided_ns = ?
WHERE project = ? AND path = ? AND generation = ?`,
		state, reason, time.Now().UnixNano(), h.ProjectID, h.Path, h.Generation)
	if err != nil {
		m.log.Warn("record a hold's state", "path", h.Path, "err", err)
	}
}

func (m *Manager) remove(ctx context.Context, h Hold) error {
	_, err := m.opts.DB.ExecContext(context.WithoutCancel(ctx),
		`DELETE FROM git_hold WHERE project = ? AND path = ? AND generation = ?`,
		h.ProjectID, h.Path, h.Generation)
	if err != nil {
		return fmt.Errorf("remove the hold: %w", err)
	}

	return nil
}

func (m *Manager) drop(ctx context.Context, h Hold, why string) error {
	m.log.Debug("dropped a git hold", "path", h.Path, "why", why)

	return m.remove(ctx, h)
}

// apply puts the held update into the tree: a file through a temporary
// file beside it and a rename, so git never reads half a hook. It works
// relative to open directories and follows no symlink in the tree (see
// parent). What is at the path and is not what the update is, such as the
// directory a symlinked .git/hooks replaces, goes first: that is what the
// person approved.
func (m *Manager) apply(h Hold) error {
	if m.opts.ExpectWrite != nil {
		done := m.opts.ExpectWrite(filepath.Join(
			h.FolderPath, h.Project, filepath.FromSlash(h.Path)))
		defer done()
	}

	dir, name, err := h.parent(!h.Deleted)
	if err != nil {
		if h.Deleted && errors.Is(err, fs.ErrNotExist) {
			return nil
		}

		return err
	}

	defer func() { _ = dir.Close() }()

	if h.Deleted {
		err := dir.RemoveAll(name)
		if err != nil {
			return fmt.Errorf("delete %s: %w", h.Path, err)
		}

		return nil
	}

	st, err := dir.Lstat(name)
	if err == nil && (st.IsDir() != (h.Kind == "dir")) {
		err = dir.RemoveAll(name)
		if err != nil {
			return fmt.Errorf("replace %s: %w", h.Path, err)
		}
	}

	switch h.Kind {
	case "dir":
		err := dir.Mkdir(name, 0o755)
		if err != nil && !errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("make %s: %w", h.Path, err)
		}

		return nil
	case "symlink":
		tmp := "." + name + ".ladulas-hold"

		_ = dir.Remove(tmp)

		err := dir.Symlink(string(h.Content), tmp)
		if err == nil {
			err = treefs.Rename(dir, tmp, dir, name)
		}

		if err != nil {
			_ = dir.Remove(tmp)

			return fmt.Errorf("write %s: %w", h.Path, err)
		}

		return nil
	}

	perm := fs.FileMode(0o644)
	if h.Exec {
		perm = 0o755
	}

	// The temporary file goes in the parent folder's own directory, which
	// the scanner does not index, so that a peer never sees it; beside the
	// target when that cannot be had.
	var tmpDir *treefs.Dir

	err = errors.New("the parent folder has no state directory")
	if state := pathsafe.FolderStateDir(h.FolderPath); state != "" {
		tmpDir, err = treefs.Open(filepath.Join(h.FolderPath, state, "tmp"))
	}

	if err != nil {
		tmpDir, err = dir.OpenDir("", false)
	}

	if err != nil {
		return fmt.Errorf("write %s: %w", h.Path, err)
	}

	defer func() { _ = tmpDir.Close() }()

	tmp := fmt.Sprintf(".%s.ladulas-hold-%d", name, time.Now().UnixNano())

	f, err := tmpDir.Create(tmp, perm)
	if err != nil {
		return fmt.Errorf("write %s: %w", h.Path, err)
	}

	_, err = f.Write(h.Content)
	if err == nil {
		// Create's mode is filtered by the umask; the hook's is not.
		err = f.Chmod(perm)
	}

	if err == nil {
		err = f.Sync()
	}

	if cerr := f.Close(); err == nil {
		err = cerr
	}

	if err == nil {
		err = treefs.Rename(tmpDir, tmp, dir, name)
	}

	if err != nil {
		_ = tmpDir.Remove(tmp)

		return fmt.Errorf("write %s: %w", h.Path, err)
	}

	return nil
}

// diffLimit caps the diff sent with a request.
const diffLimit = 16000

// request is the approval request for a hold, against what this machine
// has. The machine's name is ladulasd's to fill in.
func request(h Hold, l local) *ladulasv1.GitHoldRequest {
	req := &ladulasv1.GitHoldRequest{
		MachineFingerprint: h.Peer,
		Project:            h.Project,
		FolderPath:         h.FolderPath,
		Path:               h.Path,
		Executable:         !h.Deleted && h.Exec,
	}

	switch {
	case h.Deleted:
		req.Change = "delete"
	case !l.exists:
		req.Change = "add"
	default:
		req.Change = "change"
	}

	var oldText, newText []byte

	if l.exists && l.kind == "file" {
		oldText = l.content
	}

	if !h.Deleted && h.Kind == "file" {
		newText = h.Content
	}

	if isText(oldText) && isText(newText) {
		diff := conflictview.UnifiedDiff("this machine", string(oldText), "update", string(newText))
		if len(diff) > diffLimit {
			diff = diff[:diffLimit]
			req.Truncated = true
		}

		req.Diff = diff
	}

	if strings.HasSuffix("/"+h.Path, "/.git/config") {
		req.ConfigChanges = ConfigChanges(string(oldText), string(newText))
	}

	return req
}

func isText(b []byte) bool {
	return utf8.Valid(b) && !bytes.ContainsRune(b, 0)
}
