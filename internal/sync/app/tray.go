package app

import (
	"context"
	"fmt"
	"slices"
	"time"

	"connectrpc.com/connect"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"google.golang.org/protobuf/proto"
)

// DefaultPollInterval is how long the tray waits before trying the daemon
// again when it is down or its stream ended, and how often it asks a
// daemon too old to push its sync summary.
const DefaultPollInterval = 2 * time.Second

// TrayState is what the tray icon shows.
type TrayState int

const (
	// TrayOffline: the daemon is not running, or did not answer.
	TrayOffline TrayState = iota
	TraySynced
	TraySyncing
	TrayConflicts
)

func (s TrayState) String() string {
	switch s {
	case TraySynced:
		return "synced"
	case TraySyncing:
		return "syncing"
	case TrayConflicts:
		return "conflicts"
	case TrayOffline:
		return "offline"
	}

	return fmt.Sprintf("TrayState(%d)", int(s))
}

// Tray is the tray's view of the local daemon.
type Tray struct {
	State TrayState
	// Summary is nil when the daemon could not be asked.
	Summary *localv1.GetSyncSummaryResponse
	// Err is why the daemon could not be asked.
	Err error
}

// TrayOf turns a summary, or the error asking for it, into a tray.
func TrayOf(sum *localv1.GetSyncSummaryResponse, err error) Tray {
	if err != nil || sum == nil {
		return Tray{State: TrayOffline, Err: err}
	}

	t := Tray{Summary: sum}

	switch sum.GetState() {
	case localv1.SyncState_SYNC_STATE_CONFLICTS:
		t.State = TrayConflicts
	case localv1.SyncState_SYNC_STATE_SYNCING:
		t.State = TraySyncing
	case localv1.SyncState_SYNC_STATE_SYNCED, localv1.SyncState_SYNC_STATE_UNSPECIFIED:
		t.State = TraySynced
	}

	return t
}

// Equal reports whether two trays show the same.
func (t Tray) Equal(o Tray) bool {
	if t.State != o.State || (t.Err == nil) != (o.Err == nil) {
		return false
	}

	if t.Err != nil && Describe(t.Err) != Describe(o.Err) {
		return false
	}

	return proto.Equal(t.Summary, o.Summary)
}

// Title is the one-line state, for the tray's tooltip and the top of its
// menu.
func (t Tray) Title() string {
	switch t.State {
	case TrayOffline:
		if t.Err != nil && !DaemonDown(t.Err) {
			return "psync: " + Describe(t.Err)
		}

		return "psync: daemon not running"
	case TrayConflicts:
		return fmt.Sprintf("psync: %s", plural(int(t.Summary.GetConflicts()), "conflict", "conflicts"))
	case TraySyncing:
		if t.Summary.GetSyncingProjects() == 0 && t.Summary.GetFirstScanFolders() > 0 {
			return "psync: first scan of " +
				plural(int(t.Summary.GetFirstScanFolders()), "parent folder", "parent folders")
		}

		return fmt.Sprintf("psync: syncing %s",
			plural(int(t.Summary.GetSyncingProjects()), "project", "projects"))
	case TraySynced:
		return "psync: synced"
	}

	return "psync"
}

// Lines lists what needs attention, one line each, for the tray menu.
func (t Tray) Lines() []string {
	s := t.Summary
	if s == nil {
		return nil
	}

	var out []string

	add := func(n int32, one, many string) {
		if n > 0 {
			out = append(out, plural(int(n), one, many))
		}
	}

	add(s.GetConflicts(), "conflict", "conflicts")
	add(s.GetPendingPeers(), "pairing request", "pairing requests")
	add(s.GetPendingLargeFiles(), "large file waiting for approval", "large files waiting for approval")
	add(s.GetSyncingProjects(), "project syncing", "projects syncing")
	add(s.GetFirstScanFolders(), "parent folder in its first scan", "parent folders in their first scan")
	add(s.GetPeersNeedingUpgrade(), "peer needs an upgrade", "peers need an upgrade")
	add(s.GetUnpreparedFolders(), "parent folder missing", "parent folders missing")

	out = append(out, fmt.Sprintf("%d of %s connected", s.GetConnectedPeers(),
		plural(int(s.GetPairedPeers()), "peer", "peers")))

	return slices.Clip(out)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}

	return fmt.Sprintf("%d %s", n, many)
}

// Monitor follows the local daemon's sync summary and reports every
// change of the tray. The daemon pushes each change on a stream, so an
// idle tray costs nothing; a daemon too old for that is polled instead.
// While the daemon is down the monitor tries again every interval, so the
// tray recovers when it starts.
type Monitor struct {
	session  *Session
	interval time.Duration
}

// NewMonitor creates a monitor of the backend's local daemon. An
// interval of 0 means DefaultPollInterval.
func NewMonitor(b *Backend, interval time.Duration) *Monitor {
	if interval <= 0 {
		interval = DefaultPollInterval
	}

	return &Monitor{session: b.Session(Local), interval: interval}
}

// Poll asks the daemon once.
func (m *Monitor) Poll(ctx context.Context) Tray {
	ctx, cancel := context.WithTimeout(ctx, max(m.interval, time.Second))
	defer cancel()

	return TrayOf(m.session.Summary(ctx))
}

// Run follows the daemon until ctx ends, calling changed with the first
// tray and with every tray that differs from the one before.
func (m *Monitor) Run(ctx context.Context, changed func(Tray)) {
	var (
		last  Tray
		first = true
	)

	report := func(t Tray) {
		if first || !t.Equal(last) {
			changed(t)
		}

		first = false
		last = t
	}

	stream := true

	for ctx.Err() == nil {
		if stream {
			err := m.session.WatchSummary(ctx, func(sum *localv1.GetSyncSummaryResponse) {
				report(TrayOf(sum, nil))
			})
			if ctx.Err() != nil {
				return
			}

			if connect.CodeOf(err) == connect.CodeUnimplemented {
				stream = false

				continue
			}

			// The daemon is down, stopping, or went away: ask it once,
			// which says which, and try the stream again in a while.
			report(m.Poll(ctx))

			if ctx.Err() != nil {
				return
			}
		} else {
			t := m.Poll(ctx)
			if ctx.Err() != nil {
				return
			}

			report(t)
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(m.interval):
		}
	}
}
