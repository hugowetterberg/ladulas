package kit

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
	// Desktop is the desktop's shade as the window works it out, which
	// AppearanceAuto follows when it is known. Fyne's own reading is the
	// portal's color-scheme alone, which a desktop with a dark GTK theme
	// often leaves unset, so a window following only that drew itself
	// light on a dark desktop.
	Desktop Shade
}

// Shade is whether the desktop is light or dark, or that nobody has said.
type Shade int

// The shades.
const (
	ShadeUnknown Shade = iota
	ShadeLight
	ShadeDark
)

// ShadeOf is a shade from a dark-or-not answer.
func ShadeOf(dark bool) Shade {
	if dark {
		return ShadeDark
	}

	return ShadeLight
}

// Appearance is whether the app is light, dark, or follows the desktop.
type Appearance string

// The appearances, as the preference stores them.
const (
	AppearanceAuto  Appearance = "auto"
	AppearanceLight Appearance = "light"
	AppearanceDark  Appearance = "dark"
)

// PrefAppearance is the preference the appearance is kept under.
const PrefAppearance = "appearance"

// SavedAppearance is the appearance chosen last, automatic at first or
// when the preference holds something unknown.
func SavedAppearance(a fyne.App) Appearance {
	ap := Appearance(a.Preferences().StringWithFallback(PrefAppearance, string(AppearanceAuto)))

	switch ap {
	case AppearanceAuto, AppearanceLight, AppearanceDark:
		return ap
	}

	return AppearanceAuto
}

// SetAppearance keeps an appearance and redraws the app in it, with
// desktop as the shade an automatic appearance follows.
func SetAppearance(a fyne.App, ap Appearance, desktop Shade) {
	a.Preferences().SetString(PrefAppearance, string(ap))
	a.Settings().SetTheme(Theme{Appearance: ap, Desktop: desktop})
}

// variant is the variant to draw, given the desktop's.
func (t Theme) variant(desktop fyne.ThemeVariant) fyne.ThemeVariant {
	switch t.Appearance {
	case AppearanceLight:
		return theme.VariantLight
	case AppearanceDark:
		return theme.VariantDark
	case AppearanceAuto:
	}

	switch t.Desktop {
	case ShadeLight:
		return theme.VariantLight
	case ShadeDark:
		return theme.VariantDark
	case ShadeUnknown:
	}

	return desktop
}

var _ fyne.Theme = Theme{}

// Colours shared by the theme and the status dots. They are read-only.
var (
	ColorAccent = color.NRGBA{R: 0x24, G: 0x57, B: 0xd6, A: 0xff}
	ColorGood   = color.NRGBA{R: 0x1f, G: 0x8a, B: 0x4c, A: 0xff}
	ColorWarn   = color.NRGBA{R: 0xc2, G: 0x6a, B: 0x0a, A: 0xff}
	ColorBad    = color.NRGBA{R: 0xd0, G: 0x30, B: 0x30, A: 0xff}
	ColorIdle   = color.NRGBA{R: 0x9a, G: 0xa1, B: 0xab, A: 0xff}

	// ColorFocus is the theme's focus colour: the accent as a wash, not
	// the accent. Fyne fills with it rather than outlining — a focused
	// stock button, a select, a radio's circle, a menu's item — so the
	// solid accent this once was turned a focused Deny blue under its
	// red label and a focused hour picker blue under its dark number.
	// The kit's own controls draw focus as a ring in the accent
	// (ColorNamePrimary), and an entry's focused border is the accent
	// too, so neither is changed by it.
	ColorFocus = color.NRGBA{R: 0x24, G: 0x57, B: 0xd6, A: 0x40}
)

// The kit's own colour names, beside Fyne's.
const (
	// ColorNameBorder outlines panels and divides the sidebar from the
	// page; Fyne's separator colour divides the rows inside a panel.
	ColorNameBorder fyne.ThemeColorName = "ladulasBorder"
	// ColorNameSidebar is the sidebar's background.
	ColorNameSidebar fyne.ThemeColorName = "ladulasSidebar"
	// ColorNameNavSelected and ColorNameNavSelectedText draw the sidebar
	// entry that is on screen: its tint, and its text and icon.
	ColorNameNavSelected     fyne.ThemeColorName = "ladulasNavSelected"
	ColorNameNavSelectedText fyne.ThemeColorName = "ladulasNavSelectedText"
	// ColorNameBadge and ColorNameBadgeText draw a count pill.
	ColorNameBadge     fyne.ThemeColorName = "ladulasBadge"
	ColorNameBadgeText fyne.ThemeColorName = "ladulasBadgeText"
	// ColorNameTint is a light wash of the accent, behind what is
	// selected in a list.
	ColorNameTint fyne.ThemeColorName = "ladulasTint"
	// ColorNameToast is the toast's background; its text is white.
	ColorNameToast fyne.ThemeColorName = "ladulasToast"
	// ColorNameGoodTint is a wash behind a good state, such as an
	// all-well check.
	ColorNameGoodTint fyne.ThemeColorName = "ladulasGoodTint"

	// The notices: a tinted panel, its edge and its words, for a good
	// state, a warning and a danger. They are mixed from the variant's
	// success, warning and error colours, so that both appearances get
	// a set that reads.
	ColorNameGoodText     fyne.ThemeColorName = "ladulasGoodText"
	ColorNameWarnTint     fyne.ThemeColorName = "ladulasWarnTint"
	ColorNameWarnBorder   fyne.ThemeColorName = "ladulasWarnBorder"
	ColorNameWarnText     fyne.ThemeColorName = "ladulasWarnText"
	ColorNameDangerTint   fyne.ThemeColorName = "ladulasDangerTint"
	ColorNameDangerBorder fyne.ThemeColorName = "ladulasDangerBorder"
	ColorNameDangerText   fyne.ThemeColorName = "ladulasDangerText"
)

func rgb(hex uint32) color.NRGBA {
	return color.NRGBA{
		R: uint8(hex >> 16), G: uint8(hex >> 8), B: uint8(hex), A: 0xff,
	}
}

var lightColors = map[fyne.ThemeColorName]color.Color{
	theme.ColorNameBackground: color.White,
	// A button is filled, a shade darker than the sidebar, so that one on
	// a white card or on the sidebar reads as something to press. It was
	// the card's own white, and every ordinary button read as a line of
	// text.
	theme.ColorNameButton:            rgb(0xebedf0),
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
	theme.ColorNameSuccess:           ColorGood,
	theme.ColorNameWarning:           ColorWarn,
	theme.ColorNameError:             ColorBad,
	ColorNameBorder:                  rgb(0xe4e6ea),
	ColorNameSidebar:                 rgb(0xf4f5f7),
	ColorNameNavSelected:             rgb(0xe3e9f9),
	ColorNameNavSelectedText:         rgb(0x1a44ad),
	ColorNameBadge:                   rgb(0xfbebd7),
	ColorNameBadgeText:               rgb(0x8a4a06),
	ColorNameTint:                    rgb(0xf1f5fe),
	ColorNameToast:                   rgb(0x1f2328),
	ColorNameGoodTint:                rgb(0xe6f4ec),
}

var darkColors = map[fyne.ThemeColorName]color.Color{
	theme.ColorNameBackground:        rgb(0x17191c),
	theme.ColorNameButton:            rgb(0x2c3035),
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
	ColorNameBorder:                  rgb(0x2e3237),
	ColorNameSidebar:                 rgb(0x1d2023),
	ColorNameNavSelected:             rgb(0x22314f),
	ColorNameNavSelectedText:         rgb(0xa9c1ff),
	ColorNameBadge:                   rgb(0x4a3214),
	ColorNameBadgeText:               rgb(0xf3c58e),
	ColorNameTint:                    rgb(0x1e2a44),
	ColorNameToast:                   rgb(0x2c3138),
	ColorNameGoodTint:                rgb(0x173524),
}

// Color implements fyne.Theme.
func (t Theme) Color(n fyne.ThemeColorName, v fyne.ThemeVariant) color.Color {
	v = t.variant(v)

	switch n {
	case theme.ColorNamePrimary, theme.ColorNameHyperlink:
		return ColorAccent
	case theme.ColorNameFocus:
		return ColorFocus
	}

	colors := lightColors
	if v == theme.VariantDark {
		colors = darkColors
	}

	if c, ok := colors[n]; ok {
		return c
	}

	if c, ok := noticeColor(colors, n); ok {
		return c
	}

	return theme.DefaultTheme().Color(n, v)
}

// noticeColor is one of the notice colours, mixed from a variant's own.
func noticeColor(colors map[fyne.ThemeColorName]color.Color, n fyne.ThemeColorName) (color.Color, bool) {
	bg, fg := colors[theme.ColorNameBackground], colors[theme.ColorNameForeground]

	tint := func(base fyne.ThemeColorName, w float32) color.Color {
		return Mix(colors[base], bg, w)
	}

	words := func(base fyne.ThemeColorName) color.Color {
		return Mix(colors[base], fg, 0.45)
	}

	switch n {
	case ColorNameGoodText:
		return words(theme.ColorNameSuccess), true
	case ColorNameWarnTint:
		return tint(theme.ColorNameWarning, 0.9), true
	case ColorNameWarnBorder:
		return tint(theme.ColorNameWarning, 0.68), true
	case ColorNameWarnText:
		return words(theme.ColorNameWarning), true
	case ColorNameDangerTint:
		return tint(theme.ColorNameError, 0.9), true
	case ColorNameDangerBorder:
		return tint(theme.ColorNameError, 0.68), true
	case ColorNameDangerText:
		return words(theme.ColorNameError), true
	}

	return nil, false
}

// Font implements fyne.Theme.
func (Theme) Font(s fyne.TextStyle) fyne.Resource {
	return theme.DefaultTheme().Font(s)
}

// Icon implements fyne.Theme. The trees' and the selects' arrows are the
// design's chevrons; the rest are Fyne's.
func (t Theme) Icon(n fyne.ThemeIconName) fyne.Resource {
	var name string

	switch n {
	case theme.IconNameNavigateNext:
		name = IconChevronRight
	case theme.IconNameMoveDown, theme.IconNameArrowDropDown:
		name = IconChevronDown
	case theme.IconNameArrowDropUp:
		name = IconChevronUp
	default:
		return theme.DefaultTheme().Icon(n)
	}

	v := theme.VariantLight
	if a := fyne.CurrentApp(); a != nil {
		v = a.Settings().ThemeVariant()
	}

	return LineIcon(name, t.Color(theme.ColorNamePlaceHolder, v), 2)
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

// The status dots' size and the width of a dot's ring.
const (
	DotSize = 12
	DotRing = 2.5
)

// RestFill fills the dot of something resting: a grey that stands apart
// from the rings in the light and the dark variant alike.
func RestFill() color.Color {
	return theme.Color(theme.ColorNameInputBorder)
}

// Dot is a status dot of a colour.
func Dot(c color.Color) fyne.CanvasObject {
	return RingDot(c, c)
}

// RingDot is a status dot with a fill and a ring.
func RingDot(fill, ring color.Color) fyne.CanvasObject {
	circle := canvas.NewCircle(fill)
	circle.StrokeColor = ring
	circle.StrokeWidth = DotRing

	return container.NewCenter(container.NewGridWrap(fyne.NewSize(DotSize, DotSize), circle))
}

// Panel draws a rounded, bordered box round content.
func Panel(content fyne.CanvasObject) fyne.CanvasObject {
	bg := NewSurface(theme.ColorNameBackground, ColorNameBorder, 12)

	return container.NewStack(bg, container.NewPadded(content))
}

// Banner is a panel tinted to ask for attention. The tint is
// see-through, so it works on light and dark alike.
func Banner(content fyne.CanvasObject) fyne.CanvasObject {
	bg := canvas.NewRectangle(color.NRGBA{R: 0xc2, G: 0x6a, B: 0x0a, A: 0x1a})
	bg.CornerRadius = 12
	bg.StrokeColor = color.NRGBA{R: 0xc2, G: 0x6a, B: 0x0a, A: 0x55}
	bg.StrokeWidth = 1

	return container.NewStack(bg, container.NewPadded(content))
}

// Surface is a rounded rectangle in theme colours. Unlike a bare
// rectangle it is a widget, so it takes the new colours when the theme
// changes.
type Surface struct {
	widget.BaseWidget

	fill, stroke fyne.ThemeColorName
	radius       float32
}

// NewSurface makes a surface; an empty stroke draws no border.
func NewSurface(fill, stroke fyne.ThemeColorName, radius float32) *Surface {
	s := Surface{fill: fill, stroke: stroke, radius: radius}
	s.ExtendBaseWidget(&s)

	return &s
}

// CreateRenderer implements fyne.Widget.
func (s *Surface) CreateRenderer() fyne.WidgetRenderer {
	r := surfaceRenderer{s: s, rect: canvas.NewRectangle(color.Transparent)}
	r.Refresh()

	return &r
}

type surfaceRenderer struct {
	s    *Surface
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

func (r *surfaceRenderer) Destroy() {
	// Nothing to release.
}

// DotView is a status dot whose colours can change.
type DotView struct {
	widget.BaseWidget

	circle *canvas.Circle
}

// NewDotView makes a dot in the idle grey.
func NewDotView() *DotView {
	d := DotView{circle: canvas.NewCircle(ColorIdle)}
	d.circle.StrokeColor = ColorIdle
	d.circle.StrokeWidth = DotRing
	d.ExtendBaseWidget(&d)

	return &d
}

// Set colours the dot. Call it on the UI goroutine.
func (d *DotView) Set(fill, ring color.Color) {
	d.circle.FillColor, d.circle.StrokeColor = fill, ring
	d.circle.Refresh()
}

// Colors is the dot's fill and ring.
func (d *DotView) Colors() (fill, ring color.Color) {
	return d.circle.FillColor, d.circle.StrokeColor
}

// CreateRenderer implements fyne.Widget.
func (d *DotView) CreateRenderer() fyne.WidgetRenderer {
	return widget.NewSimpleRenderer(container.NewCenter(
		container.NewGridWrap(fyne.NewSquareSize(DotSize), d.circle)))
}
