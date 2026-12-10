// Package app is the desktop app's logic, kept apart from its GUI so that
// it builds without cgo and is tested without a display: talking to the
// daemon on its socket, directly or forwarded to a headless peer, telling
// a daemon that is not running from other failures, the tray state, and
// every operation the app's views offer. cmd/psync-app puts a Fyne GUI on
// top of it (internal/appui).
//
// Nothing here may be imported by the daemon or the CLI, and nothing here
// may import Fyne.
package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"sync"
	"syscall"

	"connectrpc.com/connect"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
	"github.com/hugowetterberg/ladulas/internal/sync/localapi"
	"github.com/hugowetterberg/ladulas/internal/sync/remoteadmin"
)

// Actor is how changes the app makes are recorded in the rule history.
const Actor = "app"

// Local is the Target of this machine's own daemon.
const Local = ""

// Target is the machine an operation runs on: Local, or the ID of a peer
// that granted this machine admin, whose calls this machine's daemon
// forwards to it.
type Target string

// Remote reports whether the target is a peer.
func (t Target) Remote() bool { return t != Local }

// Backend talks to the daemon on its socket. The app only ever talks to
// its own daemon; calls for a headless peer are forwarded by that daemon.
type Backend struct {
	socket string

	mu      sync.Mutex
	clients map[Target]localapi.Clients
}

// NewBackend creates a backend for the daemon listening on socketPath.
func NewBackend(socketPath string) *Backend {
	return &Backend{socket: socketPath, clients: make(map[Target]localapi.Clients)}
}

// SocketPath is the daemon's socket.
func (b *Backend) SocketPath() string { return b.socket }

// Session returns the operations on a target.
func (b *Backend) Session(t Target) *Session {
	b.mu.Lock()
	defer b.mu.Unlock()

	c, ok := b.clients[t]
	if !ok {
		if t.Remote() {
			c = localapi.NewRemoteClients(b.socket, string(t))
		} else {
			c = localapi.NewClients(b.socket)
		}

		b.clients[t] = c
	}

	return &Session{target: t, c: c}
}

// ErrDaemonDown is what Describe reports, and errors.Is finds, when this
// machine's daemon is not running.
var ErrDaemonDown = errors.New("the psync daemon is not running")

// DaemonDown reports whether err means that nothing answers on the
// daemon's socket: the socket file is missing, or nothing listens on it.
// A peer that cannot be reached is not this: its error comes from the
// daemon, which is running.
func DaemonDown(err error) bool {
	if err == nil {
		return false
	}

	if errors.Is(err, ErrDaemonDown) {
		return true
	}

	return errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ENOENT) ||
		errors.Is(err, fs.ErrNotExist)
}

// Describe turns an error from an operation into a sentence for the
// user.
func Describe(err error) string {
	if err == nil {
		return ""
	}

	if DaemonDown(err) {
		return ErrDaemonDown.Error() + ": start it with systemctl --user start psync"
	}

	var ce *connect.Error
	if errors.As(err, &ce) {
		msg := ce.Message()

		switch {
		case strings.Contains(msg, remoteadmin.ErrNotAdmin.Error()):
			return "the peer has not granted this machine admin; run psync peer grant-admin on it"
		case ce.Code() == connect.CodeUnavailable:
			return "unreachable: " + msg
		}

		if msg != "" {
			return msg
		}
	}

	return err.Error()
}

// Confirmation is what the user is asked before an operation the design
// guards with an interactive confirmation: approving a peer, granting
// admin, and opting out of a project, which moves its local copy to the
// trash. An agent cannot click, which is the point.
type Confirmation struct {
	Title   string
	Message string
	// Action labels the button that agrees; "Approve" when empty.
	Action string
}

// Confirmer asks the user, and reports whether they agreed. The GUI shows
// a dialog; it must never answer on its own.
type Confirmer func(ctx context.Context, c Confirmation) bool

// ErrNotConfirmed is returned when the user declined a confirmation.
var ErrNotConfirmed = errors.New("not confirmed")

// ErrLocalOnly is returned for an operation that is done only on the
// machine itself, such as granting admin, when it is asked of a peer.
var ErrLocalOnly = remoteadmin.ErrLocalOnly

func confirm(ctx context.Context, ask Confirmer, c Confirmation) error {
	if ask == nil || !ask(ctx, c) {
		return ErrNotConfirmed
	}

	return nil
}

// Session runs operations on one target.
type Session struct {
	target Target
	c      localapi.Clients
}

// Target is the machine the session runs operations on.
func (s *Session) Target() Target { return s.target }

// Info describes the target's daemon. It doubles as the check that a
// target can be reached and administered.
func (s *Session) Info(ctx context.Context) (*localv1.GetInfoResponse, error) {
	res, err := s.c.Daemon.GetInfo(ctx, &localv1.GetInfoRequest{})
	if err != nil {
		return nil, fmt.Errorf("get info: %w", err)
	}

	return res, nil
}
