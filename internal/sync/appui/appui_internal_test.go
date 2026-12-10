package appui

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/hugowetterberg/ladulas/internal/sync/app"
	"github.com/hugowetterberg/ladulas/internal/sync/daemontest"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
)

func must(tb testing.TB, err error) {
	tb.Helper()

	if err != nil {
		tb.Fatal(err)
	}
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()

	deadline := time.Now().Add(20 * time.Second)

	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting until %s", what)
		}

		time.Sleep(50 * time.Millisecond)
	}
}

// desk starts a workstation and a headless peer that granted it admin.
func desk(t *testing.T) (w, h *daemontest.Instance) {
	t.Helper()

	w = daemontest.Start(t, "workstation", daemontest.WithLogLevel(slog.LevelWarn))
	h = daemontest.Start(t, "headless", daemontest.WithLogLevel(slog.LevelWarn))

	daemontest.Pair(t, w, h)

	_, err := h.Client.Admin.GrantAdmin(t.Context(), &localv1.GrantAdminRequest{Id: w.ID()})
	must(t, err)

	return w, h
}

// newUI builds the window on Fyne's test driver. The test driver runs
// fyne.Do on the calling goroutine, where the real one runs it on the UI
// goroutine; the window's updates are serialised with the test's own
// interactions, which go through onUI, instead.
func newUI(t *testing.T, socket string) (*UI, func(func())) {
	t.Helper()

	a := test.NewTempApp(t)
	u := New(t.Context(), a, app.NewBackend(socket))

	var mu sync.Mutex

	onUI := func(f func()) {
		mu.Lock()
		defer mu.Unlock()

		f()
	}

	u.do, u.doWait = onUI, onUI

	// Fyne keeps some drawing state globally: a refresh this window
	// started, and the streams its pages follow, must be over before the
	// next test draws. The streams end with the test's context.
	t.Cleanup(func() {
		u.Wait()
		u.live.Wait()
	})

	return u, onUI
}

// show shows a page and waits for it to load.
func show(u *UI, onUI func(func()), page string) {
	onUI(func() { u.Show(page) })
	u.Wait()
}

// choose picks a menu item and waits for what it started.
func choose(t *testing.T, u *UI, onUI func(func()), it *fyne.MenuItem) {
	t.Helper()

	disabled := false

	onUI(func() {
		disabled = it.Disabled
		if !disabled {
			it.Action()
		}
	})

	if disabled {
		t.Fatalf("menu item %q is disabled", it.Label)
	}

	u.Wait()
}

// undoToast taps Undo on the toast and waits for the undo.
func undoToast(t *testing.T, u *UI, onUI func(func())) {
	t.Helper()

	b := read(onUI, func() *widget.Button { return u.toastUndo })
	if b == nil {
		t.Fatal("no toast with Undo")
	}

	tap(t, u, onUI, b)
}

// tap taps a button and waits for what it started.
func tap(t *testing.T, u *UI, onUI func(func()), b *widget.Button) {
	t.Helper()

	disabled := false

	onUI(func() {
		disabled = b.Disabled()
		if !disabled {
			test.Tap(b)
		}
	})

	if disabled {
		t.Fatalf("button %q is disabled", b.Text)
	}

	u.Wait()
}

func selectLine[T any](t *testing.T, u *UI, onUI func(func()), p *picker[T], has string) {
	t.Helper()

	found := false

	onUI(func() {
		for i := range p.Len() {
			if strings.Contains(p.Line(i), has) {
				p.List.Select(i)

				found = true

				return
			}
		}
	})

	u.Wait()

	if !found {
		t.Fatalf("no line with %q", has)
	}
}

// read reads widget state on the UI goroutine.
func read[T any](onUI func(func()), f func() T) T {
	var out T

	onUI(func() { out = f() })

	return out
}

// TestWindow drives the window as a user would: approving a pairing
// request with a click, then switching to the headless peer and adding
// global rules there, undoing one from the toast and one from the
// history.
func TestWindow(t *testing.T) {
	w, h := desk(t)
	u, onUI := newUI(t, w.Config.SocketPath)

	var asked []app.Confirmation

	u.Confirm = func(_ context.Context, c app.Confirmation) bool {
		asked = append(asked, c)

		return true
	}

	message := func() string { return read(onUI, func() string { return u.message.Text }) }

	u.Refresh()

	if m := message(); m != "" {
		t.Fatalf("message: %s", m)
	}

	if s := read(onUI, u.home.Title); s != "Everything is in sync" {
		t.Errorf("home title = %q", s)
	}

	machines := read(onUI, func() []string { return u.machine.Options })
	if len(machines) != 2 || !strings.HasPrefix(machines[1], "headless (") {
		t.Fatalf("machines = %q", machines)
	}

	// A newcomer asks to pair with the workstation.
	c := daemontest.Start(t, "newcomer", daemontest.WithLogLevel(slog.LevelWarn))

	_, err := c.Client.Peers.AddPeer(t.Context(), &localv1.AddPeerRequest{
		Addresses: []string{w.PeerAddr()}, Id: w.ID(),
	})
	must(t, err)

	peers := u.settings.peers

	show(u, onUI, PageDevices)
	selectLine(t, u, onUI, peers.list, "waiting for approval here")

	if read(onUI, func() bool { return peers.grantAdmin.Disabled() || !peers.grant.Disabled() }) {
		t.Error("granting admin is not offered as it should be on this machine")
	}

	tap(t, u, onUI, peers.accept)

	if len(asked) != 1 || !strings.Contains(asked[0].Message, c.ID()) {
		t.Fatalf("asked %+v", asked)
	}

	res, err := w.Client.Peers.ListPeers(t.Context(), &localv1.ListPeersRequest{})
	must(t, err)

	for _, p := range res.GetPeers() {
		if p.GetId() == c.ID() && p.GetState() != localv1.PeerState_PEER_STATE_PAIRED {
			t.Errorf("newcomer is %v after accepting", p.GetState())
		}
	}

	// Now the headless peer. Its label is read again rather than taken
	// from machines: the label says ", offline" while the sync stream
	// with the peer is down, so the one read earlier may no longer be
	// offered. Wait until it shows as connected, then pick it.
	headless := ""

	for deadline := time.Now().Add(10 * time.Second); headless == ""; {
		u.Refresh()

		headless = read(onUI, func() string {
			for _, o := range u.machine.Options {
				if strings.HasPrefix(o, "headless (") && !strings.HasSuffix(o, ", offline") {
					return o
				}
			}

			return ""
		})

		if headless == "" {
			if time.Now().After(deadline) {
				t.Fatalf("headless never shows as connected: %q",
					read(onUI, func() []string { return u.machine.Options }))
			}

			time.Sleep(50 * time.Millisecond)
		}
	}

	onUI(func() { u.machine.SetSelected(headless) })
	u.Wait()

	if u.Target() != app.Target(h.ID()) {
		t.Fatalf("target = %s", u.Target())
	}

	show(u, onUI, PageDevices)

	if !read(onUI, peers.grantAdmin.Disabled) {
		t.Error("granting admin is offered on a peer")
	}

	// A global rule on the headless peer, undone from the toast.
	rules := u.settings.rules
	headlessRules := func() []*localv1.Rule {
		res, err := h.Client.Rules.ListRules(t.Context(), &localv1.ListRulesRequest{})
		must(t, err)

		return res.GetRules()
	}

	show(u, onUI, PageGlobalRules)

	onUI(func() {
		rules.kind.SetSelected(kindIgnore)
		test.Type(rules.pattern, "*.bak")
	})

	tap(t, u, onUI, rules.add)

	if r := headlessRules(); len(r) != 1 || r[0].GetPattern() != "*.bak" {
		t.Fatalf("headless rules = %v (%s)", r, message())
	}

	if p := read(onUI, rules.Patterns); len(p) != 1 || p[0] != "*.bak" {
		t.Errorf("global rules listed = %q", p)
	}

	undoToast(t, u, onUI)

	if r := headlessRules(); len(r) != 0 {
		t.Errorf("headless rules after undo = %v", r)
	}

	// Another, undone from the history.
	onUI(func() { test.Type(rules.pattern, "*.tmp") })
	tap(t, u, onUI, rules.add)

	history := u.settings.history

	show(u, onUI, PageHistory)

	lines := read(onUI, history.Lines)
	if len(lines) != 3 || !strings.Contains(lines[0], `you: added ignore "*.tmp" everywhere`) {
		t.Fatalf("history = %q", lines)
	}

	tap(t, u, onUI, read(onUI, func() *widget.Button { return history.undo[0] }))

	if r := headlessRules(); len(r) != 0 {
		t.Errorf("headless rules after undoing from the history = %v", r)
	}

	if n := len(read(onUI, history.Lines)); n != 4 {
		t.Errorf("history has %d lines", n)
	}

	// Every other page loads from the headless peer.
	for _, page := range []string{PageConflicts, PageFolders, PageTrash, PageDiagnostics, PageHome} {
		show(u, onUI, page)

		if m := message(); m != "" {
			t.Errorf("%s: %s", page, m)
		}
	}

	if s := read(onUI, func() string { return u.home.subtitle.Text }); !strings.HasPrefix(s, "headless") {
		t.Errorf("headless subtitle = %q", s)
	}
}

// TestDaemonDown: the window says the daemon is not running.
func TestDaemonDown(t *testing.T) {
	u, onUI := newUI(t, t.TempDir()+"/none.sock")

	u.Refresh()

	if m := read(onUI, func() string { return u.message.Text }); !strings.Contains(m, "not running") {
		t.Errorf("message = %q", m)
	}
}

// TestDialogConfirm: the confirmation is a dialog, and only a click
// approves.
func TestDialogConfirm(t *testing.T) {
	u, onUI := newUI(t, t.TempDir()+"/none.sock")

	onUI(func() {
		u.Window.Resize(fyne.NewSize(800, 600))
		u.Window.Show()
	})

	for _, click := range []string{"Approve", "Cancel"} {
		answer := make(chan bool, 1)

		go func() {
			answer <- u.Confirm(t.Context(), app.Confirmation{Title: "Approve peer", Message: "fingerprint ABC"})
		}()

		var b *widget.Button

		eventually(t, "the dialog shows", func() bool {
			var found bool

			onUI(func() {
				top := u.Window.Canvas().Overlays().Top()
				if top != nil {
					b = findButtonIn(top, click)
					found = b != nil
				}
			})

			return found
		})

		onUI(func() { test.Tap(b) })

		if got := <-answer; got != (click == "Approve") {
			t.Errorf("%s answered %v", click, got)
		}
	}

	// The agreeing button says what it does, when the confirmation names
	// it.
	answer := make(chan bool, 1)

	go func() {
		answer <- u.Confirm(t.Context(), app.Confirmation{
			Title: "Opt out of proj", Message: "moved to the trash", Action: "Opt out",
		})
	}()

	var b *widget.Button

	eventually(t, "the opt-out dialog shows", func() bool {
		onUI(func() {
			if top := u.Window.Canvas().Overlays().Top(); top != nil {
				b = findButtonIn(top, "Opt out")
			}
		})

		return b != nil
	})

	onUI(func() { test.Tap(b) })

	if !<-answer {
		t.Error("Opt out did not agree")
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	if u.Confirm(ctx, app.Confirmation{}) {
		t.Error("a cancelled confirmation approved")
	}
}

// fakeDesk records what is put in the tray.
type fakeDesk struct {
	mu   sync.Mutex
	menu *fyne.Menu
	icon fyne.Resource
}

func (d *fakeDesk) SetSystemTrayMenu(m *fyne.Menu) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.menu = m
}

func (d *fakeDesk) SetSystemTrayIcon(r fyne.Resource) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.icon = r
}

func (d *fakeDesk) SetSystemTrayWindow(fyne.Window) {}

func (d *fakeDesk) title() (string, string) {
	d.mu.Lock()
	defer d.mu.Unlock()

	return d.menu.Items[0].Label, d.icon.Name()
}

// TestTray: the tray's icon and menu follow the daemon, and the menu
// opens the window on the right page.
func TestTray(t *testing.T) {
	_ = test.NewTempApp(t)
	w, _ := desk(t)

	var d fakeDesk

	opened := make(chan string, 10)
	b := app.NewBackend(w.Config.SocketPath)

	StartTray(t.Context(), &d, app.NewMonitor(b, 100*time.Millisecond),
		func(tab string) { opened <- tab }, nil)

	eventually(t, "the tray shows synced", func() bool {
		title, icon := d.title()

		return title == "psync: synced" && icon == "psync-synced.svg"
	})

	c := daemontest.Start(t, "newcomer", daemontest.WithLogLevel(slog.LevelWarn))
	_, err := c.Client.Peers.AddPeer(t.Context(), &localv1.AddPeerRequest{
		Addresses: []string{w.PeerAddr()}, Id: w.ID(),
	})
	must(t, err)

	var request *fyne.MenuItem

	eventually(t, "the tray lists the pairing request", func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()

		for _, it := range d.menu.Items {
			if it.Label == "1 pairing request" {
				request = it
			}
		}

		return request != nil
	})

	request.Action()

	if tab := <-opened; tab != PageDevices {
		t.Errorf("opened %q", tab)
	}

	must(t, w.Stop())

	eventually(t, "the tray shows the daemon down", func() bool {
		title, icon := d.title()

		return title == "psync: daemon not running" && icon == "psync-offline.svg"
	})
}

// TestTrayMenuTabs: each line of the tray menu opens the page that deals
// with it.
func TestTrayMenuTabs(t *testing.T) {
	tray := app.TrayOf(&localv1.GetSyncSummaryResponse{
		Conflicts: 1, PendingPeers: 1, PendingLargeFiles: 1, SyncingProjects: 2, UnpreparedFolders: 1,
		FirstScanFolders: 1,
	}, nil)

	var opened string

	menu := TrayMenu(tray, func(tab string) { opened = tab })

	want := map[string]string{
		"1 conflict":                        PageConflicts,
		"1 pairing request":                 PageDevices,
		"1 large file waiting for approval": PageHome,
		"2 projects syncing":                PageHome,
		"1 parent folder missing":           PageHome,
		"1 parent folder in its first scan": PageHome,
	}

	for _, it := range menu.Items {
		tab, ok := want[it.Label]
		if !ok {
			continue
		}

		delete(want, it.Label)
		it.Action()

		if opened != tab {
			t.Errorf("%q opens %q, want %q", it.Label, opened, tab)
		}
	}

	if len(want) != 0 {
		t.Errorf("missing lines %v in %v", want, tray.Lines())
	}
}

func TestTrayIcons(t *testing.T) {
	seen := map[string]bool{}

	for _, s := range []app.TrayState{app.TrayOffline, app.TraySynced, app.TraySyncing, app.TrayConflicts} {
		r := TrayIcon(s)
		if seen[string(r.Content())] || !strings.HasPrefix(string(r.Content()), "<svg") {
			t.Errorf("icon for %v", s)
		}

		seen[string(r.Content())] = true
	}
}

// findButtonIn looks for a button through containers and widgets'
// renderers.
func findButtonIn(o fyne.CanvasObject, text string) *widget.Button {
	if b, ok := o.(*widget.Button); ok && b.Text == text {
		return b
	}

	var children []fyne.CanvasObject

	switch c := o.(type) {
	case *fyne.Container:
		children = c.Objects
	case *container.Split:
		children = []fyne.CanvasObject{c.Leading, c.Trailing}
	case fyne.Widget:
		children = test.WidgetRenderer(c).Objects()
	}

	for _, ch := range children {
		if b := findButtonIn(ch, text); b != nil {
			return b
		}
	}

	return nil
}

// TestFolderViews drives the folder settings and the project page:
// adding a folder on the workstation, a refusal shown in the window,
// joining it on the headless peer through remote admin, and the peer's
// project with the workstation's state, a project rule undone from the
// toast, and opting out after a confirmation and back in.
func TestFolderViews(t *testing.T) {
	w, h := desk(t)
	u, onUI := newUI(t, w.Config.SocketPath)

	var asked []app.Confirmation

	answer := false
	u.Confirm = func(_ context.Context, c app.Confirmation) bool {
		asked = append(asked, c)

		return answer
	}

	message := func() string { return read(onUI, func() string { return u.message.Text }) }

	folders := u.settings.folders

	u.Refresh()
	show(u, onUI, PageFolders)

	if read(onUI, folders.addChoose.Disabled) {
		t.Error("the folder dialog is not offered on this machine")
	}

	// A refusal from the daemon is shown.
	st := filepath.Join(t.TempDir(), "syncthing")
	must(t, os.MkdirAll(filepath.Join(st, ".stfolder"), 0o755))

	onUI(func() { folders.addPath.SetText(st) })
	tap(t, u, onUI, folders.add)

	if m := message(); !strings.Contains(m, "syncthing still manages the folder") {
		t.Errorf("message after adding a Syncthing folder = %q", m)
	}

	// Adding a folder with a project in it.
	root := filepath.Join(t.TempDir(), "work")
	must(t, os.MkdirAll(filepath.Join(root, "proj"), 0o755))
	must(t, os.WriteFile(filepath.Join(root, "proj", "a.txt"), []byte("a"), 0o644))

	onUI(func() { folders.addPath.SetText(root) })
	tap(t, u, onUI, folders.add)

	if m := message(); m != "" {
		t.Fatalf("message after adding: %s", m)
	}

	listed, err := w.Client.Folders.ListFolders(t.Context(), &localv1.ListFoldersRequest{})
	must(t, err)

	if len(listed.GetFolders()) != 1 {
		t.Fatalf("workstation folders = %v", listed.GetFolders())
	}

	id := listed.GetFolders()[0].GetFolderId()

	if r := read(onUI, func() string { return folders.result.Text }); !strings.Contains(r, id) {
		t.Errorf("result = %q", r)
	}

	if n := read(onUI, folders.Len); n != 1 {
		t.Errorf("%d folders listed", n)
	}

	// The sidebar lists the folder and its project.
	if keys := read(onUI, func() []string { return u.nav.children(folderKey(id)) }); len(keys) != 1 ||
		keys[0] != projectKey(id, "proj") {
		t.Errorf("sidebar projects = %q", keys)
	}

	// On the headless peer, the workstation's folder is offered for
	// joining, and the path is typed.
	headless := selectable(t, u, onUI, "headless (")

	onUI(func() { u.machine.SetSelected(headless) })
	u.Wait()

	if u.Target() != app.Target(h.ID()) {
		t.Fatalf("target = %s", u.Target())
	}

	show(u, onUI, PageFolders)

	if !read(onUI, folders.addChoose.Disabled) || !read(onUI, folders.joinChoose.Disabled) {
		t.Error("the folder dialog is offered on a peer")
	}

	tap(t, u, onUI, folders.lookup)

	var line string

	onUI(func() {
		for _, o := range folders.shared.Options {
			if strings.HasPrefix(o, id+" — "+root+" on This machine") {
				line = o
			}
		}
	})

	if line == "" {
		t.Fatalf("shared folders = %q", read(onUI, func() []string { return folders.shared.Options }))
	}

	onUI(func() { folders.shared.SetSelected(line) })

	if got := read(onUI, func() string { return folders.joinID.Text }); got != id {
		t.Fatalf("join ID = %q", got)
	}

	there := filepath.Join(t.TempDir(), "there")

	onUI(func() { folders.joinPath.SetText(there) })
	tap(t, u, onUI, folders.join)

	if m := message(); m != "" {
		t.Fatalf("message after joining: %s", m)
	}

	listed, err = h.Client.Folders.ListFolders(t.Context(), &localv1.ListFoldersRequest{})
	must(t, err)

	if len(listed.GetFolders()) != 1 || listed.GetFolders()[0].GetFolderId() != id {
		t.Fatalf("headless folders = %v", listed.GetFolders())
	}

	// The headless peer's project, with the workstation's state.
	p := u.project

	onUI(func() { u.ShowProject(id, "proj", false) })
	u.Wait()

	eventually(t, "the project is in sync with the workstation", func() bool {
		u.Refresh()

		return read(onUI, func() bool {
			lines := p.PeerLines()

			return len(lines) == 1 && lines[0] == "workstation (in sync)" &&
				p.folderLink.Text == filepath.Base(there)
		})
	})

	// A project rule, undone from the toast.
	onUI(func() { u.ShowProject(id, "proj", true) })
	u.Wait()

	onUI(func() { test.Type(p.rules.pattern, "*.log") })
	tap(t, u, onUI, p.rules.add)

	res, err := h.Client.Rules.ListRules(t.Context(), &localv1.ListRulesRequest{})
	must(t, err)

	if r := res.GetRules(); len(r) != 1 || r[0].GetProject() != "proj" ||
		r[0].GetTier() != localv1.RuleTier_RULE_TIER_PROJECT {
		t.Fatalf("headless rules = %v (%s)", r, message())
	}

	if got := read(onUI, p.rules.Patterns); len(got) != 1 || got[0] != "*.log" {
		t.Errorf("project rules listed = %q", got)
	}

	undoToast(t, u, onUI)

	if got := read(onUI, p.rules.Patterns); len(got) != 0 {
		t.Errorf("project rules listed after undo = %q", got)
	}

	if read(onUI, func() bool { return p.optOut.Disabled }) || !read(onUI, func() bool { return p.optIn.Disabled }) {
		t.Fatal("opting out is not offered for a synced project")
	}

	// Declined: nothing moves.
	choose(t, u, onUI, p.optOut)

	if len(asked) != 1 || !strings.Contains(asked[0].Message, "trash") || asked[0].Action != "Opt out" {
		t.Fatalf("asked %+v", asked)
	}

	if _, err := os.Stat(filepath.Join(there, "proj", "a.txt")); err != nil {
		t.Fatalf("declining moved the project: %v", err)
	}

	answer = true

	choose(t, u, onUI, p.optOut)

	if _, err := os.Stat(filepath.Join(there, "proj")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the project is still there after opting out: %v", err)
	}

	if s := read(onUI, p.State); s != "opted out" {
		t.Errorf("state after opting out = %q (%s)", s, message())
	}

	choose(t, u, onUI, p.optIn)

	if _, err := os.Stat(filepath.Join(there, "proj", "a.txt")); err != nil {
		t.Errorf("not restored after opting in: %v", err)
	}

	if s := read(onUI, p.State); s == "opted out" {
		t.Error("still opted out after opting in")
	}
}

// selectable waits until the machine selector offers a connected
// machine whose label starts with prefix, and returns its label.
func selectable(t *testing.T, u *UI, onUI func(func()), prefix string) string {
	t.Helper()

	label := ""

	eventually(t, "the selector offers "+prefix, func() bool {
		u.Refresh()

		label = read(onUI, func() string {
			for _, o := range u.machine.Options {
				if strings.HasPrefix(o, prefix) && !strings.HasSuffix(o, ", offline") {
					return o
				}
			}

			return ""
		})

		return label != ""
	})

	return label
}

// TestAppearance: the appearance is chosen in Settings, kept in the
// preferences, and redraws the app in it.
func TestAppearance(t *testing.T) {
	u, onUI := newUI(t, t.TempDir()+"/none.sock")
	look := u.settings.look

	show(u, onUI, PageAppearance)

	if s := read(onUI, func() string { return look.choice.Selected }); s != "Automatic" {
		t.Fatalf("appearance at first = %q", s)
	}

	onUI(func() { look.choice.SetSelected("Dark") })

	if ap := savedAppearance(u.App); ap != AppearanceDark {
		t.Errorf("saved appearance = %q", ap)
	}

	th, ok := u.App.Settings().Theme().(Theme)
	if !ok || th.Appearance != AppearanceDark {
		t.Fatalf("theme = %#v", u.App.Settings().Theme())
	}

	dark := th.Color(theme.ColorNameBackground, theme.VariantLight)
	light := Theme{Appearance: AppearanceLight}.Color(theme.ColorNameBackground, theme.VariantDark)

	if dark == light {
		t.Error("dark and light draw the same background")
	}
}

// TestSidebarResizes: no page is so wide that the sidebar's divider
// cannot move in a window of an ordinary size.
func TestSidebarResizes(t *testing.T) {
	u, onUI := newUI(t, t.TempDir()+"/none.sock")

	onUI(func() {
		u.Window.Resize(fyne.NewSize(1000, 700))
		u.Window.Show()
	})

	for _, page := range []string{PageHome, PageDevices, PageFolders, PageHistory, PageAppearance} {
		show(u, onUI, page)

		room := read(onUI, func() float32 {
			return 1000 - sidebarMin - u.split.trailing.MinSize().Width
		})

		if room < 400 {
			t.Errorf("%s: the divider has %v to move in", page, room)
		}
	}
}

// TestFitRow: a row that runs short of room gives up its quiet details
// before its name is cut short, keeps its buttons, and never overlaps.
func TestFitRow(t *testing.T) {
	_ = test.NewTempApp(t)

	name := bold("media-transcoder")
	folder := muted("Projects")
	note := muted("3 large files waiting · 1.6 GiB")
	review := widget.NewButton("Review", nil)
	r := row([]fyne.CanvasObject{dot(colorWarn), name, folder}, note, review)

	for _, width := range []float32{700, 420, 300, 200} {
		r.Resize(fyne.NewSize(width, 40))

		var shown []fyne.CanvasObject

		for _, o := range []fyne.CanvasObject{name, folder, note, review} {
			if o.Visible() {
				shown = append(shown, o)
			}
		}

		for i, a := range shown {
			if a.Position().X+a.Size().Width > width+0.5 {
				t.Errorf("%v: %T runs past the row", width, a)
			}

			for _, b := range shown[i+1:] {
				if a.Position().X < b.Position().X+b.Size().Width && b.Position().X < a.Position().X+a.Size().Width {
					t.Errorf("%v: %T and %T overlap", width, a, b)
				}
			}
		}

		if !review.Visible() || !name.Visible() {
			t.Errorf("%v: the name or the button went", width)
		}

		if width == 700 && (!folder.Visible() || !note.Visible()) {
			t.Error("700: something went though there is room")
		}

		if folder.Visible() && !note.Visible() {
			t.Errorf("%v: the state went before the folder", width)
		}
	}

	if folder.Visible() {
		t.Error("200: the folder is still shown")
	}
}

// TestAdaptiveStacks: Home's cards sit side by side on a wide page and
// stack on a narrow one.
func TestAdaptiveStacks(t *testing.T) {
	_ = test.NewTempApp(t)

	a, b := widget.NewLabel("Active projects"), widget.NewLabel("Devices")
	c := newAdaptive(true, 24, 340, a, b)

	c.Resize(fyne.NewSize(1000, 100))

	if a.Position().Y != b.Position().Y || b.Position().X <= a.Position().X {
		t.Errorf("wide: %v and %v are not side by side", a.Position(), b.Position())
	}

	c.Resize(fyne.NewSize(500, 100))

	if b.Position().Y <= a.Position().Y || b.Position().X != 0 {
		t.Errorf("narrow: %v and %v are not stacked", a.Position(), b.Position())
	}
}

func TestDuration(t *testing.T) {
	for ms, want := range map[int64]string{
		0: "0 ms", 350: "350 ms", 999: "999 ms", 1000: "1.0 s", 1450: "1.4 s", 9949: "9.9 s",
		9950: "10 s", 42_400: "42 s", 59_499: "59 s", 59_500: "1 min", 65_000: "1 min 5 s",
		3_600_000: "1 h 0 min", 5_430_000: "1 h 30 min",
	} {
		if got := duration(ms); got != want {
			t.Errorf("duration(%d) = %q, want %q", ms, got, want)
		}
	}
}

func TestAxisBytes(t *testing.T) {
	for v, want := range map[float64]string{
		1: "1 B", 32: "32 B", 1024: "1 KiB", 32 << 10: "32 KiB", 1 << 20: "1 MiB",
		32 << 20: "32 MiB", 1 << 30: "1 GiB", 1 << 40: "1 TiB",
	} {
		if got := axisBytes(v); got != want {
			t.Errorf("axisBytes(%v) = %q, want %q", v, got, want)
		}
	}
}

// TestActivityPanel: Home follows what file sync moves, live, and a bar
// lists the files that moved in its interval.
func TestActivityPanel(t *testing.T) {
	w, h := desk(t)

	root := filepath.Join(t.TempDir(), "work")
	must(t, os.MkdirAll(filepath.Join(root, "proj"), 0o755))
	must(t, os.MkdirAll(filepath.Join(root, "docs"), 0o755))

	f, err := w.Client.Folders.AddFolder(t.Context(), &localv1.AddFolderRequest{Path: root})
	must(t, err)

	_, err = h.Client.Folders.JoinFolder(t.Context(), &localv1.JoinFolderRequest{
		FolderId: f.GetFolder().GetFolderId(), Path: filepath.Join(t.TempDir(), "there"),
	})
	must(t, err)

	u, onUI := newUI(t, w.Config.SocketPath)
	p := u.home.activity

	onUI(func() { u.showPage(u.home, keyHome, true) })
	u.Wait()

	must(t, os.WriteFile(filepath.Join(root, "proj", "data.bin"), make([]byte, 50_000), 0o644))

	// The stream brings it in as it is recorded, without a refresh.
	eventually(t, "the panel shows what moved", func() bool {
		return strings.Contains(read(onUI, func() string { return p.info.Text }), "in 1 file")
	})

	if s := read(onUI, func() string { return p.info.Text }); !strings.HasPrefix(s, "Last hour: 48.8 KiB") {
		t.Errorf("info = %q", s)
	}

	last := read(onUI, func() int { return len(p.data.GetIntervals()) - 1 })

	onUI(func() { p.open(last) })
	u.Wait()

	listed := read(onUI, func() []*localv1.Transfer { return p.listed })
	if len(listed) != 1 || listed[0].GetPath() != "data.bin" || !listed[0].GetSent() || listed[0].GetBytes() != 50_000 {
		t.Errorf("listed %v", listed)
	}

	// Picking a project in the legend shows only it.
	must(t, os.WriteFile(filepath.Join(root, "docs", "notes.txt"), make([]byte, 10_000), 0o644))

	eventually(t, "the panel shows both projects", func() bool {
		return strings.Contains(read(onUI, func() string { return p.info.Text }), "in 2 files")
	})

	onUI(func() { p.pick(f.GetFolder().GetFolderId() + "/docs") })

	if s := read(onUI, func() string { return p.info.Text }); s != "Last hour: 9.8 KiB in 1 file" {
		t.Errorf("info with docs picked = %q", s)
	}

	onUI(func() { p.pick(f.GetFolder().GetFolderId() + "/docs") })

	if s := read(onUI, func() string { return p.info.Text }); !strings.Contains(s, "in 2 files") {
		t.Errorf("info with nothing picked = %q", s)
	}

	// Leaving Home stops following.
	onUI(func() { u.Show(PageDevices) })
	u.Wait()

	if read(onUI, func() bool { return p.cancel != nil }) {
		t.Error("the panel still follows the activity off Home")
	}
}

// TestReconcileTileEmpty: with nothing to time, the tile says so in place
// of the number, inside its box.
func TestReconcileTileEmpty(t *testing.T) {
	_ = test.NewTempApp(t)

	minutes := make([]int64, 60)
	for i := range minutes {
		minutes[i] = -1
	}

	tile := newReconcileTile()
	tile.set(&localv1.ReconcileTime{MinuteMs: minutes}, localv1.ActivityDirection_ACTIVITY_DIRECTION_INCOMING)
	tile.Resize(fyne.NewSize(200, 72))

	if s := tile.Text(); s != "No changes from peers this hour" {
		t.Fatalf("text = %q", s)
	}

	r := test.WidgetRenderer(tile).(*tileRenderer)
	if !r.empty.Visible() || r.value.Visible() {
		t.Fatal("the words do not replace the number")
	}

	// The label's own padding is empty room round its text.
	e, pad := r.empty, theme.InnerPadding()
	if e.Position().X+e.Size().Width-pad > 200 || e.Position().Y+e.MinSize().Height-pad > 72 {
		t.Errorf("the words run out of the tile: at %v, %v, needing %v", e.Position(), e.Size(), e.MinSize())
	}
}

// TestErrorLineTakesNoRoom: the error line under the page is there only
// while there is an error, and leaves no blank bar otherwise.
func TestErrorLineTakesNoRoom(t *testing.T) {
	u, onUI := newUI(t, t.TempDir()+"/none.sock")

	if read(onUI, u.messageBox.Visible) {
		t.Error("the error line shows with no error")
	}

	u.Refresh()

	message := read(onUI, func() string { return u.message.Text })
	if !read(onUI, u.messageBox.Visible) || !strings.Contains(message, "not running") {
		t.Error("the error line does not show the error")
	}

	u.say(nil)

	if read(onUI, u.messageBox.Visible) {
		t.Error("the error line stays after the error is gone")
	}
}
