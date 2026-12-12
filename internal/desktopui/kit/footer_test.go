package kit_test

import (
	"testing"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/container"
	"fyne.io/fyne/v2/test"
	"fyne.io/fyne/v2/widget"

	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
)

// position is where o is drawn, from the top left of root.
func position(root, o fyne.CanvasObject) (fyne.Position, bool) {
	if root == o {
		return o.Position(), true
	}

	var children []fyne.CanvasObject

	switch c := root.(type) {
	case *fyne.Container:
		children = c.Objects
	case *container.ThemeOverride:
		children = []fyne.CanvasObject{c.Content}
	}

	for _, child := range children {
		if p, ok := position(child, o); ok {
			return p.Add(root.Position()), true
		}
	}

	return fyne.Position{}, false
}

// TestFooterArrangesItsActions: whatever order they are passed in, the
// destructive action is at the far left, the primary at the far right and
// filled, and a secondary to the primary's left with its key's chip; the
// status line sits between and is hidden while it says nothing.
func TestFooterArrangesItsActions(t *testing.T) {
	test.NewTempApp(t)

	// Made in the wrong styles: the footer's place decides them.
	save := kit.NewButton("Save", kit.ButtonSecondary, nil)
	cancel := kit.NewButton("Cancel", kit.ButtonPrimary, nil)
	remove := kit.NewButton("Remove", kit.ButtonSecondary, nil)

	f := kit.NewFooter(kit.PrimaryAction(save, ""), kit.SecondaryAction(cancel, "Esc"),
		kit.DangerAction(remove))

	w := test.NewTempWindow(t, container.NewBorder(nil, f.Object(), nil, nil, widget.NewLabel("page")))
	w.Resize(fyne.NewSize(800, 400))

	root := f.Object()

	at := func(b *kit.Button) float32 {
		p, ok := position(root, b)
		if !ok {
			t.Fatalf("%s is not in the footer", b.Text)
		}

		return p.X
	}

	if !(at(remove) < at(cancel) && at(cancel) < at(save)) {
		t.Errorf("the actions are at %v, %v, %v; want Remove, Cancel, Save left to right",
			at(remove), at(cancel), at(save))
	}

	if save.Style != kit.ButtonPrimary {
		t.Error("the primary is not filled")
	}

	if cancel.Style != kit.ButtonSecondary {
		t.Error("the secondary is not drawn as one")
	}

	if remove.Style != kit.ButtonDanger {
		t.Error("the destructive action is not drawn outlined")
	}

	if cancel.Key != "Esc" || save.Key != "" {
		t.Errorf("the keys are %q on Cancel and %q on Save; want Esc and none", cancel.Key, save.Key)
	}

	if f.Status().Visible() {
		t.Error("an empty status is shown")
	}

	f.Say("It did not take.")

	if !f.Status().Visible() || f.Status().Text != "It did not take." {
		t.Error("the status does not say what it was given")
	}
}

// TestFooterComesAndGoes: a footer taken away gives its room back to what
// it was pinned under.
func TestFooterComesAndGoes(t *testing.T) {
	test.NewTempApp(t)

	f := kit.NewFooter(kit.PrimaryAction(kit.NewButton("Save", kit.ButtonPrimary, nil), ""))
	content := widget.NewLabel("page")

	w := test.NewTempWindow(t, kit.WithFooter(content, f))
	w.Resize(fyne.NewSize(600, 400))

	with := content.Size().Height

	f.SetShown(false)

	if content.Size().Height <= with {
		t.Errorf("the page is %v high without the footer and %v with it", content.Size().Height, with)
	}

	f.SetShown(true)

	if content.Size().Height != with {
		t.Errorf("the page is %v high with the footer back, was %v", content.Size().Height, with)
	}
}
