package appui

import (
	"image/color"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
)

// Theme is the app's look: the default theme's fonts and icons, a blue
// accent, softer corners, and a little more room. Its light variant is
// tuned; the dark one keeps Fyne's colours apart from the accent. Its
// Appearance picks light or dark, or follows the desktop.
type Theme struct {
	Appearance Appearance
}

// Appearance is whether the app is light, dark, or follows the desktop.
type Appearance string

// The appearances, as the preference stores them.
const (
	AppearanceAuto  Appearance = "auto"
	AppearanceLight Appearance = "light"
	AppearanceDark  Appearance = "dark"
)

// prefAppearance is the preference the appearance is kept under.
const prefAppearance = "appearance"

// variant is the variant to draw, given the desktop's.
func (t Theme) variant(desktop fyne.ThemeVariant) fyne.ThemeVariant {
	switch t.Appearance {
	case AppearanceLight:
		return theme.VariantLight
	case AppearanceDark:
		return theme.VariantDark
	case AppearanceAuto:
	}

	return desktop
}

var _ fyne.Theme = Theme{}

// Colours shared by the theme and the status dots.
var (
	colorAccent = color.NRGBA{R: 0x24, G: 0x57, B: 0xd6, A: 0xff}
	colorGood   = color.NRGBA{R: 0x1f, G: 0x8a, B: 0x4c, A: 0xff}
	colorWarn   = color.NRGBA{R: 0xc2, G: 0x6a, B: 0x0a, A: 0xff}
	colorBad    = color.NRGBA{R: 0xd0, G: 0x30, B: 0x30, A: 0xff}
	colorIdle   = color.NRGBA{R: 0x9a, G: 0xa1, B: 0xab, A: 0xff}
)

// The app's own colour names, beside Fyne's.
const (
	// colorNameBorder outlines panels and divides the sidebar from the
	// page; Fyne's separator colour divides the rows inside a panel.
	colorNameBorder fyne.ThemeColorName = "psyncBorder"
	// colorNameSidebar is the sidebar's background.
	colorNameSidebar fyne.ThemeColorName = "psyncSidebar"
	// colorNameNavSelected and colorNameNavRing draw the sidebar entry
	// that is on screen.
	colorNameNavSelected fyne.ThemeColorName = "psyncNavSelected"
	colorNameNavRing     fyne.ThemeColorName = "psyncNavRing"
	// colorNameBadge and colorNameBadgeText draw a count pill.
	colorNameBadge     fyne.ThemeColorName = "psyncBadge"
	colorNameBadgeText fyne.ThemeColorName = "psyncBadgeText"
	// colorNameTint is a light wash of the accent, behind what is
	// selected in a list.
	colorNameTint fyne.ThemeColorName = "psyncTint"
	// colorNameToast is the toast's background; its text is white.
	colorNameToast fyne.ThemeColorName = "psyncToast"
	// colorNameGoodTint is the wash behind the in-sync check on Home.
	colorNameGoodTint fyne.ThemeColorName = "psyncGoodTint"
)

func rgb(hex uint32) color.NRGBA {
	return color.NRGBA{
		R: uint8(hex >> 16), G: uint8(hex >> 8), B: uint8(hex), A: 0xff, //nolint:gosec // The bytes of a colour literal.
	}
}

var lightColors = map[fyne.ThemeColorName]color.Color{
	theme.ColorNameBackground:        color.White,
	theme.ColorNameButton:            color.White,
	theme.ColorNameForeground:        rgb(0x1a1d21),
	theme.ColorNamePlaceHolder:       rgb(0x5f6670),
	theme.ColorNameDisabled:          rgb(0x5f6670),
	theme.ColorNameInputBackground:   color.White,
	theme.ColorNameInputBorder:       rgb(0xd5d9de),
	theme.ColorNameSeparator:         rgb(0xeef0f2),
	theme.ColorNameHover:             color.NRGBA{R: 0x1a, G: 0x1d, B: 0x21, A: 0x0b},
	theme.ColorNamePressed:           color.NRGBA{R: 0x1a, G: 0x1d, B: 0x21, A: 0x14},
	theme.ColorNameSelection:         color.NRGBA{R: 0x24, G: 0x57, B: 0xd6, A: 0x1a},
	theme.ColorNameMenuBackground:    color.White,
	theme.ColorNameOverlayBackground: color.White,
	theme.ColorNameHeaderBackground:  rgb(0xf4f5f7),
	theme.ColorNameShadow:            color.NRGBA{A: 0x22},
	theme.ColorNameSuccess:           colorGood,
	theme.ColorNameWarning:           colorWarn,
	theme.ColorNameError:             colorBad,
	colorNameBorder:                  rgb(0xe4e6ea),
	colorNameSidebar:                 rgb(0xf4f5f7),
	colorNameNavSelected:             color.White,
	colorNameNavRing:                 rgb(0xe1e4e8),
	colorNameBadge:                   rgb(0xfbebd7),
	colorNameBadgeText:               rgb(0x8a4a06),
	colorNameTint:                    rgb(0xf1f5fe),
	colorNameToast:                   rgb(0x1f2328),
	colorNameGoodTint:                rgb(0xe6f4ec),
}

var darkColors = map[fyne.ThemeColorName]color.Color{
	theme.ColorNameBackground:        rgb(0x17191c),
	theme.ColorNameButton:            rgb(0x17191c),
	theme.ColorNameForeground:        rgb(0xe8eaed),
	theme.ColorNamePlaceHolder:       rgb(0x9aa1ab),
	theme.ColorNameDisabled:          rgb(0x9aa1ab),
	theme.ColorNameInputBackground:   rgb(0x1f2226),
	theme.ColorNameInputBorder:       rgb(0x3a3e44),
	theme.ColorNameSeparator:         rgb(0x26292d),
	theme.ColorNameHover:             color.NRGBA{R: 0xff, G: 0xff, B: 0xff, A: 0x0d},
	theme.ColorNamePressed:           color.NRGBA{R: 0xff, G: 0xff, B: 0xff, A: 0x18},
	theme.ColorNameSelection:         color.NRGBA{R: 0x4c, G: 0x7d, B: 0xf0, A: 0x33},
	theme.ColorNameMenuBackground:    rgb(0x1f2226),
	theme.ColorNameOverlayBackground: rgb(0x1f2226),
	theme.ColorNameHeaderBackground:  rgb(0x1d2023),
	theme.ColorNameShadow:            color.NRGBA{A: 0x55},
	theme.ColorNameSuccess:           rgb(0x3fb871),
	theme.ColorNameWarning:           rgb(0xe08a2e),
	theme.ColorNameError:             rgb(0xf05252),
	colorNameBorder:                  rgb(0x2e3237),
	colorNameSidebar:                 rgb(0x1d2023),
	colorNameNavSelected:             rgb(0x2a2e33),
	colorNameNavRing:                 rgb(0x383c42),
	colorNameBadge:                   rgb(0x4a3214),
	colorNameBadgeText:               rgb(0xf3c58e),
	colorNameTint:                    rgb(0x1e2a44),
	colorNameToast:                   rgb(0x2c3138),
	colorNameGoodTint:                rgb(0x173524),
}

// Color implements fyne.Theme.
func (t Theme) Color(n fyne.ThemeColorName, v fyne.ThemeVariant) color.Color {
	v = t.variant(v)

	if n == theme.ColorNamePrimary || n == theme.ColorNameFocus || n == theme.ColorNameHyperlink {
		return colorAccent
	}

	colors := lightColors
	if v == theme.VariantDark {
		colors = darkColors
	}

	if c, ok := colors[n]; ok {
		return c
	}

	return theme.DefaultTheme().Color(n, v)
}

// Font implements fyne.Theme.
func (Theme) Font(s fyne.TextStyle) fyne.Resource {
	return theme.DefaultTheme().Font(s)
}

// Icon implements fyne.Theme. The tree's and the selects' arrows are the
// design's chevrons; the rest are Fyne's.
func (t Theme) Icon(n fyne.ThemeIconName) fyne.Resource {
	var name string

	switch n {
	case theme.IconNameNavigateNext:
		name = iconChevronRight
	case theme.IconNameMoveDown, theme.IconNameArrowDropDown:
		name = iconChevronDown
	case theme.IconNameArrowDropUp:
		name = "chevron-up"
	default:
		return theme.DefaultTheme().Icon(n)
	}

	v := theme.VariantLight
	if a := fyne.CurrentApp(); a != nil {
		v = a.Settings().ThemeVariant()
	}

	return lineIcon(name, t.Color(theme.ColorNamePlaceHolder, v), 2)
}

// Size implements fyne.Theme. The sizes are the design's: 13 px text,
// 32 px controls, 8 px corners on controls and 12 on panels.
func (Theme) Size(n fyne.ThemeSizeName) float32 {
	switch n {
	case theme.SizeNameText:
		return 13
	case theme.SizeNameCaptionText:
		return 11
	case theme.SizeNameHeadingText:
		return 24
	case theme.SizeNameSubHeadingText:
		return 15
	case theme.SizeNameInnerPadding:
		return 8
	case theme.SizeNameInlineIcon:
		return 16
	case theme.SizeNameSeparatorThickness:
		return 1
	case theme.SizeNameInputBorder:
		return 1
	case theme.SizeNameInputRadius, theme.SizeNameButtonRadius, theme.SizeNameSelectionRadius:
		return 8
	case theme.SizeNameCardRadius, theme.SizeNameDialogRadius, theme.SizeNamePopupRadius,
		theme.SizeNameMenuRadius:
		return 12
	}

	return theme.DefaultTheme().Size(n)
}

// The status dots' size and the width of a project dot's ring.
const (
	dotSize = 12
	dotRing = 2.5
)

// restFill fills the dot of a resting project: a grey that stands apart
// from the rings in the light and the dark variant alike.
func restFill() color.Color {
	return theme.Color(theme.ColorNameInputBorder)
}

// dot is a status dot of a colour.
func dot(c color.Color) fyne.CanvasObject {
	return ringDot(c, c)
}

// ringDot is a status dot with a fill and a ring.
func ringDot(fill, ring color.Color) fyne.CanvasObject {
	circle := canvas.NewCircle(fill)
	circle.StrokeColor = ring
	circle.StrokeWidth = dotRing

	return container.NewCenter(container.NewGridWrap(fyne.NewSize(dotSize, dotSize), circle))
}

// panel draws a rounded, bordered box round content.
func panel(content fyne.CanvasObject) fyne.CanvasObject {
	bg := newSurface(theme.ColorNameBackground, colorNameBorder, 12)

	return container.NewStack(bg, container.NewPadded(content))
}

// banner is a panel tinted to ask for attention. The tint is see-through,
// so it works on light and dark alike.
func banner(content fyne.CanvasObject) fyne.CanvasObject {
	bg := canvas.NewRectangle(color.NRGBA{R: 0xc2, G: 0x6a, B: 0x0a, A: 0x1a})
	bg.CornerRadius = 12
	bg.StrokeColor = color.NRGBA{R: 0xc2, G: 0x6a, B: 0x0a, A: 0x55}
	bg.StrokeWidth = 1

	return container.NewStack(bg, container.NewPadded(content))
}

// surface is a rounded rectangle in theme colours. Unlike a bare
// rectangle it is a widget, so it takes the new colours when the theme
// changes.
type surface struct {
	widget.BaseWidget

	fill, stroke fyne.ThemeColorName
	radius       float32
}

// newSurface makes a surface; an empty stroke draws no border.
func newSurface(fill, stroke fyne.ThemeColorName, radius float32) *surface {
	s := surface{fill: fill, stroke: stroke, radius: radius}
	s.ExtendBaseWidget(&s)

	return &s
}

// CreateRenderer implements fyne.Widget.
func (s *surface) CreateRenderer() fyne.WidgetRenderer {
	r := surfaceRenderer{s: s, rect: canvas.NewRectangle(color.Transparent)}
	r.Refresh()

	return &r
}

type surfaceRenderer struct {
	s    *surface
	rect *canvas.Rectangle
}

func (r *surfaceRenderer) Layout(size fyne.Size) {
	r.rect.Resize(size)
}

func (r *surfaceRenderer) MinSize() fyne.Size {
	return fyne.NewSize(0, 0)
}

func (r *surfaceRenderer) Refresh() {
	r.rect.FillColor = theme.Color(r.s.fill)
	r.rect.CornerRadius = r.s.radius

	if r.s.stroke != "" {
		r.rect.StrokeColor = theme.Color(r.s.stroke)
		r.rect.StrokeWidth = 1
	}

	r.rect.Refresh()
}

func (r *surfaceRenderer) Objects() []fyne.CanvasObject {
	return []fyne.CanvasObject{r.rect}
}

func (r *surfaceRenderer) Destroy() {}

// dotView is a status dot whose colours can change.
type dotView struct {
	widget.BaseWidget

	circle *canvas.Circle
}

func newDotView() *dotView {
	d := dotView{circle: canvas.NewCircle(colorIdle)}
	d.circle.StrokeWidth = dotRing
	d.ExtendBaseWidget(&d)

	return &d
}

// set colours the dot.
func (d *dotView) set(fill, ring color.Color) {
	d.circle.FillColor, d.circle.StrokeColor = fill, ring
	d.circle.Refresh()
}

// CreateRenderer implements fyne.Widget.
func (d *dotView) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(container.NewCenter(
		container.NewGridWrap(fyne.NewSquareSize(dotSize), d.circle)))
}
