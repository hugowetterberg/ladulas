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

	save := widget.NewButton("Save", nil)
	cancel := widget.NewButton("Cancel", nil)
	remove := widget.NewButton("Remove", nil)

	f := kit.NewFooter(kit.PrimaryAction(save, ""), kit.SecondaryAction(cancel, "Esc"),
		kit.DangerAction(remove))

	w := test.NewTempWindow(t, container.NewBorder(nil, f.Object(), nil, nil, widget.NewLabel("page")))
	w.Resize(fyne.NewSize(800, 400))

	root := f.Object()

	at := func(b *widget.Button) float32 {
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

	if save.Importance != widget.HighImportance {
		t.Error("the primary is not filled")
	}

	if remove.Importance != widget.LowImportance {
		t.Error("the destructive action is not drawn outlined")
	}

	var chip *kit.KeyChip

	var find func(o fyne.CanvasObject)
	find = func(o fyne.CanvasObject) {
		switch c := o.(type) {
		case *kit.KeyChip:
			chip = c
		case *fyne.Container:
			for _, child := range c.Objects {
				find(child)
			}
		}
	}
	find(root)

	if chip == nil || chip.Key() != "Esc" {
		t.Errorf("the secondary's key chip is %v", chip)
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

	f := kit.NewFooter(kit.PrimaryAction(widget.NewButton("Save", nil), ""))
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
