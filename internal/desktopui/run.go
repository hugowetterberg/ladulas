package desktopui

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"fyne.io/fyne/v2"
	fynedesk "fyne.io/fyne/v2/driver/desktop"

	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/localapi"
	syncapp "github.com/hugowetterberg/ladulas/internal/sync/app"
	"github.com/hugowetterberg/ladulas/internal/sync/appui"
)

// Options configure Run and Start.
type Options struct {
	// Client is the control socket. Required.
	Client *localapi.Client
	// Handover is this process's claim on the session, made before the
	// app was. Optional: without one, a later launch is not handed over.
	Handover *Handover
	Logger   *slog.Logger
	// Do runs a function on the UI goroutine and waits for it: fyne.Do
	// and fyne.DoAndWait unless set. Fyne's test driver runs both on
	// whichever goroutine calls them, so a test that drives the shell
	// from several passes a serialiser here, as the package's own tests
	// do.
	Do func(func())
	// SyncSocket is ladulas-sync's local API, which the tray watches for
	// conflicts and peers that are behind. Empty is the default socket;
	// "off" watches nothing, as the package's tests do. The Sync page
	// reads it too.
	SyncSocket string
	// PsyncPreferences is psync's desktop preferences file, brought into
	// this app's preferences once (appui.ImportPsyncPreferences). Empty
	// looks for none.
	PsyncPreferences string
}

// Run starts the desktop application and blocks until it quits.
//
// It has to be called on the goroutine main started. Fyne's GL driver locks
// that goroutine to the main OS thread when it is imported, and its loop
// must run there; run it anywhere else and the first call that has to be
// made on the main thread waits for a loop that is not running on it — the
// class of hang that froze the Wails shell's Quit (§12).
//
// The context ending is a signal, and quits the app the way the tray's
// Quit does.
func Run(ctx context.Context, a fyne.App, opts Options) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	u, err := Start(ctx, a, opts)
	if err != nil {
		return err
	}

	stopped := context.AfterFunc(ctx, func() {
		fyne.Do(u.quit)
	})
	defer stopped()

	a.Run()

	cancel()
	u.stopped()

	return nil
}

// Start builds the window and the desktop behind it, puts up the tray, and
// attaches to the daemon, without showing the window or running the app's
// loop. The window opens itself when the store turns out to be sealed, when
// a request arrives, or when a later launch asks for it.
func Start(ctx context.Context, a fyne.App, opts Options) (*UI, error) {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	// Before the window is built: psync's appearance, when Ladulås has
	// none, is the one New draws in.
	if opts.PsyncPreferences != "" {
		copied, err := appui.ImportPsyncPreferences(opts.PsyncPreferences, a.Preferences())
		if err != nil {
			logger.Warn("could not bring psync's preferences across", "error", err.Error())
		} else if copied {
			logger.Info("brought psync's desktop preferences across")
		}
	}

	u := New(ctx, a, logger)

	if opts.Do != nil {
		u.do, u.doWait = opts.Do, opts.Do
	}

	d, err := desktop.New(desktop.Options{
		Client: opts.Client,
		Screen: u,
		Logger: logger,
	})
	if err != nil {
		return nil, fmt.Errorf("build the desktop: %w", err)
	}

	u.bind(d)

	// Nothing may show a window before the loop runs. What makes that a
	// live case rather than a startup race is the ordinary state of a
	// desktop at login: a sealed store asks for the window the moment the
	// front end attaches, which is usually before the loop has started
	// (decision I).
	a.Lifecycle().SetOnStarted(func() {
		u.do(u.onStarted)
	})

	// A left click on the tray shows the window without asking this
	// package; the window coming to the front is how it finds out.
	//
	// It also says the application has the focus, which is what decides
	// whether a popup arriving is announced with a notification too; any
	// of its windows losing it says it has not.
	a.Lifecycle().SetOnEnteredForeground(func() {
		u.foreground.Store(true)

		u.do(func() {
			// A popup taking the focus says nothing about the main
			// window, which the lifecycle cannot tell apart from it. So
			// while a popup is up, only a main window already known to
			// be shown counts; the cost is a tray click during a popup
			// leaving the poller off until the window is next shown.
			if u.popup != nil && !u.shown.Load() {
				return
			}

			u.visible(true)
		})
	})

	a.Lifecycle().SetOnExitedForeground(func() {
		u.foreground.Store(false)
	})

	if desk, ok := a.(fynedesk.App); ok {
		StartTray(u, desk)

		// The toolkit's complaint about a session with nowhere to put the
		// icon is a D-Bus error; this says what it means.
		desktop.WarnIfNoTrayHost(logger)
	}

	opts.Handover.attach(u.ShowMain)

	// One tray (decided 2026-12-08): sync's state joins the approvals' on
	// it, ranked below an approval waiting and a sealed store.
	if opts.SyncSocket != "off" {
		socket := opts.SyncSocket
		if socket == "" {
			socket = localapi.DefaultSyncSocketPath()
		}

		u.syncSocket = socket

		monitor := syncapp.NewMonitor(syncapp.NewBackend(socket), 0)

		// A change of sync's state is also when its folders in the
		// sidebar may read differently.
		go monitor.Run(ctx, func(t syncapp.Tray) {
			d.SetSync(desktop.SyncTray(t))
			u.do(u.refreshSync)
		})
	}

	done := make(chan struct{})
	u.stopped = func() {
		<-done
	}

	go func() {
		defer close(done)

		err := d.Run(ctx)
		if err != nil && !errors.Is(err, context.Canceled) {
			logger.Error("the approval stream stopped", "error", err.Error())
		}
	}()

	return u, nil
}

// Handover is this process's claim to be the session's desktop application
// (desktop.Claim), made before there is a window: a later launch that finds
// it asks for Home and exits, and the window shows itself once there is one.
type Handover struct {
	single *desktop.Single

	mu     sync.Mutex
	show   func(desktop.Route)
	wanted *desktop.Route
}

// Claim makes this process the session's desktop application, or hands
// over to the one that already is, in which case it returns false and the
// process has nothing left to do.
//
// It comes before anything else, the toolkit included: a second desktop
// application is worse than a duplicate, since it registers a second
// approver and every prompt arrives twice. A session with no runtime
// directory has nowhere to put the socket, and goes on without the claim.
func Claim(logger *slog.Logger) (*Handover, bool, error) {
	if logger == nil {
		logger = slog.Default()
	}

	path, err := desktop.SinglePath()
	if errors.Is(err, desktop.ErrNoRuntimeDir) {
		logger.Warn("this session has no runtime directory, so a second " +
			"launch cannot be handed over to this one")

		return nil, true, nil
	}

	if err != nil {
		return nil, false, fmt.Errorf("find the single-instance socket: %w", err)
	}

	return ClaimAt(path, logger)
}

// ClaimAt is Claim with the socket's path given.
func ClaimAt(path string, logger *slog.Logger) (*Handover, bool, error) {
	h := Handover{}

	single, first, err := desktop.Claim(path, desktop.Home, h.handle, logger)
	if err != nil {
		return nil, false, fmt.Errorf("claim the session: %w", err)
	}

	if !first {
		return nil, false, nil
	}

	h.single = single

	return &h, true, nil
}

// handle is a later launch asking for a route. Before there is a window it
// is remembered.
func (h *Handover) handle(route desktop.Route) {
	h.mu.Lock()

	show := h.show
	if show == nil {
		h.wanted = &route
	}

	h.mu.Unlock()

	if show == nil {
		return
	}

	show(route)
}

// attach gives the claim a window to show, and shows what was asked for
// before there was one. A nil claim does nothing.
func (h *Handover) attach(show func(desktop.Route)) {
	if h == nil {
		return
	}

	h.mu.Lock()
	h.show = show
	wanted := h.wanted
	h.wanted = nil
	h.mu.Unlock()

	if wanted == nil {
		return
	}

	show(*wanted)
}

// Close gives the session up. A nil claim does nothing.
func (h *Handover) Close() error {
	if h == nil || h.single == nil {
		return nil
	}

	if err := h.single.Close(); err != nil {
		return fmt.Errorf("give up the session: %w", err)
	}

	return nil
}
