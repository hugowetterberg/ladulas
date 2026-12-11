package appui

import (
	"fmt"
	"image/color"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// Names of icons used in more than one place.
const (
	iconChevronRight = "chevron-right"
	iconChevronDown  = "chevron-down"
	iconSync         = "sync"
)

// Line icons, drawn with a stroke as in the design rather than Fyne's
// filled Material icons. Fyne recolours an SVG's fill only, so these are
// rendered in the colour asked for, and drawn again when the theme
// changes (see iconView and UI.retheme).
var iconPaths = map[string]string{
	"home": `<path d="M3 11l9-7 9 7v9a1 1 0 0 1-1 1h-5v-6H9v6H4a1 1 0 0 1-1-1z"/>`,
	"settings": `<circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.7 1.7 0 0 0 .3 1.8l.1.1a2 2 0 1 1-2.8 ` +
		`2.8l-.1-.1a1.7 1.7 0 0 0-1.8-.3 1.7 1.7 0 0 0-1 1.5V21a2 2 0 1 1-4 0v-.1a1.7 1.7 0 0 ` +
		`0-1.1-1.5 1.7 1.7 0 0 0-1.8.3l-.1.1a2 2 0 1 1-2.8-2.8l.1-.1a1.7 1.7 0 0 0 .3-1.8 1.7 1.7 ` +
		`0 0 0-1.5-1H3a2 2 0 1 1 0-4h.1a1.7 1.7 0 0 0 1.5-1.1 1.7 1.7 0 0 0-.3-1.8l-.1-.1a2 2 0 1 ` +
		`1 2.8-2.8l.1.1a1.7 1.7 0 0 0 1.8.3H9a1.7 1.7 0 0 0 1-1.5V3a2 2 0 1 1 4 0v.1a1.7 1.7 0 0 0 ` +
		`1 1.5 1.7 1.7 0 0 0 1.8-.3l.1-.1a2 2 0 1 1 2.8 2.8l-.1.1a1.7 1.7 0 0 0-.3 1.8V9a1.7 1.7 0 ` +
		`0 0 1.5 1H21a2 2 0 1 1 0 4h-.1a1.7 1.7 0 0 0-1.5 1z"/>`,
	iconChevronRight: `<path d="M9 6l6 6-6 6"/>`,
	iconChevronDown:  `<path d="M6 9l6 6 6-6"/>`,
	"chevron-up":     `<path d="M6 15l6-6 6 6"/>`,
	"history":        `<path d="M3 12a9 9 0 1 0 3-6.7L3 8"/><path d="M3 3v5h5"/><path d="M12 7v5l3 2"/>`,
	"more":           `<circle cx="5" cy="12" r="1.2"/><circle cx="12" cy="12" r="1.2"/><circle cx="19" cy="12" r="1.2"/>`,
	"plus":           `<path d="M12 5v14M5 12h14"/>`,
	"monitor":        `<rect x="3" y="4" width="18" height="12" rx="2"/><path d="M8 20h8M12 16v4"/>`,
	"copy":           `<rect x="9" y="9" width="12" height="12" rx="2"/><path d="M5 15V5a2 2 0 0 1 2-2h10"/>`,
	"check":          `<path d="M5 12l5 5 9-10"/>`,
	"arrow-down":     `<path d="M12 5v14M6 13l6 6 6-6"/>`,
	"arrow-up":       `<path d="M12 19V5M6 11l6-6 6 6"/>`,
	"alert":          `<path d="M12 3l9.5 17h-19z"/><path d="M12 10v4M12 17.5v.01"/>`,
	iconSync: `<path d="M20 11a8 8 0 0 0-14.3-4.9L4 8"/><path d="M4 3v5h5"/>` +
		`<path d="M4 13a8 8 0 0 0 14.3 4.9L20 16"/><path d="M20 21v-5h-5"/>`,
}

// lineIcon is an icon in a colour, at a stroke width.
func lineIcon(name string, c color.Color, width float32) fyne.Resource {
	r, g, b, a := c.RGBA()
	hex := fmt.Sprintf("#%02x%02x%02x", r>>8, g>>8, b>>8)
	opacity := float64(a) / 0xffff

	svg := fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" fill="none" `+
		`stroke="%s" stroke-opacity="%.3f" stroke-width="%.2f" stroke-linecap="round" `+
		`stroke-linejoin="round">%s</svg>`, hex, opacity, width, iconPaths[name])

	// The name carries the colour, so Fyne's image cache tells them apart.
	return fyne.NewStaticResource(fmt.Sprintf("ladulas-sync-%s-%s-%.0f-%.1f.svg", name, hex[1:], opacity*100, width),
		[]byte(svg))
}

// themedIcon is an icon in a theme colour, as the theme is now.
func themedIcon(name string, c fyne.ThemeColorName) fyne.Resource {
	return lineIcon(name, theme.Color(c), 2)
}

// iconView is an icon that follows the theme: it is drawn again in the
// theme's colour whenever it is refreshed.
type iconView struct {
	widget.BaseWidget

	name  string
	color fyne.ThemeColorName
	size  float32
	width float32
}

func newIconView(name string, c fyne.ThemeColorName, size float32) *iconView {
	v := iconView{name: name, color: c, size: size, width: 2}
	v.ExtendBaseWidget(&v)

	return &v
}

// set changes the icon and its colour.
func (v *iconView) set(name string, c fyne.ThemeColorName) {
	if v.name == name && v.color == c {
		return
	}

	v.name, v.color = name, c
	v.Refresh()
}

// CreateRenderer implements fyne.Widget.
func (v *iconView) CreateRenderer() fyne.WidgetRenderer {
	r := iconRenderer{v: v, img: canvas.NewImageFromResource(nil)}
	r.img.FillMode = canvas.ImageFillContain
	r.Refresh()

	return &r
}

type iconRenderer struct {
	v   *iconView
	img *canvas.Image
}

func (r *iconRenderer) Layout(size fyne.Size) {
	r.img.Resize(fyne.NewSquareSize(r.v.size))
	r.img.Move(fyne.NewPos((size.Width-r.v.size)/2, (size.Height-r.v.size)/2))
}

func (r *iconRenderer) MinSize() fyne.Size {
	return fyne.NewSquareSize(r.v.size)
}

func (r *iconRenderer) Refresh() {
	r.img.Resource = lineIcon(r.v.name, theme.Color(r.v.color), r.v.width)
	r.img.Refresh()
}

func (r *iconRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.img}
}

func (r *iconRenderer) Destroy() {}
