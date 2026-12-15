package kit_test

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/theme"
	"fyne.io/fyne/v2/widget"
	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
)

// serial runs functions one at a time. Fyne's test driver runs fyne.Do
// on the calling goroutine, where the real one runs it on the UI
// goroutine, so a test that has a timer touch the window serialises the
// timer's updates with its own interactions through this instead.
func serial() func(func()) {
	var mu sync.Mutex

	return func(f func()) {
		mu.Lock()
		defer mu.Unlock()

		f()
	}
}

func read[T any](onUI func(func()), f func() T) T {
	var out T

	onUI(func() {
		out = f()
	})

	return out
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()

	deadline := time.Now().Add(10 * time.Second)

	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting until %s", what)
		}

		time.Sleep(10 * time.Millisecond)
	}
}

// TestFitRow: a row that runs short of room gives up its quiet details
// before its name is cut short, keeps its buttons, and never overlaps.
func TestFitRow(t *testing.T) {
	_ = test.NewTempApp(t)

	name := kit.Bold("work-laptop")
	key := kit.Muted("ssh-ed25519")
	note := kit.Muted("2 requests waiting · 3 min ago")
	review := kit.NewButton("Review", kit.ButtonSecondary, nil)
	r := kit.Row([]fyne.CanvasObject{kit.Dot(kit.ColorWarn), name, key}, note, review)

	for _, width := range []float32{700, 420, 300, 200} {
		r.Resize(fyne.NewSize(width, 40))

		var shown []fyne.CanvasObject

		for _, o := range []fyne.CanvasObject{name, key, note, review} {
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

		if width == 700 && (!key.Visible() || !note.Visible()) {
			t.Error("700: something went though there is room")
		}

		if key.Visible() && !note.Visible() {
			t.Errorf("%v: the state went before the detail", width)
		}
	}

	if key.Visible() {
		t.Error("200: the detail is still shown")
	}
}

// TestFitRowShortForm: an item with a shorter form shows it before it is
// dropped.
func TestFitRowShortForm(t *testing.T) {
	_ = test.NewTempApp(t)

	name := kit.Bold("a name of some length")
	long := kit.Muted("approved twelve minutes ago")
	short := kit.Muted("12 min")
	r := kit.NewFitRow(
		kit.FitItem{Obj: name, Main: true},
		kit.FitItem{Obj: long, Alt: short, Prio: kit.PrioInfo, Right: true},
	)

	r.Resize(fyne.NewSize(800, 40))

	if !long.Visible() || short.Visible() {
		t.Error("800: the long form is not the one shown")
	}

	natural := kit.Bold("a name of some length").MinSize().Width
	r.Resize(fyne.NewSize(natural+short.MinSize().Width+theme.Padding()+4, 40))

	if long.Visible() || !short.Visible() {
		t.Error("narrow: the short form is not the one shown")
	}

	r.Resize(fyne.NewSize(60, 40))

	if long.Visible() || short.Visible() {
		t.Error("60: the item is still shown")
	}
}

// TestAdaptiveStacks: cards sit side by side on a wide page and stack on
// a narrow one.
func TestAdaptiveStacks(t *testing.T) {
	_ = test.NewTempApp(t)

	a, b := widget.NewLabel("Waiting requests"), widget.NewLabel("Paired instances")
	c := kit.NewAdaptive(nil, true, 24, 340, a, b)

	c.Resize(fyne.NewSize(1000, 100))

	if a.Position().Y != b.Position().Y || b.Position().X <= a.Position().X {
		t.Errorf("wide: %v and %v are not side by side", a.Position(), b.Position())
	}

	c.Resize(fyne.NewSize(500, 100))

	if b.Position().Y <= a.Position().Y || b.Position().X != 0 {
		t.Errorf("narrow: %v and %v are not stacked", a.Position(), b.Position())
	}
}

// TestRelayoutIsPerWindow: a layout that changes shape asks its own
// Relayout to lay the page out again, and no other. psync kept this in a
// package-level variable, which the last window built owned; two
// sections sharing one window, or two windows, would have crossed.
func TestRelayoutIsPerWindow(t *testing.T) {
	_ = test.NewTempApp(t)

	var first, second atomic.Int32

	r1, r2 := kit.NewRelayout(), kit.NewRelayout()

	c1 := kit.NewAdaptive(r1, true, 24, 340, widget.NewLabel("a"), widget.NewLabel("b"))
	c2 := kit.NewMetaColumn(r2, 130, 440, widget.NewLabel("12:04"), widget.NewLabel("approved"))

	// Before the window says what laying out again is, requests are
	// dropped rather than reaching anybody.
	c1.Resize(fyne.NewSize(500, 100))

	r1.Set(func() {
		first.Add(1)
	})
	r2.Set(func() {
		second.Add(1)
	})

	c1.Resize(fyne.NewSize(1000, 100))

	if first.Load() != 1 || second.Load() != 0 {
		t.Fatalf("after the cards went side by side: first %d, second %d", first.Load(), second.Load())
	}

	// The same shape again asks nothing.
	c1.Resize(fyne.NewSize(900, 100))

	if first.Load() != 1 {
		t.Fatalf("a layout that kept its shape asked %d times", first.Load())
	}

	c2.Resize(fyne.NewSize(300, 100))

	if first.Load() != 1 || second.Load() != 1 {
		t.Fatalf("after the note went above: first %d, second %d", first.Load(), second.Load())
	}

	// A nil Relayout is allowed and asks nothing.
	kit.NewMetaColumn(nil, 130, 440, widget.NewLabel("x"), widget.NewLabel("y")).
		Resize(fyne.NewSize(300, 100))
}

// TestMetaColumn: the note sits beside its text with room, and above it
// without.
func TestMetaColumn(t *testing.T) {
	_ = test.NewTempApp(t)

	meta, text := widget.NewLabel("12:04"), widget.NewLabel("approved a signature")
	c := kit.NewMetaColumn(nil, 130, 440, meta, text)

	c.Resize(fyne.NewSize(600, 60))

	if text.Position().X != 130 || text.Position().Y != 0 {
		t.Errorf("wide: the text is at %v", text.Position())
	}

	c.Resize(fyne.NewSize(300, 60))

	if text.Position().X != 0 || text.Position().Y <= 0 {
		t.Errorf("narrow: the text is at %v", text.Position())
	}
}

// TestPreferredAndShrinkable: preferred tells an adaptive row the width
// it would like; shrinkable asks for no more than it says.
func TestPreferredAndShrinkable(t *testing.T) {
	_ = test.NewTempApp(t)

	label := widget.NewLabel("x")
	p := kit.NewPreferred(300, label)

	if w := kit.PreferredWidth(p); w != 300 {
		t.Errorf("preferred width = %v, want 300", w)
	}

	if w := kit.PreferredWidth(label); w != label.MinSize().Width {
		t.Errorf("a bare label's preferred width = %v", w)
	}

	e := widget.NewEntry()
	e.SetPlaceHolder("a placeholder far wider than the room it is given")

	if w := kit.NewShrinkable(96, e).MinSize().Width; w != 96 {
		t.Errorf("shrinkable asks for %v, want 96", w)
	}
}

// TestAppearance: the appearance is kept in the preferences, and the
// theme draws dark and light differently whatever the desktop says.
func TestAppearance(t *testing.T) {
	a := test.NewTempApp(t)

	if ap := kit.SavedAppearance(a); ap != kit.AppearanceAuto {
		t.Fatalf("appearance at first = %q", ap)
	}

	kit.SetAppearance(a, kit.AppearanceDark, kit.ShadeUnknown)

	if ap := kit.SavedAppearance(a); ap != kit.AppearanceDark {
		t.Errorf("saved appearance = %q", ap)
	}

	th, ok := a.Settings().Theme().(kit.Theme)
	if !ok || th.Appearance != kit.AppearanceDark {
		t.Fatalf("theme = %#v", a.Settings().Theme())
	}

	dark := th.Color(theme.ColorNameBackground, theme.VariantLight)
	light := kit.Theme{Appearance: kit.AppearanceLight}.Color(theme.ColorNameBackground, theme.VariantDark)

	if dark == light {
		t.Error("dark and light draw the same background")
	}

	auto := kit.Theme{Appearance: kit.AppearanceAuto}

	if auto.Color(theme.ColorNameBackground, theme.VariantDark) != dark {
		t.Error("automatic does not follow a dark desktop")
	}

	// The shade the window worked out wins over Fyne's reading, which is
	// the portal's color-scheme alone.
	shaded := kit.Theme{Appearance: kit.AppearanceAuto, Desktop: kit.ShadeDark}
	if shaded.Color(theme.ColorNameBackground, theme.VariantLight) != dark {
		t.Error("automatic does not follow the worked-out dark shade")
	}

	lightShade := kit.Theme{Appearance: kit.AppearanceAuto, Desktop: kit.ShadeLight}
	if lightShade.Color(theme.ColorNameBackground, theme.VariantDark) != light {
		t.Error("automatic does not follow the worked-out light shade")
	}

	if auto.Color(kit.ColorNameBorder, theme.VariantLight) == auto.Color(kit.ColorNameBorder, theme.VariantDark) {
		t.Error("the kit's own colours are the same in both variants")
	}

	if auto.Color(theme.ColorNamePrimary, theme.VariantDark) != kit.ColorAccent {
		t.Error("the primary colour is not the accent")
	}

	// Fyne fills with the focus colour, so it is a wash: solid, it turned
	// a focused stock button or select into a primary one.
	for _, v := range []fyne.ThemeVariant{theme.VariantLight, theme.VariantDark} {
		_, _, _, a := auto.Color(theme.ColorNameFocus, v).RGBA()
		if a >= 0x8000 {
			t.Errorf("the focus colour is %v, a fill as heavy as the accent", auto.Color(theme.ColorNameFocus, v))
		}
	}

	a.Preferences().SetString(kit.PrefAppearance, "sepia")

	if ap := kit.SavedAppearance(a); ap != kit.AppearanceAuto {
		t.Errorf("an unknown appearance reads as %q", ap)
	}
}

// TestThemeIcons: the selects' and trees' arrows are the line chevrons,
// and the rest are Fyne's.
func TestThemeIcons(t *testing.T) {
	_ = test.NewTempApp(t)

	th := kit.Theme{}

	if r := th.Icon(theme.IconNameArrowDropDown); r == nil || r.Name() == theme.DefaultTheme().Icon(theme.IconNameArrowDropDown).Name() {
		t.Errorf("the drop-down arrow is %v", r)
	}

	if r := th.Icon(theme.IconNameDelete); r.Name() != theme.DefaultTheme().Icon(theme.IconNameDelete).Name() {
		t.Errorf("the delete icon is %v", r.Name())
	}
}

// TestSideSplit: the sidebar keeps to its bounds, leaves the page its
// room, and a drag is kept in the preferences for the next window.
func TestSideSplit(t *testing.T) {
	a := test.NewTempApp(t)

	side, page := widget.NewLabel("sidebar"), widget.NewLabel("page")
	s := kit.NewSideSplit(a, side, page)

	w := test.NewWindow(s.Object())
	t.Cleanup(w.Close)
	w.Resize(fyne.NewSize(1000, 700))

	if got := s.SidebarWidth(); got != kit.SidebarWidth {
		t.Errorf("sidebar at first = %v, want %v", got, kit.SidebarWidth)
	}

	s.Drag(1000)

	if got := s.SidebarWidth(); got > kit.SidebarMax || got > 1000/3+1 {
		t.Errorf("dragged wide, the sidebar is %v", got)
	}

	s.Drag(-1000)

	if got := s.SidebarWidth(); got != kit.SidebarMin {
		t.Errorf("dragged narrow, the sidebar is %v, want %v", got, kit.SidebarMin)
	}

	s.Drag(60)

	kept := a.Preferences().Float(kit.PrefSidebarWidth)
	if kept != kit.SidebarMin+60 {
		t.Errorf("kept width = %v, want %v", kept, kit.SidebarMin+60)
	}

	if s.Trailing() != page {
		t.Error("the trailing side is not the page")
	}

	again := kit.NewSideSplit(a, widget.NewLabel("sidebar"), widget.NewLabel("page"))
	w2 := test.NewWindow(again.Object())
	t.Cleanup(w2.Close)
	w2.Resize(fyne.NewSize(1000, 700))

	if got := again.SidebarWidth(); got != kit.SidebarMin+60 {
		t.Errorf("a new split starts at %v, want the kept %v", got, kit.SidebarMin+60)
	}

	// A small window gives the page its room.
	w2.Resize(fyne.NewSize(kit.SidebarMin+kit.PageMin+10, 700))

	if got := again.Trailing().Size().Width; got < kit.PageMin {
		t.Errorf("the page has %v in a small window", got)
	}
}

// TestNavItem: an entry taps, shows its count and marks its page.
func TestNavItem(t *testing.T) {
	_ = test.NewTempApp(t)

	tapped := 0
	n := kit.NewNavItem(kit.IconHome, "Home", func() {
		tapped++
	})

	w := test.NewWindow(n)
	t.Cleanup(w.Close)

	test.Tap(n)

	if tapped != 1 {
		t.Errorf("tapped %d times", tapped)
	}

	if h := n.MinSize().Height; h != 32 {
		t.Errorf("height = %v, want 32", h)
	}

	n.SetBadge("3")
	n.SetSelected(true)
	n.SetText("Home ")

	if n.Badge() != "3" || !n.Selected() || n.Text() != "Home " {
		t.Errorf("badge %q, selected %v, text %q", n.Badge(), n.Selected(), n.Text())
	}
}

// TestPill: an empty pill takes no room; a count does.
func TestPill(t *testing.T) {
	_ = test.NewTempApp(t)

	p := kit.NewPill("")
	w := test.NewWindow(p)
	t.Cleanup(w.Close)

	if m := p.MinSize(); m.Width != 0 || m.Height != 0 {
		t.Errorf("empty pill = %v", m)
	}

	p.Set("12")

	if m := p.MinSize(); m.Width <= 0 || m.Height <= 0 || p.Text() != "12" {
		t.Errorf("pill %q = %v", p.Text(), m)
	}
}

// TestIcons: every named icon has a drawing, its resource is told apart
// by colour, and an icon view changes with Set.
func TestIcons(t *testing.T) {
	_ = test.NewTempApp(t)

	names := []string{
		kit.IconHome, kit.IconSettings, kit.IconChevronRight, kit.IconChevronDown,
		kit.IconChevronUp, kit.IconHistory, kit.IconMore, kit.IconPlus, kit.IconMonitor,
		kit.IconCopy, kit.IconCheck, kit.IconArrowDown, kit.IconArrowUp, kit.IconAlert,
		kit.IconSync, kit.IconKey, kit.IconLock,
	}

	for _, n := range names {
		if !kit.HasIcon(n) {
			t.Errorf("%s has no drawing", n)
		}
	}

	if kit.HasIcon("nonesuch") {
		t.Error("an unknown name has a drawing")
	}

	a, b := kit.LineIcon(kit.IconHome, kit.ColorGood, 2), kit.LineIcon(kit.IconHome, kit.ColorBad, 2)
	if a.Name() == b.Name() {
		t.Error("two colours share a cache name")
	}

	v := kit.NewIconView(kit.IconHome, theme.ColorNameForeground, 20)
	w := test.NewWindow(v)
	t.Cleanup(w.Close)

	if m := v.MinSize(); m.Width != 20 || m.Height != 20 {
		t.Errorf("icon view = %v", m)
	}

	v.Set(kit.IconSettings, theme.ColorNamePrimary)

	if v.Name() != kit.IconSettings {
		t.Errorf("icon view shows %q", v.Name())
	}
}

// TestDotView: a dot takes the colours it is given.
func TestDotView(t *testing.T) {
	_ = test.NewTempApp(t)

	d := kit.NewDotView()
	d.Set(kit.ColorGood, kit.ColorWarn)

	if fill, ring := d.Colors(); fill != kit.ColorGood || ring != kit.ColorWarn {
		t.Errorf("dot = %v, %v", fill, ring)
	}
}

// TestTabs: one tab's content is on screen at a time, and selecting
// another says so.
func TestTabs(t *testing.T) {
	_ = test.NewTempApp(t)

	one, two := widget.NewLabel("one"), widget.NewLabel("two")
	first := &kit.TabItem{Text: "First", Content: one}
	second := &kit.TabItem{Text: "Second", Content: kit.PageInset(two)}
	tabs := kit.NewTabs(first, second)

	var picked *kit.TabItem

	tabs.OnSelected = func(it *kit.TabItem) {
		picked = it
	}

	w := test.NewWindow(tabs.Object())
	t.Cleanup(w.Close)

	if tabs.Selected() != first || !first.Content.Visible() || second.Content.Visible() {
		t.Fatal("the first tab is not the one on screen")
	}

	tabs.Select(second)

	if tabs.Selected() != second || first.Content.Visible() || !second.Content.Visible() || picked != second {
		t.Fatal("the second tab is not the one on screen")
	}

	picked = nil
	tabs.SelectIndex(1)
	tabs.SelectIndex(7)

	if picked != nil {
		t.Error("selecting the tab on screen, or none, said it changed")
	}
}

// TestTapLabel: tapping the label calls it, and a row names itself by
// it.
func TestTapLabel(t *testing.T) {
	_ = test.NewTempApp(t)

	tapped := false
	l := kit.NewTapLabel("work-laptop", fyne.TextStyle{Bold: true}, func() {
		tapped = true
	})

	r := kit.Row([]fyne.CanvasObject{l, kit.Muted("detail")})
	r.Resize(fyne.NewSize(400, 40))

	test.Tap(l)

	if !tapped {
		t.Error("the tap did not arrive")
	}

	if l.Truncation != fyne.TextTruncateEllipsis {
		t.Error("the row's name is not cut short with an ellipsis")
	}
}

// TestCard: a card's rows each get a hairline above them, except the
// row after a group's label.
func TestCard(t *testing.T) {
	_ = test.NewTempApp(t)

	plain := kit.Card(nil, kit.Muted("a"), kit.Muted("b"))
	grouped := kit.Card(nil, kit.NewGroupLabel("keys"), kit.Muted("a"), kit.Muted("b"))
	section := kit.Section("Paired instances", "Machines this one trusts.", kit.Muted("a"))

	for name, c := range map[string]fyne.CanvasObject{"plain": plain, "grouped": grouped, "section": section} {
		if m := c.MinSize(); m.Height <= 0 {
			t.Errorf("%s card has no height", name)
		}
	}

	// A plain card of two rows is shorter than the same with a group
	// label, and the label adds less than a row and a hairline would.
	extra := grouped.MinSize().Height - plain.MinSize().Height
	row := kit.Pad(4, 4, 8, 8, kit.Muted("a")).MinSize().Height

	if extra <= 0 || extra >= row+1 {
		t.Errorf("the group label adds %v, a row is %v", extra, row)
	}
}

// TestToaster: a toast shows its message, replaces the one before, runs
// Undo and goes, and goes by itself after its timeout.
func TestToaster(t *testing.T) {
	_ = test.NewTempApp(t)

	onUI := serial()

	w := test.NewWindow(widget.NewLabel("page"))
	t.Cleanup(w.Close)
	w.Resize(fyne.NewSize(600, 400))

	toasts := kit.NewToaster(w, kit.WithToastDo(onUI), kit.WithToastTimeout(50*time.Millisecond))
	t.Cleanup(func() {
		onUI(toasts.Hide)
	})

	long := kit.NewToaster(w, kit.WithToastDo(onUI), kit.WithToastTimeout(time.Hour))
	t.Cleanup(func() {
		onUI(long.Hide)
	})

	var undone atomic.Bool

	long.Show("Revoked the grant", nil)
	long.Show("Ended the pairing", func() {
		undone.Store(true)
	})

	if m := read(onUI, long.Message); m != "Ended the pairing" {
		t.Fatalf("toast = %q", m)
	}

	undo := read(onUI, long.UndoButton)
	if undo == nil {
		t.Fatal("no Undo button")
	}

	onUI(func() {
		test.Tap(undo)
	})

	if !undone.Load() {
		t.Error("Undo did not run")
	}

	if m := read(onUI, long.Message); m != "" {
		t.Errorf("after Undo the toast still says %q", m)
	}

	toasts.Show("Reloaded the configuration", nil)

	if read(onUI, toasts.UndoButton) != nil {
		t.Error("a toast with nothing to undo has an Undo button")
	}

	eventually(t, "the toast goes by itself", func() bool {
		return read(onUI, toasts.Message) == ""
	})
}

// TestToneOf: a pill's colour follows its words, the specific ones before
// the words they contain.
func TestToneOf(t *testing.T) {
	cases := map[string]kit.Tone{
		"connected":                  kit.ToneGood,
		"not connected":              kit.ToneBad,
		"offline: deadline exceeded": kit.ToneBad,
		"online":                     kit.ToneGood,
		"in sync":                    kit.ToneGood,
		"unlocked":                   kit.ToneGood,
		"locked":                     kit.ToneWarn,
		"sealed":                     kit.ToneBad,
		"waiting for you":            kit.ToneWarn,
		"pending revoke":             kit.ToneWarn,
		"requested":                  kit.ToneWarn,
		"approved":                   kit.ToneGood,
		"denied":                     kit.ToneBad,
		"unreachable":                kit.ToneBad,
		"not applied here":           kit.ToneWarn,
		"12":                         kit.ToneCount,
		"binary":                     kit.ToneNeutral,
	}

	for text, want := range cases {
		if got := kit.ToneOf(text); got != want {
			t.Errorf("ToneOf(%q) = %v, want %v", text, got, want)
		}
	}
}

// TestIconViewDrawsOnce refreshes an icon several times, as hovering and page
// builds do, and holds it to drawing its bitmap once.
func TestIconViewDrawsOnce(t *testing.T) {
	test.NewTempApp(t)
	kit.ForgetRasters()

	before := kit.RasterDraws()

	icon := kit.NewIconView(kit.IconCommit, theme.ColorNameForeground, 41)
	win := test.NewWindow(icon)
	defer win.Close()

	for range 5 {
		icon.Refresh()
	}

	other := kit.NewIconView(kit.IconCommit, theme.ColorNameForeground, 41)
	other.Refresh()

	if drawn := kit.RasterDraws() - before; drawn != 1 {
		t.Fatalf("one icon at one size drew %d times", drawn)
	}
}
