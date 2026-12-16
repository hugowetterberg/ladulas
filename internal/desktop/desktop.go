// Package desktop is every decision the desktop window makes, with no
// toolkit in it (§12, decision AA).
//
// It holds the popup queue, the card and the grant picker composed from the
// bridge's views, the topics a page draws and what it lays out of them, the
// gate's words, the tray's state and the single-instance socket. What it does
// not hold is a pixel: the window is reached through Screen, so that a toolkit draws what it is told and
// decides nothing, and everything here is testable without a display. The
// Fyne shell in internal/desktopui is the toolkit that draws it (decision
// BB).
//
// It talks to the instance the way every Go shell does, through the bridge's
// own handler (frontend.API) rather than into the session, so that every
// answer goes through the one code path that bounds a promise, writes the
// audit reason and refuses a request already settled (decision AK). Like
// internal/frontend it imports no GUI toolkit and no cgo, which
// deps_test.go holds it to.
package desktop

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/hugowetterberg/ladulas/internal/frontend"
	"github.com/hugowetterberg/ladulas/internal/localapi"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// ApproverID is the name this desktop answers under in the audit log.
const ApproverID = "desktop"

// Options configure a desktop.
type Options struct {
	// Client is the control socket. Required.
	Client *localapi.Client
	// Screen is the window. Required.
	Screen Screen
	Logger *slog.Logger
}

// Desktop is the desktop application without its window: attached to a
// daemon through a front end, holding the queue, and telling the screen what
// to draw.
type Desktop struct {
	front *frontend.Frontend
	// observer is the Observe stream the store's state and the children
	// arrive on (decision CE).
	observer *localapi.Observer
	api      *frontend.API
	screen   Screen
	queue    *Queue
	log      *slog.Logger

	// trayMu orders the tray's redraws, so that two changes noticed at once
	// cannot reach the screen in the opposite order. It is taken before mu.
	trayMu sync.Mutex
	// tellMu orders what the screen is told about the model, so that a
	// lock state worked out without the stream cannot land after, and undo,
	// an event the stream delivered meanwhile.
	tellMu sync.Mutex

	mu       sync.Mutex
	attached bool
	// observing says the Observe stream is up and has said something, so
	// lock is what it last said rather than what a Status call read.
	observing bool
	lock      bridge.LockView
	// away is the daemon's word that nobody is here, so its tool rules are
	// not answering (decision BC).
	away bool
	// sync is the sync process's part of the tray, from SetSync.
	sync TrayPart
	// children is the daemon's children's part, from the children topic.
	children TrayPart
	// model is every topic the Observe stream has said, as the window draws
	// it (frontend.ApplyObserved).
	model bridge.InstanceView
	tray  Tray
	drawn bool

	// ctx is Run's, for the calls do-not-disturb makes.
	ctx context.Context
	// quiet is do-not-disturb (quiet.go), quietTimer what ends it, and
	// quietEpoch what tells a timer that fired late that it was replaced.
	quiet      Quiet
	quietTimer *time.Timer
	quietEpoch int
}

// New builds a desktop. It makes no call: a desktop starts whether or not a
// daemon is running, and says which it found.
func New(opts Options) (*Desktop, error) {
	if opts.Screen == nil {
		return nil, errors.New("desktop: no screen")
	}

	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}

	d := &Desktop{
		screen: opts.Screen,
		log:    logger,
		lock:   bridge.LockView{State: bridge.StateNotRunning},
	}

	front, err := frontend.New(frontend.Options{
		Client:   opts.Client,
		ID:       ApproverID,
		Attached: d.setAttached,
		Logger:   logger,
	})
	if err != nil {
		return nil, fmt.Errorf("build the front end: %w", err)
	}

	session := front.Session()

	d.front = front
	d.api = frontend.NewAPI(session.Handler())
	d.queue = NewQueue(QueueOptions{
		Popups:  opts.Screen,
		Deny:    session.Deny,
		Changed: d.refreshTray,
	})

	front.SetPresenter(NewPresenter(d.queue, PresenterOptions{
		Announced: d.announce,
	}))

	d.observer = d.newObserver(opts.Client.SocketPath())

	return d, nil
}

// API is the bridge, typed: what every page reads and every button calls.
func (d *Desktop) API() *frontend.API {
	return d.api
}

// Rules is the tool rules (decision BC), reached through the front end
// rather than the bridge, which a phone serves too.
func (d *Desktop) Rules() Rules {
	return d.front
}

// Tools is what the Tools pages edit (decision BQ).
func (d *Desktop) Tools() Tools {
	return d.front
}

// Queue is the popup queue the screen reports closed popups to.
func (d *Desktop) Queue() *Queue {
	return d.queue
}

// Attached reports whether the approval stream is up.
func (d *Desktop) Attached() bool {
	d.mu.Lock()
	defer d.mu.Unlock()

	return d.attached
}

// Tray is what the tray shows now.
func (d *Desktop) Tray() Tray {
	d.mu.Lock()
	defer d.mu.Unlock()

	return d.tray
}

// Run attaches to the daemon and stays attached until the context ends. A
// daemon that is not running is a state to wait out rather than an error,
// so it returns only when the context does — and says to the queue that
// nothing may open any more before it does.
func (d *Desktop) Run(ctx context.Context) error {
	d.mu.Lock()
	d.ctx = ctx
	d.mu.Unlock()

	d.refreshTray()

	observing := make(chan struct{})

	go func() {
		defer close(observing)

		d.observe(ctx)
	}()

	err := d.front.Run(ctx)

	d.queue.Quit()

	<-observing

	if err != nil {
		return fmt.Errorf("run the approval stream: %w", err)
	}

	return nil
}

// Quit says the application is on its way out. It goes before the toolkit
// is asked to quit, because what it stops is a popup being opened while the
// windows are being closed.
func (d *Desktop) Quit() {
	d.queue.Quit()
}

// Unlock hands a passphrase to the daemon and wipes it. An empty one asks
// for the keychain, for an instance enrolled to unlock at login.
func (d *Desktop) Unlock(passphrase Passphrase) (bridge.LockView, error) {
	defer passphrase.Wipe()

	view, err := d.api.Unlock(passphrase)
	if err != nil {
		return bridge.LockView{}, fmt.Errorf("unlock the store: %w", err)
	}

	d.mu.Lock()
	away := d.away
	d.mu.Unlock()

	d.observeLock(view, away)

	return view, nil
}

// Lock suspends approval here, or with seal wipes the store key (§10).
func (d *Desktop) Lock(seal bool) (bridge.LockView, error) {
	view, err := d.api.Lock(bridge.LockBody{Seal: seal})
	if err != nil {
		return bridge.LockView{}, fmt.Errorf("lock the store: %w", err)
	}

	d.mu.Lock()
	away := d.away
	d.mu.Unlock()

	d.observeLock(view, away)

	return view, nil
}

// observeLock takes a store state an unlock or a lock call answered with,
// so that the tray says it at once rather than when the stream does.
func (d *Desktop) observeLock(lock bridge.LockView, away bool) {
	d.mu.Lock()
	d.lock = lock
	d.away = away
	d.mu.Unlock()

	d.refreshTray()
}

// setAttached is the front end saying the stream came up or went down.
//
// A sealed store opens the window at the gate the moment there is a daemon
// to type the passphrase at, which is the ordinary way a desktop starts
// since decision I.
//
// The Observe stream, while it is up, is what says the store's state: a
// Status read here may be older than what the stream has already said, and
// the approval stream breaking on its own does not make the store any
// different. With no stream, the state is read here, as it was before
// decision CE.
func (d *Desktop) setAttached(attached bool) {
	d.mu.Lock()
	observing := d.observing
	d.mu.Unlock()

	read := bridge.LockView{State: bridge.StateNotRunning}
	if attached && !observing {
		read = d.front.State()
	}

	d.mu.Lock()
	d.attached = attached

	if !d.observing {
		d.lock = read
	}

	lock := d.lock
	d.mu.Unlock()

	d.refreshTray()

	// Without the stream, the window hears of the daemon coming and going
	// from here.
	if !observing {
		d.tellLock(false)
	}

	if attached && Gated(lock) {
		d.screen.ShowMain(Route{Name: RouteSettings})
	}
}

func (d *Desktop) refreshTray() {
	d.trayMu.Lock()
	defer d.trayMu.Unlock()

	waiting := d.queue.Waiting()

	d.mu.Lock()

	tray := Combine(CoreTray(d.attached, d.lock, d.away, waiting), d.sync, d.children)
	tray.Quiet = d.quiet
	same := d.drawn && trayEqual(tray, d.tray)

	d.tray = tray
	d.drawn = true
	d.mu.Unlock()

	if same {
		return
	}

	d.screen.SetTray(tray)
}

// announce is an auto-approved request, which still says so: a silent
// auto-approval is how approval fatigue turns into an unnoticed compromise
// (§9).
func (d *Desktop) announce(activity bridge.ActivityView) {
	// Do-not-disturb holds the announcement back with the popups. The
	// Activity page still has it.
	if d.Quiet().On {
		return
	}

	d.screen.Notify("Ladulås "+activity.Outcome, activity.Title)
}

func trayEqual(a, b Tray) bool {
	return a.Rank == b.Rank && a.Title == b.Title && a.Quiet == b.Quiet &&
		slices.Equal(a.Items, b.Items)
}
