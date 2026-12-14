package appui

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/hugowetterberg/ladulas/internal/sync/app"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
)

// homePage answers whether everything is in sync, and lists only what
// needs a person: conflicts, pairing requests, large files waiting,
// missing folders and peers that need an upgrade. It also shows the
// active projects and the devices, and links to what Settings holds. It is
// the page Ladulås's sidebar calls Sync.
type homePage struct {
	u   *UI
	obj fyne.CanvasObject

	icon     *iconView
	iconBg   *surface
	title    *widget.Label
	subtitle *widget.Label

	attention *fyne.Container
	activity  *activityPanel
	active    *fyne.Container
	devices   *fyne.Container
	links     *fyne.Container
}

// settingsLink is how Home names a tab of Settings.
func settingsLink(page string) string {
	if page == PageFolders {
		return "Parent folders"
	}

	return page
}

func newHomePage(u *UI) *homePage {
	h := homePage{
		u: u, icon: newIconView("check", theme.ColorNameSuccess, 24), title: heading(""), subtitle: muted(""),
		iconBg:    newSurface(colorNameGoodTint, "", 24),
		attention: container.NewVBox(), active: container.NewStack(), devices: container.NewStack(),
	}

	h.subtitle.Wrapping = fyne.TextWrapWord

	h.activity = newActivityPanel(u, "Sync activity")

	badge := container.NewGridWrap(fyne.NewSquareSize(48), container.NewStack(h.iconBg, h.icon))
	// The time to reconcile at the top right, level with the title; under
	// it when the page is narrow.
	title := container.NewBorder(nil, nil, container.NewCenter(badge), nil,
		container.NewVBox(spacer(), titleBlock(h.title, h.subtitle), spacer()))
	header := newAdaptive(false, 16, 0, title, h.activity.tile)

	// What Settings holds, each a tab of it: the pages have no sidebar of
	// their own to list them in.
	links := container.NewHBox()
	for _, page := range []string{PageFolders, PageGlobalRules, PageTrash, PageHistory, PageDiagnostics} {
		links.Add(hyperlink(settingsLink(page), func() { u.Show(page) }))
	}

	h.links = links

	h.obj = container.NewVScroll(pad(28, 28, 36, 36, container.NewVBox(
		header,
		links,
		gap(12),
		h.attention,
		h.activity.obj,
		gap(12),
		newAdaptive(true, 24, 340, h.active, h.devices),
	)))

	return &h
}

func (h *homePage) content() fyne.CanvasObject {
	return h.obj
}

func (h *homePage) load(_ context.Context, _ *app.Session, snap *snapshot) (func(), error) {
	return func() { h.set(snap) }, nil
}

// Title is the page's title, for tests.
func (h *homePage) Title() string {
	return h.title.Text
}

// set shows a snapshot, which has all Home needs.
func (h *homePage) set(snap *snapshot) {
	title, icon, c, tint := homeTitle(snap.summary)
	h.title.SetText(title)
	h.icon.set(icon, c)
	h.iconBg.fill = tint
	h.iconBg.Refresh()
	h.subtitle.SetText(homeSubtitle(snap))

	h.attention.Objects = nil
	if rows := h.attentionRows(snap); len(rows) > 0 {
		h.attention.Objects = []fyne.CanvasObject{section("Needs your attention", "", rows...), gap(12)}
	}

	h.attention.Refresh()

	h.active.Objects = []fyne.CanvasObject{section("Active projects", "", h.activeRows(snap)...)}
	h.active.Refresh()

	h.devices.Objects = []fyne.CanvasObject{section("Devices", "", h.deviceRows(snap)...)}
	h.devices.Refresh()
}

func homeTitle(s *localv1.GetSyncSummaryResponse) (title, icon string, c, tint fyne.ThemeColorName) {
	switch {
	case s.GetConflicts() > 0:
		return plural(int(s.GetConflicts()), "conflict needs you", "conflicts need you"), "alert",
			theme.ColorNameError, colorNameBadge
	case s.GetSyncingProjects() > 0:
		return "Syncing " + plural(int(s.GetSyncingProjects()), "project", "projects"), iconSync,
			theme.ColorNamePrimary, colorNameTint
	case s.GetFirstScanFolders() > 0:
		return "First scan of " + plural(int(s.GetFirstScanFolders()), "folder", "folders"), iconSync,
			theme.ColorNamePrimary, colorNameTint
	}

	return "Everything is in sync", "check", theme.ColorNameSuccess, colorNameGoodTint
}

// homeSubtitle names the machine and says how each paired peer is.
func homeSubtitle(snap *snapshot) string {
	parts := []string{snap.report.GetName()}

	for _, p := range snap.peers {
		if p.GetState() != localv1.PeerState_PEER_STATE_PAIRED {
			continue
		}

		parts = append(parts, nameOr(p.GetName(), shortID(p.GetId()))+" "+onlineState(snap, p))
	}

	if len(parts) == 1 {
		parts = append(parts, "no devices paired yet")
	}

	return strings.Join(parts, " · ")
}

// onlineState says whether a paired peer is online, or since when it is
// not.
func onlineState(snap *snapshot, p *localv1.Peer) string {
	if snap.connected[p.GetId()] {
		return "online"
	}

	if p.GetLastSeen() == nil {
		return "offline"
	}

	return "offline since " + clock(p.GetLastSeen().AsTime(), snap.now)
}

func (h *homePage) attentionRows(snap *snapshot) []fyne.CanvasObject {
	var rows []fyne.CanvasObject

	if n := snap.summary.GetConflicts(); n > 0 {
		rows = append(rows, row(
			[]fyne.CanvasObject{dot(colorBad), bold(plural(int(n), "conflict", "conflicts"))},
			muted("two machines changed the same file"),
			secondary(widget.NewButton("Resolve", func() { h.u.Show(PageConflicts) }))))
	}

	for _, p := range snap.peers {
		if p.GetState() != localv1.PeerState_PEER_STATE_PENDING {
			continue
		}

		rows = append(rows, row(
			[]fyne.CanvasObject{dot(colorAccent), bold(nameOr(p.GetName(), shortID(p.GetId())))},
			append([]fyne.CanvasObject{muted("asks to pair with this machine")},
				h.machineButton(snap, "Review", p.GetId())...)...))
	}

	for _, p := range snap.peers {
		if !p.GetNeedsUpgrade() {
			continue
		}

		rows = append(rows, row(
			[]fyne.CanvasObject{dot(colorWarn), bold(nameOr(p.GetName(), shortID(p.GetId())))},
			append([]fyne.CanvasObject{muted("needs an upgrade to sync with this machine")},
				h.machineButton(snap, "Show", p.GetId())...)...))
	}

	for _, f := range snap.report.GetFolders() {
		if f.GetPrepared() {
			continue
		}

		id := f.GetFolderId()

		rows = append(rows, row(
			[]fyne.CanvasObject{dot(colorIdle), bold(folderName(f.GetPath()))},
			muted("is missing; is its disk mounted?"),
			secondary(widget.NewButton("Show", func() { h.u.ShowFolder(id) }))))
	}

	rows = append(rows, h.inviteRows(snap)...)

	return append(rows, h.largeRows(snap)...)
}

// largeRows lists the projects with large files waiting, biggest total
// first.
func (h *homePage) largeRows(snap *snapshot) []fyne.CanvasObject {
	type group struct {
		folderID, project string
		n                 int
		bytes             int64
	}

	var groups []*group

	for _, f := range snap.large {
		i := slices.IndexFunc(groups, func(g *group) bool {
			return g.folderID == f.GetFolderId() && g.project == f.GetProject()
		})
		if i < 0 {
			groups = append(groups, &group{folderID: f.GetFolderId(), project: f.GetProject()})
			i = len(groups) - 1
		}

		groups[i].n++
		groups[i].bytes += f.GetSize()
	}

	slices.SortFunc(groups, func(a, b *group) int {
		return cmp.Compare(b.bytes, a.bytes)
	})

	rows := make([]fyne.CanvasObject, 0, len(groups))

	for _, g := range groups {
		rows = append(rows, row(
			[]fyne.CanvasObject{
				dot(colorWarn), bold(app.ProjectLabel(g.project)),
				muted(folderName(snap.folder(g.folderID).GetPath())),
			},
			muted(fmt.Sprintf("%s waiting · %s", plural(g.n, "large file", "large files"), size(g.bytes))),
			secondary(widget.NewButton("Review", func() { h.u.ShowProject(g.folderID, g.project, true) }))))
	}

	return rows
}

func (h *homePage) activeRows(snap *snapshot) []fyne.CanvasObject {
	type active struct {
		folder *localv1.FolderStatus
		p      *localv1.ProjectStatus
	}

	var list []active

	for _, f := range snap.report.GetFolders() {
		for _, p := range f.GetProjects() {
			if p.GetState() == localv1.ProjectState_PROJECT_STATE_ACTIVE {
				list = append(list, active{f, p})
			}
		}
	}

	if len(list) == 0 {
		return []fyne.CanvasObject{muted("Nothing changed recently. Resting projects are scanned now and then.")}
	}

	slices.SortFunc(list, func(a, b active) int {
		return b.p.GetLastActivity().AsTime().Compare(a.p.GetLastActivity().AsTime())
	})

	rows := make([]fyne.CanvasObject, 0, len(list))

	for _, a := range list[:min(len(list), 8)] {
		folderID, name := a.folder.GetFolderId(), a.p.GetName()

		rows = append(rows, row(
			[]fyne.CanvasObject{
				ringDot(projectDot(snap, a.folder, a.p)),
				newTapLabel(app.ProjectLabel(name), fyne.TextStyle{Bold: true},
					func() { h.u.ShowProject(folderID, name, false) }),
				muted(folderName(a.folder.GetPath())),
			},
			muted("changed "+clock(a.p.GetLastActivity().AsTime(), snap.now))))
	}

	return rows
}

func (h *homePage) deviceRows(snap *snapshot) []fyne.CanvasObject {
	var rows []fyne.CanvasObject

	for _, p := range snap.peers {
		if p.GetState() != localv1.PeerState_PEER_STATE_PAIRED {
			continue
		}

		c := colorIdle
		if snap.connected[p.GetId()] {
			c = colorGood
		}

		id := p.GetId()
		name := nameOr(p.GetName(), shortID(id))

		var label fyne.CanvasObject = bold(name)
		if !snap.target.Remote() {
			label = newTapLabel(name, fyne.TextStyle{Bold: true}, func() { h.u.openMachine(id) })
		}

		rows = append(rows, row([]fyne.CanvasObject{dot(c), label}, muted(onlineState(snap, p))))
	}

	if len(rows) == 0 {
		rows = append(rows, muted("No devices paired yet: pair one with Add a machine, in the sidebar."))
	}

	return rows
}

// machineButton is a button opening a peer's page in Ladulås's window, on
// this machine's Home; none on another machine's, whose peers are its own
// and, the one that is this machine aside, not necessarily this one's.
func (h *homePage) machineButton(snap *snapshot, label, id string) []fyne.CanvasObject {
	if snap.target.Remote() {
		return nil
	}

	return []fyne.CanvasObject{secondary(widget.NewButton(label, func() { h.u.openMachine(id) }))}
}

func (h *homePage) startLive() {
	h.activity.startLive()
}

func (h *homePage) stopLive() {
	h.activity.stopLive()
}
