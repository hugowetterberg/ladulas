package appui

import (
	"fmt"
	"image/color"
	"path/filepath"
	"strings"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	localv1 "github.com/hugowetterberg/ladulas/internal/sync/gen/local/v1"
)

// Keys of the sidebar's places. A folder's key is "f:" and its ID, a
// project's "p:", its folder's ID, a slash and its name.
const (
	keyHome      = "home"
	keyConflicts = "conflicts"
	keySettings  = "settings"
)

func folderKey(id string) string {
	return "f:" + id
}

func projectKey(folderID, name string) string {
	return "p:" + folderID + "/" + name
}

// parseKey splits a tree node's key into its folder ID and project name;
// the name is empty for a folder.
func parseKey(key string) (folderID, project string, ok bool) {
	switch {
	case strings.HasPrefix(key, "f:"):
		return key[2:], "", true
	case strings.HasPrefix(key, "p:"):
		folderID, project, found := strings.Cut(key[2:], "/")

		return folderID, project, found
	}

	return "", "", false
}

// sidebar is the window's navigation: Home, Conflicts while there are
// any, the parent folders with their projects, and Settings. It is used
// on the UI goroutine.
type sidebar struct {
	u   *UI
	obj fyne.CanvasObject

	home, conflicts, settings *navItem
	tree                      *widget.Tree

	snap *snapshot
	// quiet is set while the sidebar selects a node itself, so that the
	// selection does not navigate.
	quiet bool
}

func newSidebar(u *UI) *sidebar {
	n := sidebar{u: u, snap: &snapshot{}}

	n.home = newNavItem("home", "Home", func() { u.Show(PageHome) })
	n.conflicts = newNavItem("alert", "Conflicts", func() { u.Show(PageConflicts) })
	n.settings = newNavItem("settings", "Settings", func() { u.Show(PageDevices) })
	n.conflicts.Hide()

	n.tree = widget.NewTree(n.children, n.isBranch, n.createNode, n.updateNode)
	n.tree.HideSeparators = true
	n.tree.OnSelected = func(key string) {
		if n.quiet {
			return
		}

		folderID, project, ok := parseKey(key)
		if !ok {
			return
		}

		if project == "" {
			u.ShowFolder(folderID)
		} else {
			u.ShowProject(folderID, project, false)
		}
	}

	title := widget.NewLabelWithStyle("psync", fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	title.SizeName = theme.SizeNameSubHeadingText

	addFolder := u.iconButton("plus", "", func() { u.Show(PageFolders) })
	addFolder.Importance = widget.LowImportance

	folders := container.NewBorder(nil, nil, nil, addFolder, sectionLabel("Folders"))

	top := container.NewVBox(
		container.NewBorder(nil, nil, nil, u.machine.button, title),
		pad(4, 0, 0, 0, n.home),
		n.conflicts,
		pad(12, 0, 0, 0, folders),
	)

	line := newSurface(colorNameBorder, "", 0)
	bottom := container.NewVBox(container.New(&hairline{}, line), pad(6, 0, 0, 0, n.settings))

	bg := newSurface(colorNameSidebar, "", 0)
	body := container.NewBorder(top, bottom, nil, nil,
		container.NewThemeOverride(n.tree, sidebarTheme{}))

	n.obj = container.NewStack(bg, pad(10, 10, 8, 8, body))

	return &n
}

// sidebarTheme draws the tree's selected row as the design draws the
// sidebar entry on screen: raised, rather than tinted with the accent.
type sidebarTheme struct{}

func (sidebarTheme) current() fyne.Theme {
	return fyne.CurrentApp().Settings().Theme()
}

// Color implements fyne.Theme.
func (t sidebarTheme) Color(n fyne.ThemeColorName, v fyne.ThemeVariant) color.Color {
	if n == theme.ColorNameSelection {
		n = colorNameNavSelected
	}

	return t.current().Color(n, v)
}

// Font implements fyne.Theme.
func (t sidebarTheme) Font(s fyne.TextStyle) fyne.Resource {
	return t.current().Font(s)
}

// Icon implements fyne.Theme.
func (t sidebarTheme) Icon(n fyne.ThemeIconName) fyne.Resource {
	return t.current().Icon(n)
}

// Size implements fyne.Theme.
func (t sidebarTheme) Size(n fyne.ThemeSizeName) float32 {
	return t.current().Size(n)
}

// hairline lays out its one object as a full-width line one pixel high.
type hairline struct{}

// Layout implements fyne.Layout.
func (hairline) Layout(objs []fyne.CanvasObject, size fyne.Size) {
	for _, o := range objs {
		o.Move(fyne.NewPos(0, 0))
		o.Resize(fyne.NewSize(size.Width, 1))
	}
}

// MinSize implements fyne.Layout.
func (hairline) MinSize([]fyne.CanvasObject) fyne.Size {
	return fyne.NewSize(0, 1)
}

// pad surrounds an object with room, in pixels: top, bottom, left, right.
func pad(top, bottom, left, right float32, o fyne.CanvasObject) fyne.CanvasObject {
	return container.New(layout.NewCustomPaddedLayout(top, bottom, left, right), o)
}

func sectionLabel(text string) *widget.Label {
	l := widget.NewLabelWithStyle(strings.ToUpper(text), fyne.TextAlignLeading, fyne.TextStyle{Bold: true})
	l.Importance = widget.LowImportance
	l.SizeName = theme.SizeNameCaptionText

	return l
}

// set shows a new snapshot.
func (n *sidebar) set(snap *snapshot) {
	n.snap = snap

	if c := snap.summary.GetConflicts(); c > 0 || n.u.key == keyConflicts {
		n.conflicts.setBadge(fmt.Sprint(c))
		n.conflicts.Show()
	} else {
		n.conflicts.Hide()
	}

	badge := ""
	if waiting := attentionCount(snap); waiting > 0 {
		badge = fmt.Sprint(waiting)
	}

	n.home.setBadge(badge)
	n.u.machine.setName(snap)

	n.tree.Refresh()
	n.highlight(n.u.key)
}

// attentionCount is how many things Home lists as needing attention.
func attentionCount(snap *snapshot) int {
	s := snap.summary

	return int(s.GetConflicts() + s.GetPendingPeers() + s.GetPendingLargeFiles() +
		s.GetPeersNeedingUpgrade() + s.GetUnpreparedFolders())
}

// highlight marks the place on screen.
func (n *sidebar) highlight(key string) {
	n.home.setSelected(key == keyHome)
	n.conflicts.setSelected(key == keyConflicts)
	n.settings.setSelected(key == keySettings)

	n.quiet = true
	defer func() { n.quiet = false }()

	folderID, project, ok := parseKey(key)
	if !ok {
		n.tree.UnselectAll()

		return
	}

	if project != "" {
		n.tree.OpenBranch(folderKey(folderID))
	}

	n.tree.Select(key)
	n.tree.ScrollTo(key)
}

func (n *sidebar) children(key string) []string {
	if key == "" {
		out := make([]string, 0, len(n.snap.report.GetFolders()))
		for _, f := range n.snap.report.GetFolders() {
			out = append(out, folderKey(f.GetFolderId()))
		}

		return out
	}

	folderID, _, _ := parseKey(key)
	projects := n.snap.folder(folderID).GetProjects()
	out := make([]string, 0, len(projects))

	for _, p := range projects {
		out = append(out, projectKey(folderID, p.GetName()))
	}

	return out
}

func (n *sidebar) isBranch(key string) bool {
	return key == "" || strings.HasPrefix(key, "f:")
}

// A node is a status dot, a name and a quiet note on the right.
func (n *sidebar) createNode(bool) fyne.CanvasObject {
	circle := canvas.NewCircle(colorIdle)
	// The name gives way to the note on the right, which says what needs
	// doing.
	name := widget.NewLabel("")
	name.Truncation = fyne.TextTruncateEllipsis
	note := widget.NewLabel("")
	note.Importance = widget.LowImportance
	note.SizeName = theme.SizeNameCaptionText

	return container.NewBorder(nil, nil,
		container.NewCenter(container.NewGridWrap(fyne.NewSize(dotSize, dotSize), circle)), note, name)
}

func (n *sidebar) updateNode(key string, branch bool, o fyne.CanvasObject) {
	c := o.(*fyne.Container)
	name := c.Objects[0].(*widget.Label)
	dotBox := c.Objects[1].(*fyne.Container)
	note := c.Objects[2].(*widget.Label)
	circle := dotBox.Objects[0].(*fyne.Container).Objects[0].(*canvas.Circle)

	folderID, project, _ := parseKey(key)
	f := n.snap.folder(folderID)

	if branch {
		name.TextStyle.Bold = key == n.u.key
		name.SetText(folderName(f.GetPath()))
		dotBox.Hide()

		active := 0

		for _, p := range f.GetProjects() {
			if p.GetState() == localv1.ProjectState_PROJECT_STATE_ACTIVE {
				active++
			}
		}

		switch {
		case !f.GetPrepared():
			note.SetText("missing")
		case f.GetFirstScan():
			note.SetText("first scan")
		case active > 0:
			note.SetText(fmt.Sprintf("%d active", active))
		default:
			note.SetText("")
		}

		return
	}

	name.TextStyle.Bold = key == n.u.key
	name.SetText(project)
	dotBox.Show()

	p := n.snap.project(folderID, project)
	circle.FillColor, circle.StrokeColor = projectDot(n.snap, f, p)
	circle.StrokeWidth = dotRing
	circle.Refresh()

	switch large := len(n.snap.largeIn(folderID, project)); {
	case p.GetOpenConflicts() > 0:
		note.SetText(plural(int(p.GetOpenConflicts()), "conflict", "conflicts"))
	case large > 0:
		note.SetText(plural(large, "file", "files"))
	default:
		note.SetText("")
	}
}

// folderName is how a parent folder is called: its directory's name.
func folderName(path string) string {
	if path == "" {
		return "folder"
	}

	return filepath.Base(path)
}

// projectDot is a project's status dot. Its ring says whether the
// project needs a person: red with conflicts, orange with large files
// waiting; otherwise blue while a peer catches up, grey when it is not
// synced, green when all is well. It is filled with the same colour while
// the project is active, and grey while it rests.
func projectDot(snap *snapshot, f *localv1.FolderStatus, p *localv1.ProjectStatus) (fill, ring color.Color) {
	ring = colorGood

	switch {
	case p.GetOpenConflicts() > 0:
		ring = colorBad
	case len(snap.largeIn(f.GetFolderId(), p.GetName())) > 0:
		ring = colorWarn
	case !f.GetPrepared(), p.GetState() == localv1.ProjectState_PROJECT_STATE_OPTED_OUT,
		p.GetState() == localv1.ProjectState_PROJECT_STATE_PAUSED:
		ring = colorIdle
	default:
		for _, pp := range p.GetPeers() {
			switch pp.GetState() {
			case localv1.ProjectPeerState_PROJECT_PEER_STATE_SYNCING,
				localv1.ProjectPeerState_PROJECT_PEER_STATE_FIRST_SCAN:
				ring = colorAccent
			case localv1.ProjectPeerState_PROJECT_PEER_STATE_UNSPECIFIED,
				localv1.ProjectPeerState_PROJECT_PEER_STATE_OFFLINE,
				localv1.ProjectPeerState_PROJECT_PEER_STATE_NOT_SHARING,
				localv1.ProjectPeerState_PROJECT_PEER_STATE_PAUSED,
				localv1.ProjectPeerState_PROJECT_PEER_STATE_IN_SYNC:
			}
		}
	}

	if p.GetState() == localv1.ProjectState_PROJECT_STATE_ACTIVE {
		return ring, ring
	}

	return restFill(), ring
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}

	return fmt.Sprintf("%d %s", n, many)
}

// machinePicker switches the window between this machine and the peers
// that granted it admin. It shows as the machine's name with a chevron
// beside the app's name, and opens a menu of the machines.
type machinePicker struct {
	u      *UI
	button *widget.Button

	// Options are the machines' labels and Selected the one shown.
	Options  []string
	Selected string

	onChanged func(string)
}

func newMachinePicker(u *UI, changed func(string)) *machinePicker {
	m := machinePicker{u: u, onChanged: changed}

	m.button = widget.NewButtonWithIcon("This machine", nil, m.open)
	m.button.Importance = widget.LowImportance
	m.button.IconPlacement = widget.ButtonIconTrailingText
	u.setIcon(m.button, iconChevronDown, theme.ColorNamePlaceHolder)

	return &m
}

func (m *machinePicker) open() {
	items := make([]*fyne.MenuItem, 0, len(m.Options))

	for _, o := range m.Options {
		it := fyne.NewMenuItem(o, func() { m.SetSelected(o) })
		it.Checked = o == m.Selected
		items = append(items, it)
	}

	widget.ShowPopUpMenuAtRelativePosition(fyne.NewMenu("", items...), m.u.Window.Canvas(),
		fyne.NewPos(0, m.button.Size().Height), m.button)
}

// SetOptions replaces the machines offered.
func (m *machinePicker) SetOptions(options []string) {
	m.Options = options
}

// SetSelected switches to a machine by its label.
func (m *machinePicker) SetSelected(label string) {
	m.Selected = label
	if m.onChanged != nil {
		m.onChanged(label)
	}
}

// setName shows the name of the machine the snapshot is of.
func (m *machinePicker) setName(snap *snapshot) {
	name := snap.report.GetName()
	if name == "" {
		name = "This machine"
	}

	if m.button.Text != name {
		m.button.SetText(name)
	}
}
