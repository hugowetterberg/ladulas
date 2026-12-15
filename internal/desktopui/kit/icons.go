package kit

import (
	"fmt"
	"image/color"
	"sync"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/svgoutline"
)

// The names of the line icons.
const (
	IconHome         = "home"
	IconSettings     = "settings"
	IconChevronRight = "chevron-right"
	IconChevronDown  = "chevron-down"
	IconChevronUp    = "chevron-up"
	IconHistory      = "history"
	IconMore         = "more"
	IconPlus         = "plus"
	IconMonitor      = "monitor"
	IconCopy         = "copy"
	IconCheck        = "check"
	IconArrowDown    = "arrow-down"
	IconArrowUp      = "arrow-up"
	IconAlert        = "alert"
	IconSync         = "sync"
	IconKey          = "key"
	IconLock         = "lock"
	IconFolder       = "folder"
	IconServer       = "server"
	IconTerminal     = "terminal"
	IconGlobe        = "globe"
	IconSearch       = "search"
	IconTrash        = "trash"
	IconCommit       = "commit"
	IconLink         = "link"
	IconPlug         = "plug"
	IconPen          = "pen"
	IconCross        = "cross"
)

// Line icons, drawn with a stroke as in the design rather than Fyne's
// filled Material icons. Fyne recolours an SVG's fill only, so these are
// rendered in the colour asked for, and drawn again when the theme
// changes (see IconView). The table is read-only.
var iconPaths = map[string]string{
	IconHome: `<path d="M3 11l9-7 9 7v9a1 1 0 0 1-1 1h-5v-6H9v6H4a1 1 0 0 1-1-1z"/>`,
	IconSettings: `<circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.7 1.7 0 0 0 .3 1.8l.1.1a2 2 0 1 1-2.8 ` +
		`2.8l-.1-.1a1.7 1.7 0 0 0-1.8-.3 1.7 1.7 0 0 0-1 1.5V21a2 2 0 1 1-4 0v-.1a1.7 1.7 0 0 ` +
		`0-1.1-1.5 1.7 1.7 0 0 0-1.8.3l-.1.1a2 2 0 1 1-2.8-2.8l.1-.1a1.7 1.7 0 0 0 .3-1.8 1.7 1.7 ` +
		`0 0 0-1.5-1H3a2 2 0 1 1 0-4h.1a1.7 1.7 0 0 0 1.5-1.1 1.7 1.7 0 0 0-.3-1.8l-.1-.1a2 2 0 1 ` +
		`1 2.8-2.8l.1.1a1.7 1.7 0 0 0 1.8.3H9a1.7 1.7 0 0 0 1-1.5V3a2 2 0 1 1 4 0v.1a1.7 1.7 0 0 0 ` +
		`1 1.5 1.7 1.7 0 0 0 1.8-.3l.1-.1a2 2 0 1 1 2.8 2.8l-.1.1a1.7 1.7 0 0 0-.3 1.8V9a1.7 1.7 0 ` +
		`0 0 1.5 1H21a2 2 0 1 1 0 4h-.1a1.7 1.7 0 0 0-1.5 1z"/>`,
	IconChevronRight: `<path d="M9 6l6 6-6 6"/>`,
	IconChevronDown:  `<path d="M6 9l6 6 6-6"/>`,
	IconChevronUp:    `<path d="M6 15l6-6 6 6"/>`,
	IconHistory:      `<path d="M3 12a9 9 0 1 0 3-6.7L3 8"/><path d="M3 3v5h5"/><path d="M12 7v5l3 2"/>`,
	IconMore:         `<circle cx="5" cy="12" r="1.2"/><circle cx="12" cy="12" r="1.2"/><circle cx="19" cy="12" r="1.2"/>`,
	IconPlus:         `<path d="M12 5v14M5 12h14"/>`,
	IconMonitor:      `<rect x="3" y="4" width="18" height="12" rx="2"/><path d="M8 20h8M12 16v4"/>`,
	IconCopy:         `<rect x="9" y="9" width="12" height="12" rx="2"/><path d="M5 15V5a2 2 0 0 1 2-2h10"/>`,
	IconCheck:        `<path d="M5 12l5 5 9-10"/>`,
	IconArrowDown:    `<path d="M12 5v14M6 13l6 6 6-6"/>`,
	IconArrowUp:      `<path d="M12 19V5M6 11l6-6 6 6"/>`,
	IconAlert:        `<path d="M12 3l9.5 17h-19z"/><path d="M12 10v4M12 17.5v.01"/>`,
	IconKey:          `<circle cx="8" cy="15" r="4"/><path d="M10.9 12.1L20 3M16.5 6.5l3 3M14 9l2.5 2.5"/>`,
	IconLock:         `<rect x="5" y="11" width="14" height="10" rx="2"/><path d="M8 11V7a4 4 0 0 1 8 0v4"/>`,
	IconFolder:       `<path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"/>`,
	IconServer:       `<rect x="4" y="4" width="16" height="6" rx="1"/><rect x="4" y="14" width="16" height="6" rx="1"/><path d="M8 7h.01M8 17h.01"/>`,
	IconTerminal:     `<rect x="4" y="5" width="16" height="14" rx="2"/><path d="M7 9l3 3-3 3M12 15h5"/>`,
	IconGlobe:        `<circle cx="12" cy="12" r="9"/><path d="M3 12h18M12 3c3 3 3 15 0 18M12 3c-3 3-3 15 0 18"/>`,
	IconSearch:       `<circle cx="11" cy="11" r="6"/><path d="M20 20l-4.5-4.5"/>`,
	IconTrash:        `<path d="M4 7h16M10 11v6M14 11v6M6 7l1 13h10l1-13M9 7V4h6v3"/>`,
	IconCross:        `<path d="M7 7l10 10M17 7L7 17"/>`,
	IconCommit:       `<circle cx="12" cy="12" r="3.8"/><path d="M2.5 12h5.7M15.8 12h5.7"/>`,
	IconLink:         `<path d="M10 14l4-4M8.2 11.4l-2 2a3.3 3.3 0 0 0 4.6 4.6l2-2M15.8 12.6l2-2a3.3 3.3 0 0 0-4.6-4.6l-2 2"/>`,
	IconPlug:         `<path d="M9 3v4M15 3v4M6.5 7h11v4.5a5.5 5.5 0 0 1-11 0zM12 17v4"/>`,
	IconPen:          `<path d="M4 20h4L19.5 8.5a2.1 2.1 0 0 0-3-3L5 17z"/><path d="M14.5 7.5l3 3"/>`,
	IconSync: `<path d="M20 11a8 8 0 0 0-14.3-4.9L4 8"/><path d="M4 3v5h5"/>` +
		`<path d="M4 13a8 8 0 0 0 14.3 4.9L20 16"/><path d="M20 21v-5h-5"/>`,
}

// HasIcon says whether name is one of the line icons.
func HasIcon(name string) bool {
	_, ok := iconPaths[name]

	return ok
}

// LineIcon is an icon in a colour, at a stroke width. An unknown name
// draws nothing.
//
// The strokes are outlined into filled shapes before Fyne sees them
// (svgoutline), because Fyne's renderer draws a stroke-width in device
// pixels rather than in the icon's units: a width of 2 came out two pixels
// wide at every size, half again as heavy as the design at sixteen points
// on an ordinary screen and straddling pixel edges, which is the fuzz that
// showed worst on the boxy icons — the server and the terminal — until
// 2026-12-14.
func LineIcon(name string, c color.Color, width float32) fyne.Resource {
	r, g, b, a := c.RGBA()
	hex := fmt.Sprintf("#%02x%02x%02x", r>>8, g>>8, b>>8)
	opacity := float64(a) / 0xffff

	// The name carries the colour, so Fyne's image cache tells them apart.
	resName := fmt.Sprintf("kit-%s-%s-%.0f-%.1f.svg", name, hex[1:], opacity*100, width)

	lineIcons.mu.Lock()
	defer lineIcons.mu.Unlock()

	if res, ok := lineIcons.drawn[resName]; ok {
		return res
	}

	svg := []byte(fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" `+
		`stroke="%s" stroke-opacity="%.3f" stroke-width="%.2f" stroke-linecap="round" `+
		`stroke-linejoin="round">%s</svg>`, hex, opacity, width, iconPaths[name]))

	outlined, err := svgoutline.Outline(svg, svgoutline.WithResolution(iconResolution))
	if err != nil {
		// Drawn as strokes, at the wrong weight, rather than not at all.
		fyne.LogError("outline the "+name+" icon", err)

		outlined = svg
	}

	res := fyne.NewStaticResource(resName, outlined)

	if lineIcons.drawn == nil {
		lineIcons.drawn = map[string]fyne.Resource{}
	}

	lineIcons.drawn[resName] = res

	return res
}

// iconResolution is the size a line icon is outlined at: curves are
// flattened finer than a device pixel for any icon up to 64 points on a 4x
// screen.
const iconResolution = 256

// lineIcons keeps each outlined icon, since an IconView asks for its icon
// again on every refresh. Colours come from the theme, so the set is
// bounded by icons times the colours a theme has.
var lineIcons struct {
	mu    sync.Mutex
	drawn map[string]fyne.Resource
}

// ThemedIcon is an icon in a theme colour, as the theme is now. A
// button given one has to be given it again when the theme changes;
// IconView does that by itself.
func ThemedIcon(name string, c fyne.ThemeColorName) fyne.Resource {
	return LineIcon(name, theme.Color(c), 2)
}

// IconView is an icon that follows the theme: it is drawn again in the
// theme's colour whenever it is refreshed.
type IconView struct {
	widget.BaseWidget

	name  string
	color fyne.ThemeColorName
	size  float32
	width float32
}

// NewIconView makes an icon of a size, in a theme colour.
func NewIconView(name string, c fyne.ThemeColorName, size float32) *IconView {
	v := IconView{name: name, color: c, size: size, width: 2}
	v.ExtendBaseWidget(&v)

	return &v
}

// Set changes the icon and its colour. Call it on the UI goroutine.
func (v *IconView) Set(name string, c fyne.ThemeColorName) {
	if v.name == name && v.color == c {
		return
	}

	v.name, v.color = name, c
	v.Refresh()
}

// Name is the icon shown.
func (v *IconView) Name() string {
	return v.name
}

// CreateRenderer implements fyne.Widget.
func (v *IconView) CreateRenderer() fyne.WidgetRenderer {
	r := iconRenderer{v: v, img: canvas.NewImageFromResource(nil)}
	r.img.FillMode = canvas.ImageFillContain
	r.Refresh()

	return &r
}

type iconRenderer struct {
	v   *IconView
	img *canvas.Image
}

func (r *iconRenderer) Layout(size fyne.Size) {
	r.img.Resize(fyne.NewSquareSize(r.v.size))
	r.img.Move(fyne.NewPos((size.Width-r.v.size)/2, (size.Height-r.v.size)/2))
}

func (r *iconRenderer) MinSize() fyne.Size {
	return fyne.NewSquareSize(r.v.size)
}

// Refresh draws the icon as a bitmap (Raster), so that refreshing it — which
// a theme change, a hover and every page build do — does not have Fyne parse
// its SVG again. An icon that cannot be drawn so is handed to Fyne as the SVG.
func (r *iconRenderer) Refresh() {
	res := LineIcon(r.v.name, theme.Color(r.v.color), r.v.width)

	img, err := Raster(res.Name(), res.Content(), PixelSide(r.v.size))
	if err != nil {
		r.img.Image = nil
		r.img.Resource = res
		r.img.Refresh()

		return
	}

	r.img.Resource = nil
	r.img.Image = img
	r.img.Refresh()
}

func (r *iconRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.img}
}

func (r *iconRenderer) Destroy() {
	// Nothing to release.
}
