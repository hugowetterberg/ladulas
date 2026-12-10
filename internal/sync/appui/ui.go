// Package appui is sync's pages, drawn with Fyne and mounted in Ladulås's
// window: a sidebar of Home and the parent folders and their projects, a page
// for whatever is selected there, and Settings for what is rarely needed. The
// logic lives in internal/sync/app; this package only lays it out. It imports
// Fyne but not its GL driver (fyne.io/fyne/v2/app), so its tests run on
// Fyne's test driver without a display.
//
// It was psync's whole desktop application. Inside Ladulås it owns no window,
// no theme and no tray: the window is Ladulås's (Content is what goes in its
// pane), the theme is kit's, and sync's state is on the one tray through
// internal/desktop's SyncTray.
package appui

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/dialog"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	"github.com/hugowetterberg/ladulas/internal/sync/app"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
)

// callTimeout bounds every call to the daemon. Calls forwarded to a peer
// that has gone away fail rather than hang.
const callTimeout = 30 * time.Second

// toastTimeout is how long a toast stays up.
const toastTimeout = 8 * time.Second

// Pages the window can be asked to show by name, from the tray and from
// links between pages. The settings pages are tabs of Settings.
const (
	PageHome        = "Home"
	PageConflicts   = "Conflicts"
	PageDevices     = "Devices"
	PageFolders     = "Folders"
	PageGlobalRules = "Global rules"
	PageTrash       = "Trash"
	PageHistory     = "Rule history"
	PageDiagnostics = "Diagnostics"
)

// loader is something on screen that loads what it shows.
type loader interface {
	// load fetches what is shown from s, beyond the snapshot everything
	// shares, and returns the function that puts it on screen, to be run
	// on the UI goroutine.
	load(ctx context.Context, s *app.Session, snap *snapshot) (func(), error)
}

// page is what the main area shows.
type page interface {
	loader
	content() fyne.CanvasObject
}

// UI is sync's part of the window.
type UI struct {
	App fyne.App
	// Window is the window the pages are drawn in, which their dialogs,
	// menus and toasts are shown over. It is not this package's.
	Window  fyne.Window
	Backend *app.Backend
	// Confirm asks the user before approving a peer or granting admin.
	// It shows a dialog unless a test replaces it.
	Confirm app.Confirmer

	ctx context.Context //nolint:containedctx // the window's lifetime

	// do runs a function on the UI goroutine, and doWait waits for it
	// too: fyne.Do and fyne.DoAndWait, unless a test serialises them
	// with its own interaction.
	do, doWait func(func())

	wg sync.WaitGroup
	// ready is set once New has built the window.
	ready atomic.Bool
	// live counts the streams pages follow while on screen, which Wait
	// does not wait for.
	live sync.WaitGroup

	mu      sync.Mutex
	target  app.Target
	targets []app.TargetInfo

	machine *machinePicker
	message *widget.Label
	// messageBox holds message, hidden while it is empty.
	messageBox fyne.CanvasObject
	main       *fyne.Container
	nav        *sidebar
	split      *sideSplit
	obj        fyne.CanvasObject

	// current is the page on screen and key its place in the sidebar;
	// both are used on the UI goroutine.
	current page
	key     string
	// overlay is a dialog that reloads with the page, if one is open.
	overlay loader

	home      *homePage
	conflicts *conflictsView
	folder    *folderPage
	project   *projectPage
	settings  *settingsPage

	// The toast on screen, its Undo button, and the timer that hides
	// it; used on the UI goroutine.
	// icons are the buttons with line icons, drawn again in the theme's
	// colours when it changes; used on the UI goroutine.
	icons map[*widget.Button]iconSpec

	toastPop   *widget.PopUp
	toastUndo  *widget.Button
	toastTimer *time.Timer
}

// New builds sync's pages for the daemon behind b, to be drawn in w. ctx
// bounds every call they make. It sets neither the window's content nor the
// app's theme: Content is what to put in the window.
func New(ctx context.Context, a fyne.App, w fyne.Window, b *app.Backend) *UI {
	u := UI{App: a, Window: w, Backend: b, ctx: ctx, do: fyne.Do, doWait: fyne.DoAndWait}
	u.Confirm = u.dialogConfirm

	// Before anything is laid out: layouts built from here on ask this
	// window, and it ignores them until it is built.
	relayout = u.relayout

	u.icons = make(map[*widget.Button]iconSpec)
	u.machine = newMachinePicker(&u, u.selectMachine)

	u.message = widget.NewLabel("")
	u.message.Wrapping = fyne.TextWrapWord
	u.message.Importance = widget.DangerImportance

	u.home = newHomePage(&u)
	u.conflicts = newConflictsView(&u)
	u.folder = newFolderPage(&u)
	u.project = newProjectPage(&u)
	u.settings = newSettingsPage(&u)
	u.nav = newSidebar(&u)

	u.main = container.NewStack()

	// The page scrolls sideways when squeezed, rather than holding the
	// sidebar's divider in place: some pages are wider than what is left
	// of a window of an ordinary size.
	// The error line takes room only while there is an error.
	u.messageBox = pad(8, 8, pageMargin, pageMargin, u.message)
	u.messageBox.Hide()

	body := container.NewHScroll(container.NewBorder(nil, u.messageBox, nil, nil, u.main))
	u.split = newSideSplit(a, u.nav.obj, body)

	u.obj = u.split.obj

	u.ready.Store(true)

	// Async: the listener may run inside a call that holds the UI.
	a.Settings().AddListener(func(fyne.Settings) { u.Go(func() { u.do(u.retheme) }) })

	u.showPage(u.home, keyHome, false)

	return &u
}

// Content is the pages, to be put in the window.
func (u *UI) Content() fyne.CanvasObject {
	return u.obj
}

// Go runs fn off the UI goroutine. Wait waits for everything started
// with it.
func (u *UI) Go(fn func()) {
	u.wg.Add(1)

	go func() {
		defer u.wg.Done()

		fn()
	}()
}

// Wait waits until every call started with Go has finished.
func (u *UI) Wait() {
	u.wg.Wait()
}

// Target is the machine the window manages.
func (u *UI) Target() app.Target {
	u.mu.Lock()
	defer u.mu.Unlock()

	return u.target
}

// SetTarget switches the window to another machine, back to its Home,
// and reloads it.
func (u *UI) SetTarget(t app.Target) {
	u.mu.Lock()
	u.target = t
	u.mu.Unlock()

	u.doWait(func() { u.showPage(u.home, keyHome, false) })

	u.Refresh()
}

// session is the session of the machine the window manages.
func (u *UI) session() *app.Session {
	return u.Backend.Session(u.Target())
}

// Show shows a page by its name, one of the Page constants. Call it on
// the UI goroutine.
func (u *UI) Show(name string) {
	switch name {
	case PageHome:
		u.showPage(u.home, keyHome, true)
	case PageConflicts:
		u.showPage(u.conflicts, keyConflicts, true)
	case PageDevices, PageFolders, PageGlobalRules, PageTrash, PageHistory, PageDiagnostics:
		u.settings.selectTab(name)
		u.showPage(u.settings, keySettings, true)
	}
}

// ShowFolder shows a parent folder's page. Call it on the UI goroutine.
func (u *UI) ShowFolder(folderID string) {
	u.folder.set(folderID)
	u.showPage(u.folder, folderKey(folderID), true)
}

// ShowProject shows a project's page, on its rules when rules is set.
// Call it on the UI goroutine.
func (u *UI) ShowProject(folderID, name string, rules bool) {
	u.project.set(folderID, name, rules)
	u.showPage(u.project, projectKey(folderID, name), true)
}

// showPage puts a page in the main area and, when load is set, loads it.
func (u *UI) showPage(p page, key string, load bool) {
	if u.current != p {
		if l, ok := u.current.(liveView); ok {
			l.stopLive()
		}

		if l, ok := p.(liveView); ok {
			defer l.startLive()
		}
	}

	u.current, u.key = p, key
	u.main.Objects = []fyne.CanvasObject{p.content()}
	u.main.Refresh()
	u.nav.highlight(key)

	if load {
		u.Go(u.Refresh)
	}
}

// snapshot is what every page shares, loaded once per refresh.
type snapshot struct {
	target    app.Target
	now       time.Time
	report    *localv1.GetStatusResponse
	demoted   []app.Demoted
	summary   *localv1.GetSyncSummaryResponse
	large     []*localv1.PendingLargeFile
	limit     int64
	peers     []*localv1.Peer
	self      string
	connected map[string]bool
}

func loadSnapshot(ctx context.Context, s *app.Session) (*snapshot, error) {
	st, err := s.Status(ctx, false)
	if err != nil {
		return nil, err //nolint:wrapcheck // described by app.Describe
	}

	sum, err := s.Summary(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // described by app.Describe
	}

	large, limit, err := s.PendingLargeFiles(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // described by app.Describe
	}

	peers, self, err := s.Peers(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck // described by app.Describe
	}

	snap := snapshot{
		target: s.Target(), now: time.Now(), report: st.Report, demoted: st.Demoted, summary: sum,
		large: large, limit: limit, peers: peers, self: self, connected: make(map[string]bool),
	}

	for _, p := range st.Report.GetPeers() {
		snap.connected[p.GetPeer().GetId()] = p.GetConnected()
	}

	return &snap, nil
}

// names maps the peers' IDs to their names.
func (s *snapshot) names() map[string]string {
	out := map[string]string{s.self: "this machine"}

	for _, p := range s.peers {
		out[p.GetId()] = nameOr(p.GetName(), shortID(p.GetId()))
	}

	return out
}

func (s *snapshot) folder(id string) *localv1.FolderStatus {
	for _, f := range s.report.GetFolders() {
		if f.GetFolderId() == id {
			return f
		}
	}

	return nil
}

func (s *snapshot) project(folderID, name string) *localv1.ProjectStatus {
	for _, p := range s.folder(folderID).GetProjects() {
		if p.GetName() == name {
			return p
		}
	}

	return nil
}

// largeIn lists the large files waiting for approval in a project.
func (s *snapshot) largeIn(folderID, project string) []*localv1.PendingLargeFile {
	var out []*localv1.PendingLargeFile

	for _, f := range s.large {
		if f.GetFolderId() == folderID && f.GetProject() == project {
			out = append(out, f)
		}
	}

	return out
}

// Refresh reloads the machine list, the sidebar and the page on screen.
// Call it off the UI goroutine.
func (u *UI) Refresh() {
	ctx, cancel := context.WithTimeout(u.ctx, callTimeout)
	defer cancel()

	targets, err := u.Backend.Targets(ctx)
	if err == nil {
		u.mu.Lock()
		u.targets = targets
		u.mu.Unlock()

		u.do(u.updateMachines)
	}

	s := u.session()

	snap, serr := loadSnapshot(ctx, s)
	if serr != nil {
		u.say(serr)

		return
	}

	var (
		current page
		overlay loader
	)

	u.doWait(func() {
		u.nav.set(snap)
		current, overlay = u.current, u.overlay
	})

	apply, verr := current.load(ctx, s, snap)
	if verr == nil {
		u.do(func() {
			// The page may have changed while it loaded.
			if u.current == current {
				apply()
				// Lay the whole page out again: Fyne lays out only the
				// containers whose objects changed, not their parents.
				u.main.Refresh()
			}
		})
	}

	if overlay != nil {
		applyOverlay, oerr := overlay.load(ctx, s, snap)
		if oerr == nil {
			u.do(applyOverlay)
		} else if verr == nil {
			verr = oerr
		}
	}

	if err == nil {
		err = verr
	}

	u.say(err)
}

// say shows an error under the page, or clears it.
func (u *UI) say(err error) {
	u.do(func() {
		u.message.SetText(app.Describe(err))
		showIf(u.messageBox, u.message.Text != "")
	})
}

// act runs an operation on the current machine off the UI goroutine,
// shows its error if it fails, and reloads the page either way.
func (u *UI) act(fn func(ctx context.Context, s *app.Session) error) {
	u.Go(func() {
		ctx, cancel := context.WithTimeout(u.ctx, callTimeout)
		defer cancel()

		err := fn(ctx, u.session())

		u.Refresh()

		if err != nil && !errors.Is(err, app.ErrNotConfirmed) {
			u.say(err)
		}
	})
}

// ruleChanged shows a toast for a change to a rule, with Undo when the
// change is found in the history. Call it off the UI goroutine.
func (u *UI) ruleChanged(ctx context.Context, s *app.Session, ruleID, msg string) {
	hist, err := s.RuleHistory(ctx, 20)
	if err != nil {
		u.toast(msg, nil)

		return
	}

	for _, c := range hist {
		if c.GetRuleId() != ruleID || !app.Undoable(c) {
			continue
		}

		id := c.GetId()

		u.toast(msg, func() {
			u.act(func(ctx context.Context, s *app.Session) error {
				_, err := s.UndoRuleChange(ctx, id)

				return err //nolint:wrapcheck // described by app.Describe
			})
		})

		return
	}

	u.toast(msg, nil)
}

// toast shows a short message at the foot of the window, with an Undo
// button when undo is set. It goes by itself after a while. Call it from
// any goroutine.
func (u *UI) toast(msg string, undo func()) {
	u.do(func() {
		u.hideToast()

		label := widget.NewLabel(msg)
		row := container.NewHBox(label)

		var pop *widget.PopUp

		if undo != nil {
			b := widget.NewButton("Undo", func() {
				u.hideToast()
				undo()
			})
			b.Importance = widget.LowImportance
			row.Add(b)
			u.toastUndo = b
		}

		pop = widget.NewPopUp(pad(0, 0, 6, 2, row), u.Window.Canvas())
		// The toast is dark in either appearance, as the design has it:
		// the pop-up and what is in it are drawn in the dark variant.
		_ = container.NewThemeOverride(pop, kit.Theme{Appearance: kit.AppearanceDark})

		size, area := pop.MinSize(), u.Window.Canvas().Size()
		pop.ShowAtPosition(fyne.NewPos((area.Width-size.Width)/2, area.Height-size.Height-24))

		u.toastPop = pop
		u.toastTimer = time.AfterFunc(toastTimeout, func() {
			u.do(func() {
				if u.toastPop == pop {
					u.hideToast()
				}
			})
		})
	})
}

func (u *UI) hideToast() {
	if u.toastTimer != nil {
		u.toastTimer.Stop()
	}

	if u.toastPop != nil {
		u.toastPop.Hide()
	}

	u.toastPop, u.toastUndo, u.toastTimer = nil, nil, nil
}

func (u *UI) updateMachines() {
	u.mu.Lock()
	targets := u.targets
	target := u.target
	u.mu.Unlock()

	options := make([]string, 0, len(targets))
	selected := ""

	for _, t := range targets {
		label := machineLabel(t)
		options = append(options, label)

		if t.Target == target {
			selected = label
		}
	}

	u.machine.SetOptions(options)

	// Set without the callback, which would reload.
	u.machine.Selected = selected
}

func machineLabel(t app.TargetInfo) string {
	if !t.Target.Remote() {
		return t.Name
	}

	label := fmt.Sprintf("%s (%s)", t.Name, shortID(string(t.Target)))
	if !t.Connected {
		label += ", offline"
	}

	return label
}

func (u *UI) selectMachine(label string) {
	u.mu.Lock()

	var t app.Target

	found := false

	for _, ti := range u.targets {
		if machineLabel(ti) == label {
			t = ti.Target
			found = true
		}
	}

	changed := found && t != u.target
	u.mu.Unlock()

	if changed {
		u.Go(func() { u.SetTarget(t) })
	}
}

// manage switches the window to a peer by its ID. Call it on the UI
// goroutine.
func (u *UI) manage(id string) {
	u.Go(func() { u.SetTarget(app.Target(id)) })
}

// dialogConfirm asks with a dialog on the window. It is called off the UI
// goroutine and waits for the click.
func (u *UI) dialogConfirm(ctx context.Context, c app.Confirmation) bool {
	answer := make(chan bool, 1)

	u.do(func() {
		d := dialog.NewConfirm(c.Title, c.Message, func(ok bool) { answer <- ok }, u.Window)

		action := c.Action
		if action == "" {
			action = "Approve"
		}

		d.SetConfirmText(action)
		d.SetDismissText("Cancel")
		d.Show()
	})

	select {
	case ok := <-answer:
		return ok
	case <-ctx.Done():
		return false
	}
}

// iconSpec is a button's line icon and its colour.
type iconSpec struct {
	name  string
	color fyne.ThemeColorName
}

// iconButton is a button with a line icon, drawn again when the theme
// changes. Call it on the UI goroutine.
func (u *UI) iconButton(icon, text string, tapped func()) *widget.Button {
	b := widget.NewButton(text, tapped)
	u.setIcon(b, icon, theme.ColorNameForeground)

	return b
}

// setIcon gives a button a line icon in a theme colour.
func (u *UI) setIcon(b *widget.Button, icon string, c fyne.ThemeColorName) {
	u.icons[b] = iconSpec{icon, c}
	b.SetIcon(themedIcon(icon, c))
}

// retheme draws the line icons again in the theme's colours.
func (u *UI) retheme() {
	for b, spec := range u.icons {
		b.SetIcon(themedIcon(spec.name, spec.color))
	}
}

// relayout lays the page out again, after a layout found that the height
// it needs changed. Until the window is built there is nothing to do: its
// first layout comes after.
func (u *UI) relayout() {
	if !u.ready.Load() {
		return
	}

	u.Go(func() { u.do(u.main.Refresh) })
}
