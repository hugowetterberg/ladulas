package kit_test

import (
	"image/color"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/canvas"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/driver/desktop"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
)

// TestButtonSinksAndTaps: a button goes down while held, comes back up, and
// a tap is Fyne's tap.
func TestButtonSinksAndTaps(t *testing.T) {
	_ = test.NewTempApp(t)

	tapped := 0
	b := kit.NewButton("Approve once", kit.ButtonPrimary, func() { tapped++ })
	w := test.NewWindow(b)
	t.Cleanup(w.Close)

	rest := test.WidgetRenderer(b).Objects()[1].Position()

	b.MouseDown(&desktop.MouseEvent{})

	if down := test.WidgetRenderer(b).Objects()[1].Position(); down.Y != rest.Y+kit.SinkDepth {
		t.Errorf("held, the button is at %v from %v", down, rest)
	}

	b.MouseUp(&desktop.MouseEvent{})

	if up := test.WidgetRenderer(b).Objects()[1].Position(); up != rest {
		t.Errorf("released, the button is at %v from %v", up, rest)
	}

	test.Tap(b)

	if tapped != 1 {
		t.Errorf("tapped %d times", tapped)
	}

	b.Disable()
	test.Tap(b)

	if tapped != 1 {
		t.Error("a disabled button answered a tap")
	}
}

// TestButtonArms: an arming button is pale with a partial fill, and in full
// once its progress reaches 1, when it says so once.
func TestButtonArms(t *testing.T) {
	_ = test.NewTempApp(t)

	b := kit.NewButton("Approve once", kit.ButtonPrimary, nil)
	b.Key = "↵"
	w := test.NewWindow(b)
	t.Cleanup(w.Close)
	w.Resize(fyne.NewSize(300, 80))

	progress := float32(0.5)
	armed := 0

	b.SetArm(func() float32 { return progress }, func() { armed++ })
	b.Arm(time.Second)

	fill := test.WidgetRenderer(b).Objects()[2].(*canvas.Rectangle) //nolint:forcetypeassert // the renderer's order
	bg := test.WidgetRenderer(b).Objects()[1].(*canvas.Rectangle)   //nolint:forcetypeassert // the renderer's order

	if got, want := fill.Size().Width, b.Size().Width/2; got != want {
		t.Errorf("halfway, the fill is %v wide of %v", got, b.Size().Width)
	}

	if bg.FillColor == fill.FillColor {
		t.Error("an unarmed button is not pale under its fill")
	}

	progress = 1
	b.Arm(time.Second)

	if armed != 1 || b.ArmProgress() != 1 {
		t.Errorf("armed %d times, progress %v", armed, b.ArmProgress())
	}

	b.Arm(time.Second)

	if armed != 1 {
		t.Error("arming said so twice")
	}
}

// TestCheckDrawsOnlyTheBox: a check is its box, its tick and its label —
// there is nothing behind the row to flash — and it ticks as Fyne's does.
func TestCheckDrawsOnlyTheBox(t *testing.T) {
	_ = test.NewTempApp(t)

	var got []bool

	c := kit.NewCheck("Read-only", func(on bool) { got = append(got, on) })
	w := test.NewWindow(c)
	t.Cleanup(w.Close)

	objects := test.WidgetRenderer(c).Objects()
	box := objects[1]

	for _, o := range objects {
		if r, ok := o.(*canvas.Rectangle); ok && r != box && r.Size().Width >= c.Size().Width {
			t.Error("the check draws something across its row")
		}
	}

	c.MouseIn(&desktop.MouseEvent{})
	c.FocusGained()

	for _, o := range test.WidgetRenderer(c).Objects() {
		if r, ok := o.(*canvas.Rectangle); ok && r.Size().Width > 30 && r.FillColor != color.Transparent {
			t.Error("hovering or focusing the check tints its row")
		}
	}

	test.Tap(c)

	if !c.Checked || len(got) != 1 || !got[0] {
		t.Errorf("tapping the check: checked %v, changed %v", c.Checked, got)
	}

	tick := test.WidgetRenderer(c).Objects()[2].(*canvas.Line) //nolint:forcetypeassert // the renderer's order
	if tick.Hidden {
		t.Error("the tick is not drawn once ticked")
	}
}

// TestCopyButtonSaysCopied: a copy says so in place, and comes back.
func TestCopyButtonSaysCopied(t *testing.T) {
	_ = test.NewTempApp(t)

	onUI := serial()
	copied := 0

	b := kit.NewCopyButton("", func() { copied++ })
	b.Do = onUI
	w := test.NewWindow(b)
	t.Cleanup(w.Close)

	onUI(func() { test.Tap(b) })

	if copied != 1 || read(onUI, func() string { return b.Text }) != kit.CopiedLabel {
		t.Fatalf("copied %d, label %q", copied, b.Text)
	}

	eventually(t, "the label comes back", func() bool {
		return read(onUI, func() string { return b.Text }) == kit.CopyLabel
	})
}

// TestStrictLockStates: the lock says what it is in words.
func TestStrictLockStates(t *testing.T) {
	_ = test.NewTempApp(t)

	taps := 0
	l := kit.NewStrictLock(kit.LockOpen, func() { taps++ })
	w := test.NewWindow(l)
	t.Cleanup(w.Close)

	for state, want := range map[kit.LockState]string{
		kit.LockStrict:  kit.LockStrictLabel,
		kit.LockLifting: kit.LockLiftingLabel,
		kit.LockOpen:    kit.LockOpenLabel,
	} {
		l.SetState(state)

		if l.Label() != want {
			t.Errorf("state %v says %q", state, l.Label())
		}
	}

	l.SetState(kit.LockOpen)
	test.Tap(l)

	if taps != 1 || l.State() != kit.LockOpen {
		t.Errorf("a tap: %d taps, state %v", taps, l.State())
	}
}

// TestToggleChooses: a tap on an option chooses it, and the keys move it.
func TestToggleChooses(t *testing.T) {
	_ = test.NewTempApp(t)

	var got []int

	tg := kit.NewToggle([]string{"15 min", "1 hour"}, func(i int) { got = append(got, i) })
	w := test.NewWindow(tg)
	t.Cleanup(w.Close)

	test.TapAt(tg, fyne.NewPos(tg.Size().Width-10, tg.Size().Height/2))

	if tg.Selected != 1 {
		t.Errorf("tapping the second option chose %d", tg.Selected)
	}

	tg.TypedKey(&fyne.KeyEvent{Name: fyne.KeyLeft})

	if tg.Selected != 0 || len(got) != 2 {
		t.Errorf("Left chose %d, changes %v", tg.Selected, got)
	}
}

// TestCubicBezier: the spring passes its target and ends on it.
func TestCubicBezier(t *testing.T) {
	peak := float32(0)

	for i := range 100 {
		peak = max(peak, kit.Spring(float32(i)/100))
	}

	if peak <= 1.05 || kit.Spring(1) != 1 || kit.Spring(0) != 0 {
		t.Errorf("the spring peaks at %v and ends at %v", peak, kit.Spring(1))
	}
}

// TestButtonSizesAndPlaces: what a stock button did with its icon, its
// alignment and its size, the kit's does too — an icon alone is a square, a
// leading button starts at its left, a row's action is the small size, and
// an unfilled button keeps the text inset that lines it up with labels.
func TestButtonSizesAndPlaces(t *testing.T) {
	_ = test.NewTempApp(t)

	icon := kit.NewButton("", kit.ButtonQuiet, nil)
	icon.IconName = kit.IconSettings

	if m := icon.MinSize(); m.Width != m.Height {
		t.Errorf("an icon alone is %v, not a square", m)
	}

	if !kit.KeepsTextInset(icon) {
		t.Error("a quiet button does not keep the text inset")
	}

	if kit.KeepsTextInset(kit.NewButton("Save", kit.ButtonPrimary, nil)) {
		t.Error("a filled button claims to keep the text inset")
	}

	small := kit.NewButton("Delete", kit.ButtonDanger, nil)
	small.Small = true

	if h := small.MinSize().Height; h != kit.SmallHeight {
		t.Errorf("a small button is %v high", h)
	}

	if h := kit.NewButton("Delete", kit.ButtonDanger, nil).MinSize().Height; h != kit.ControlHeight {
		t.Errorf("a button is %v high", h)
	}

	lead := kit.NewButton("Both machines are trusted", kit.ButtonOption, nil)
	lead.Alignment = widget.ButtonAlignLeading
	lead.IconName = kit.IconMonitor

	w := test.NewWindow(lead)
	t.Cleanup(w.Close)

	lead.Resize(fyne.NewSize(600, kit.ControlHeight))

	var iconAt float32 = -1

	for _, o := range test.WidgetRenderer(lead).Objects() {
		if img, ok := o.(*canvas.Image); ok && img.Visible() {
			iconAt = img.Position().X
		}
	}

	if iconAt < 0 || iconAt > 20 {
		t.Errorf("a leading button's icon is at %v in 600 px", iconAt)
	}
}

// TestListNavRowKeepsItsLayout: a list's row that goes somewhere lays its
// content across the whole row, as its neighbours do, and leans the
// chevron the content draws in its own column.
func TestListNavRowKeepsItsLayout(t *testing.T) {
	_ = test.NewTempApp(t)

	chevron := kit.NewNavChevron()
	content := container.NewBorder(nil, nil, nil, chevron, kit.Bold("grafana"))
	tapped := 0
	row := kit.NewListNavRow(content, func() { tapped++ })

	w := test.NewWindow(row)
	t.Cleanup(w.Close)

	row.Resize(fyne.NewSize(400, 40))

	if content.Position() != (fyne.Position{}) || content.Size() != row.Size() {
		t.Errorf("the content is at %v, %v in a row of %v", content.Position(), content.Size(), row.Size())
	}

	if row.MinSize() != content.MinSize() {
		t.Errorf("the row asks for %v, its content %v", row.MinSize(), content.MinSize())
	}

	rest := test.WidgetRenderer(chevron).Objects()[0].Position()

	row.MouseIn(&desktop.MouseEvent{})

	eventually(t, "the chevron leans", func() bool {
		return test.WidgetRenderer(chevron).Objects()[0].Position().X > rest.X
	})

	test.Tap(row)

	if tapped != 1 {
		t.Errorf("tapped %d times", tapped)
	}
}
