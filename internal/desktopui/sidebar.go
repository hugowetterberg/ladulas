package desktopui

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"slices"
	"strconv"
	"sync"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/layout"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/branding"
	"github.com/hugowetterberg/ladulas/internal/desktop"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
	"github.com/hugowetterberg/ladulas/internal/sync/appui"
	"github.com/hugowetterberg/ladulas/pkg/bridge"
)

// sidebar is the window's navigation, as the viewer's shell drew it: who
// this is and what its store is doing, Home with what is waiting, Keys,
// Activity, Rules and Sync, the Tools group (MCP servers, Commands and
// Secrets), the paired machines and adding one, sync's parent folders and
// adding one, and Settings at the foot.
// It has no text field in it, so the poll may redraw it freely. It is used
// on the UI goroutine.
type sidebar struct {
	u   *UI
	obj fyne.CanvasObject

	avatar *avatar
	name   *kit.TapLabel
	state  *widget.RichText

	home, keys, activity, rules, sync, add, addFolder, settings *kit.NavItem

	// The Tools group (decision BQ): what this machine publishes, and its
	// secrets, each with how many there are.
	toolsLabel             *widget.Label
	mcp, commands, secrets *kit.NavItem

	// top is the column the entries are in, laid out again when the
	// machines or the folders change: a container refreshed on its own
	// does not move what is below it.
	top *fyne.Container

	machinesLabel *widget.Label
	machines      *fyne.Container
	// peers are the rows drawn, and drawn is what they were drawn from,
	// so that a reading that moves nothing about them does not rebuild
	// them.
	peers map[string]*kit.NavItem
	drawn []peerRow

	// The parent folders, as sync last listed them (decision BN): the
	// rows by folder ID, and what they were drawn from.
	foldersLabel *widget.Label
	folders      *fyne.Container
	folderItems  map[string]*kit.NavItem
	drawnFolders []appui.Folder
}

// peerRow is what one machine's row shows.
type peerRow struct {
	Name        string
	Fingerprint string
	State       string
}

func newSidebar(u *UI) *sidebar {
	n := sidebar{u: u, peers: map[string]*kit.NavItem{}, folderItems: map[string]*kit.NavItem{}}

	goTo := func(name string) func() {
		return func() {
			u.navigate(desktop.Route{Name: name})
		}
	}

	n.avatar = newAvatar(34)
	n.name = kit.NewTapLabel(desktop.TrayTitle, fyne.TextStyle{Bold: true}, goTo(desktop.RouteSettings))
	n.name.Truncation = fyne.TextTruncateEllipsis
	n.state = widget.NewRichText(&widget.TextSegment{Text: "…", Style: widget.RichTextStyle{
		Inline: true, SizeName: theme.SizeNameCaptionText, ColorName: theme.ColorNamePlaceHolder,
	}})

	// The state is a small line drawn up under the name, in the colour of
	// what it says, so that the two read as one label: "Horatio, unlocked".
	// With each label's own padding between them it was a second paragraph.
	//
	// The application's own icon heads the row, the size and shape of the
	// machine's face beside it, so that the window carries its brand
	// somewhere other than the title bar a tiling desktop does not draw.
	identity := container.NewBorder(nil, nil,
		kit.Pad(0, 0, 4, 6, container.New(layout.NewCustomPaddedHBoxLayout(6), appBadge(34), n.avatar.obj)), nil,
		container.NewVBox(layout.NewSpacer(), container.New(kit.TightVBox{},
			n.name, kit.Pad(-identityTuck, 0, 0, 0, n.state)), layout.NewSpacer()))

	n.home = kit.NewNavItem(kit.IconHome, "Home", goTo(desktop.RouteHome))
	n.keys = kit.NewNavItem(kit.IconKey, "Keys", goTo(desktop.RouteKeys))
	n.activity = kit.NewNavItem(kit.IconHistory, "Activity", goTo(desktop.RouteActivity))
	n.rules = kit.NewNavItem(kit.IconCheck, desktop.RulesTitle, goTo(desktop.RouteRules))
	n.sync = kit.NewNavItem(kit.IconSync, "Sync", goTo(desktop.RouteSync))
	n.toolsLabel = kit.SectionLabel(desktop.ToolsHeading)
	n.mcp = kit.NewNavItem(kit.IconServer, desktop.MCPTitle, goTo(desktop.RouteMCP))
	n.commands = kit.NewNavItem(kit.IconTerminal, desktop.CommandsTitle, goTo(desktop.RouteCommands))
	n.secrets = kit.NewNavItem(kit.IconLock, desktop.SecretsTitle, goTo(desktop.RouteSecrets))
	n.add = kit.NewNavItem(kit.IconPlus, "Add a machine", goTo(desktop.RoutePair))
	n.addFolder = kit.NewNavItem(kit.IconPlus, "Add a folder", func() {
		u.navigate(desktop.Route{Name: desktop.RouteSync, ID: appui.PageFolders})
	})
	n.addFolder.Hide()
	n.settings = kit.NewNavItem(kit.IconSettings, "Settings", goTo(desktop.RouteSettings))

	n.machinesLabel = kit.SectionLabel("Machines")
	n.machinesLabel.Hide()
	n.machines = container.NewVBox()

	n.foldersLabel = kit.SectionLabel("Folders")
	n.foldersLabel.Hide()
	n.folders = container.NewVBox()

	n.top = container.NewVBox(
		identity,
		kit.Pad(8, 0, 0, 0, n.home),
		n.keys,
		n.activity,
		n.rules,
		n.sync,
		kit.Pad(12, 0, 0, 0, n.toolsLabel),
		n.mcp,
		n.commands,
		n.secrets,
		kit.Pad(12, 0, 0, 0, n.machinesLabel),
		n.machines,
		n.add,
		kit.Pad(12, 0, 0, 0, n.foldersLabel),
		n.folders,
		n.addFolder,
	)

	line := kit.NewSurface(kit.ColorNameBorder, "", 0)
	bottom := container.NewVBox(container.New(kit.Hairline{}, line), kit.Pad(6, 0, 0, 0, n.settings))

	bg := kit.NewSurface(kit.ColorNameSidebar, "", 0)
	body := container.NewBorder(nil, bottom, nil, nil, container.NewVScroll(n.top))

	n.obj = container.NewStack(bg, kit.Pad(10, 10, 8, 8, body))

	n.highlight(u.route)

	return &n
}

// set draws a reading.
func (n *sidebar) set(in bridge.InstanceView) {
	name := in.Name
	if name == "" {
		name = desktop.TrayTitle
	}

	n.name.SetText(name)
	n.avatar.set(in.Fingerprint)
	n.setLock(lockOf(in))

	n.home.SetBadge(count(len(in.Pending)))
	// A key a paired machine handed this one waits on the Keys screen and
	// is counted here, the way a request is counted on Home (decision S).
	n.keys.SetBadge(count(len(in.Offers)))

	n.setPeers(in.Peers)
	n.highlight(n.u.route)
}

// setLock draws the store's state under the instance's name. The Observe
// stream calls it on its own, ahead of any reading (decision CE).
func (n *sidebar) setLock(lock bridge.LockView) {
	seg, ok := n.state.Segments[0].(*widget.TextSegment)
	if !ok {
		return
	}

	words := stateWords(lock)
	if seg.Text == words {
		return
	}

	seg.Text = words
	seg.Style.ColorName = stateColor(words)
	n.state.Refresh()
}

func (n *sidebar) setPeers(peers []bridge.PeerView) {
	rows := make([]peerRow, 0, len(peers))

	for _, peer := range peers {
		rows = append(rows, peerRow{
			Name:        peer.Name,
			Fingerprint: peer.Fingerprint,
			State:       peer.State,
		})
	}

	if slices.Equal(rows, n.drawn) {
		return
	}

	n.drawn = rows
	n.peers = map[string]*kit.NavItem{}

	items := make([]fyne.CanvasObject, 0, len(rows))

	for _, row := range rows {
		route := desktop.Route{Name: desktop.RoutePeer, ID: row.Fingerprint}

		item := kit.NewNavItem(kit.IconMonitor, row.Name, func() {
			n.u.navigate(route)
		})
		// A dot, not the words: they are the machine's page's and Home's,
		// and in the sidebar they crowded the name (decision CC).
		item.SetDot(kit.ToneOf(row.State))

		n.peers[row.Fingerprint] = item
		items = append(items, item)
	}

	n.machines.Objects = items

	n.machinesLabel.SetText("MACHINES · " + strconv.Itoa(len(rows)))
	kit.ShowIf(n.machinesLabel, len(rows) > 0)
	n.top.Refresh()
}

// setTools draws how many servers, commands and secrets there are. A
// negative count is one that could not be read, and shows nothing.
func (n *sidebar) setTools(servers, commands, secrets int) {
	n.mcp.SetCount(count(servers))
	n.commands.SetCount(count(commands))
	n.secrets.SetCount(count(secrets))
}

// setRuleProblems marks Rules while the daemon does not believe some of
// the rules (decision BP): quietly, since nothing is waiting on a person,
// but the machine is asking about everything a rule would have answered.
func (n *sidebar) setRuleProblems(problems int) {
	if problems > 0 {
		n.rules.SetMark(desktop.RuleProblemsMark, kit.ToneWarn)

		return
	}

	n.rules.SetMark("", kit.ToneAuto)
}

// setFolders draws sync's parent folders, each opening its folder's page.
// The section is there only while the window watches ladulas-sync, and its
// label only while there are folders.
func (n *sidebar) setFolders(folders []appui.Folder) {
	watched := n.u.syncSocket != ""
	if watched != n.addFolder.Visible() {
		kit.ShowIf(n.addFolder, watched)
		n.top.Refresh()
	}

	if slices.Equal(folders, n.drawnFolders) && len(n.folders.Objects) == len(folders) {
		return
	}

	n.drawnFolders = folders
	n.folderItems = map[string]*kit.NavItem{}

	items := make([]fyne.CanvasObject, 0, len(folders))

	for _, f := range folders {
		route := desktop.Route{Name: desktop.RouteSync, ID: appui.FolderPlace(f.ID)}

		item := kit.NewNavItem(kit.IconFolder, f.Name, func() {
			n.u.navigate(route)
		})
		item.SetBadge(f.Note)

		n.folderItems[f.ID] = item
		items = append(items, item)
	}

	n.folders.Objects = items

	n.foldersLabel.SetText("FOLDERS · " + strconv.Itoa(len(folders)))
	kit.ShowIf(n.foldersLabel, len(folders) > 0)
	n.top.Refresh()
	n.highlight(n.u.route)
}

// highlight marks the place on screen. Sync's pages mark Sync, but a
// folder's page and its projects' mark the folder, and Settings opened on
// its folders tab marks Add a folder.
func (n *sidebar) highlight(route desktop.Route) {
	onSync := route.Name == desktop.RouteSync
	folderID, inFolder := appui.PlaceFolder(route.ID)
	addingFolder := onSync && route.ID == appui.PageFolders

	n.home.SetSelected(route.Name == desktop.RouteHome)
	n.keys.SetSelected(route.Name == desktop.RouteKeys)
	n.activity.SetSelected(route.Name == desktop.RouteActivity)
	n.rules.SetSelected(route.Name == desktop.RouteRules)
	n.sync.SetSelected(onSync && !inFolder && !addingFolder)
	n.mcp.SetSelected(route.Name == desktop.RouteMCP)
	n.commands.SetSelected(route.Name == desktop.RouteCommands)
	n.secrets.SetSelected(route.Name == desktop.RouteSecrets || route.Name == desktop.RouteVault || route.Name == desktop.RouteProfile)
	n.add.SetSelected(route.Name == desktop.RoutePair)
	n.addFolder.SetSelected(addingFolder)
	n.settings.SetSelected(route.Name == desktop.RouteSettings)

	for fingerprint, item := range n.peers {
		item.SetSelected(route.Name == desktop.RoutePeer && route.ID == fingerprint)
	}

	for id, item := range n.folderItems {
		item.SetSelected(onSync && inFolder && id == folderID)
	}
}

// stateWords is the line under the instance's name.
func stateWords(lock bridge.LockView) string {
	switch lock.State {
	case "":
		return "…"
	case bridge.StateNotRunning:
		return "not attached"
	default:
		return lock.State
	}
}

// identityTuck is how far the state is drawn up under the instance's name.
const identityTuck = 12

// stateColor colours the store's state as a pill of it would be: green for
// unlocked, amber for something on its way, red for sealed, in the deeper
// shades the theme keeps for text, which hold their contrast on the sidebar.
func stateColor(state string) fyne.ThemeColorName {
	switch kit.ToneOf(state) {
	case kit.ToneGood:
		return kit.ColorNameGoodText
	case kit.ToneWarn:
		return kit.ColorNameWarnText
	case kit.ToneBad:
		return kit.ColorNameDangerText
	case kit.ToneAuto, kit.ToneNeutral, kit.ToneCount:
	}

	return theme.ColorNamePlaceHolder
}

// count is a count pill's text, empty for none.
func count(n int) string {
	if n <= 0 {
		return ""
	}

	return strconv.Itoa(n)
}

// avatar is a machine's picture: pkg/avatar's face, the one the phones
// draw, flattened into SVG that Fyne's renderer can draw
// (desktop.AvatarSVG). The disc in a colour taken from the fingerprint is
// what stands in when there is no fingerprint, or when the face cannot be
// drawn, which is the job the disc did on its own until 2026-12-09.
type avatar struct {
	fingerprint string
	// size is the side the face is drawn at, in points.
	size float32
	disc *canvas.Rectangle
	face *canvas.Image
	// veil lies over the face of a machine that cannot be reached, so the
	// face reads as greyed out (setDim).
	veil *canvas.Rectangle
	obj  fyne.CanvasObject
}

// newAvatar is a machine's picture as a disc, the sidebar's and the
// machine page's shape.
func newAvatar(size float32) *avatar {
	return newShapedAvatar(size, size/2)
}

// newShapedAvatar is a machine's picture as a square with rounded corners,
// the shape Home's tiles and cards draw it in, as the phones do (decision
// CC). A radius of half the size is a disc.
func newShapedAvatar(size, radius float32) *avatar {
	disc := canvas.NewRectangle(kit.ColorIdle)
	disc.CornerRadius = radius

	face := canvas.NewImageFromResource(nil)
	face.FillMode = canvas.ImageFillContain
	face.CornerRadius = radius
	face.Hide()

	veil := canvas.NewRectangle(color.Transparent)
	veil.CornerRadius = radius
	veil.Hide()

	stack := container.NewStack(disc, face, veil)

	return &avatar{
		size: size,
		disc: disc,
		face: face,
		veil: veil,
		obj:  container.NewCenter(container.NewGridWrap(fyne.NewSize(size, size), stack)),
	}
}

// setDim greys the picture out, for a machine that cannot be reached.
func (a *avatar) setDim(on bool) {
	if !on {
		a.veil.Hide()

		return
	}

	a.veil.FillColor = kit.WithAlpha(theme.Color(theme.ColorNameBackground), avatarVeil)
	a.veil.Show()
	a.veil.Refresh()
}

// avatarVeil is how much of the background lies over a greyed-out face.
const avatarVeil = 0.55

func (a *avatar) set(fingerprint string) {
	if a.fingerprint == fingerprint && (a.face.Visible() || fingerprint == "") {
		return
	}

	a.fingerprint = fingerprint

	face, err := faceImage(fingerprint, a.size)
	if err != nil {
		a.face.Hide()
		a.disc.FillColor = fingerprintColor(fingerprint)
		a.disc.Show()
		a.disc.Refresh()

		return
	}

	// A bitmap, not the SVG: Fyne parses an SVG resource again on every
	// refresh, and every page build makes its faces anew (kit.Raster).
	a.face.Resource = nil
	a.face.Image = face
	a.face.Show()
	a.face.Refresh()
	a.disc.Hide()
}

// faceImage is a machine's face as a bitmap of side points, drawn once per
// fingerprint and pixel size (kit.Raster): the flattening in
// desktop.AvatarSVG and the parse are paid the first time a face is shown at
// a size, not on every page that shows it.
func faceImage(fingerprint string, side float32) (image.Image, error) {
	if fingerprint == "" {
		return nil, errors.New("no fingerprint")
	}

	name := "avatar-" + avatarName(fingerprint) + ".svg"
	pixels := kit.PixelSide(side)

	// Raster finds a face it has drawn by name before it needs the
	// document; flattening one is the expensive half, so it is asked for
	// only when the face is not drawn yet.
	if img, ok := kit.CachedRaster(name, pixels); ok {
		return img, nil
	}

	svg, err := desktop.AvatarSVG(fingerprint)
	if err != nil {
		return nil, fmt.Errorf("draw the face: %w", err)
	}

	img, err := kit.Raster(name, svg, pixels)
	if err != nil {
		return nil, fmt.Errorf("draw the face: %w", err)
	}

	return img, nil
}

// avatarName is a fingerprint as a resource name: Fyne caches a drawn image
// by its resource's name, so two faces must not share one.
func avatarName(fingerprint string) string {
	sum := sha256.Sum256([]byte(fingerprint))

	return hex.EncodeToString(sum[:8])
}

// fingerprintColor is a fingerprint as a colour: a hue from its hash, at a
// saturation and brightness that read on light and dark alike. No
// fingerprint is the idle grey.
func fingerprintColor(fingerprint string) color.Color {
	if fingerprint == "" {
		return kit.ColorIdle
	}

	sum := sha256.Sum256([]byte(fingerprint))
	hue := float64(uint16(sum[0])<<8|uint16(sum[1])) / 65536 * 360

	return hsv(hue, 0.55, 0.78)
}

// hsv is a colour from hue in degrees, and saturation and value from 0 to 1.
func hsv(hue, saturation, value float64) color.NRGBA {
	chroma := value * saturation
	x := chroma * (1 - math.Abs(math.Mod(hue/60, 2)-1))
	m := value - chroma

	var r, g, b float64

	switch {
	case hue < 60:
		r, g = chroma, x
	case hue < 120:
		r, g = x, chroma
	case hue < 180:
		g, b = chroma, x
	case hue < 240:
		g, b = x, chroma
	case hue < 300:
		r, b = x, chroma
	default:
		r, b = chroma, x
	}

	channel := func(v float64) uint8 {
		return uint8(math.Round((v + m) * 255))
	}

	return color.NRGBA{R: channel(r), G: channel(g), B: channel(b), A: 0xff}
}

// appBadge is the application's icon as a disc of side points, like the
// machine faces beside it. It is the embedded bitmap (branding.AppIcon),
// cut to a disc once: 128 pixels is enough for a 34-point disc at twice the
// scale.
func appBadge(side float32) fyne.CanvasObject {
	img := canvas.NewImageFromImage(appIconDisc())
	img.FillMode = canvas.ImageFillContain
	img.ScaleMode = canvas.ImageScaleSmooth

	return container.NewCenter(container.NewGridWrap(fyne.NewSize(side, side), img))
}

// appIconInset is the share of the app icon's side that is transparent
// margin around its rounded square (32 of 1024, in `make icons`).
const appIconInset = 32.0 / 1024

// appIconDisc is branding.AppIcon with its margin cut away and its corners
// masked to a disc, once. The disc is cut in the bitmap rather than by the
// image's corner radius, which not every painter honours: cut that way, the
// margin left it a smaller rounded square beside the machine's disc.
var appIconDisc = sync.OnceValue(func() image.Image {
	src, err := png.Decode(bytes.NewReader(branding.AppIcon()))
	if err != nil {
		// The icon is embedded and its test decodes it, so this is a
		// broken build; the row goes without its icon rather than
		// without its window.
		return image.NewNRGBA(image.Rect(0, 0, 1, 1))
	}

	b := src.Bounds()
	inset := int(math.Round(float64(b.Dx()) * appIconInset))
	side := b.Dx() - 2*inset
	out := image.NewNRGBA(image.Rect(0, 0, side, side))
	r := float64(side) / 2

	for y := range side {
		for x := range side {
			// Coverage of the pixel by the disc, softened over one
			// pixel at the rim so that the edge is not stepped.
			d := math.Hypot(float64(x)+0.5-r, float64(y)+0.5-r)
			cover := math.Max(0, math.Min(1, r-d+0.5))

			if cover == 0 {
				continue
			}

			c := color.NRGBAModel.Convert(src.At(b.Min.X+inset+x, b.Min.Y+inset+y)).(color.NRGBA)
			c.A = uint8(float64(c.A) * cover)
			out.SetNRGBA(x, y, c)
		}
	}

	return out
})
