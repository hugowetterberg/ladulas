package appui

import (
	"context"
	"strings"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/driver/desktop"
	"github.com/hugowetterberg/ladulas/internal/sync/app"
)

// Options configures Run.
type Options struct {
	// SocketPath is the daemon's local API socket.
	SocketPath string
	// Remote, when set, is the peer (an ID or a unique prefix of one)
	// the window manages at first, instead of this machine.
	Remote string
	// PollInterval is how often the tray asks the daemon for its state;
	// 0 means app.DefaultPollInterval.
	PollInterval time.Duration
}

// Run shows the window and the tray icon, and runs the app until it
// quits. With a tray, closing the window only hides it.
func Run(ctx context.Context, a fyne.App, opts Options) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	u := Start(ctx, a, opts)
	u.Window.Show()

	a.Run()
}

// Start builds the window and starts the tray, without showing the
// window or running the app's event loop.
func Start(ctx context.Context, a fyne.App, opts Options) *UI {
	b := app.NewBackend(opts.SocketPath)
	u := New(ctx, a, b)

	u.Go(func() {
		if opts.Remote != "" {
			u.selectRemote(opts.Remote)
		}

		u.Refresh()
	})

	if desk, ok := a.(desktop.App); ok {
		u.Window.SetCloseIntercept(u.Window.Hide)

		StartTray(ctx, desk, app.NewMonitor(b, opts.PollInterval), func(page string) {
			u.Window.Show()
			u.Window.RequestFocus()

			if page == "" {
				u.Go(u.Refresh)

				return
			}

			u.SetTargetLocal()
			u.Show(page)
		}, func(app.Tray) {
			// What the tray noticed changed on this machine; the window
			// shows it too.
			if !u.Target().Remote() {
				u.Go(u.Refresh)
			}
		})
	}

	return u
}

// SetTargetLocal switches the window to this machine without reloading.
func (u *UI) SetTargetLocal() {
	u.mu.Lock()
	defer u.mu.Unlock()

	u.target = app.Local
}

// selectRemote switches to the paired peer whose ID starts with prefix.
func (u *UI) selectRemote(prefix string) {
	ctx, cancel := context.WithTimeout(u.ctx, callTimeout)
	defer cancel()

	targets, err := u.Backend.Targets(ctx)
	if err != nil {
		u.say(err)

		return
	}

	var found []app.Target

	for _, t := range targets {
		if t.Target.Remote() && strings.HasPrefix(string(t.Target), prefix) {
			found = append(found, t.Target)
		}
	}

	if len(found) != 1 {
		u.say(errNoSuchPeer(prefix, len(found)))

		return
	}

	u.mu.Lock()
	u.target = found[0]
	u.mu.Unlock()
}

type noSuchPeerError struct {
	prefix string
	n      int
}

func (e noSuchPeerError) Error() string {
	if e.n == 0 {
		return "no paired peer " + e.prefix
	}

	return "peer ID prefix " + e.prefix + " is ambiguous"
}

func errNoSuchPeer(prefix string, n int) error { return noSuchPeerError{prefix: prefix, n: n} }

// StartTray keeps the tray icon and menu in step with the monitor until
// ctx ends. open is called from the menu, on the UI goroutine, with the
// page to show ("" for the current one); changed is called off it after
// every change.
func StartTray(
	ctx context.Context, desk desktop.App, m *app.Monitor, open func(page string), changed func(app.Tray),
) {
	desk.SetSystemTrayIcon(TrayIcon(app.TrayOffline))
	desk.SetSystemTrayMenu(TrayMenu(app.TrayOf(nil, nil), open))

	go m.Run(ctx, func(t app.Tray) {
		fyne.Do(func() {
			desk.SetSystemTrayMenu(TrayMenu(t, open))
			desk.SetSystemTrayIcon(TrayIcon(t.State))
		})

		if changed != nil {
			changed(t)
		}
	})
}
