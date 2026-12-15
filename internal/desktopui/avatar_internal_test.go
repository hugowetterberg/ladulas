package desktopui

import (
	"image/color"
	"strconv"
	"testing"
	"time"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/test"

	"github.com/hugowetterberg/ladulas/internal/desktopui/kit"
)

// TestAvatarDrawsTheFace renders a machine's picture through Fyne's own
// renderer and checks that the middle of it is the face rather than nothing:
// pkg/avatar's document as it comes drew one rectangle in a corner and stopped,
// which is what the flattening in desktop.AvatarSVG is for.
func TestAvatarDrawsTheFace(t *testing.T) {
	test.NewTempApp(t)

	face := newAvatar(120)
	face.set("SHA256:k0Fv1tC3yZ8b5Lr6l1pXyW2nYwR8gQ6cH3jT5uA0sEo")

	if !face.face.Visible() || face.disc.Visible() {
		t.Fatal("the face is not the one on show")
	}

	win := test.NewWindow(face.obj)
	defer win.Close()

	win.Resize(fyne.NewSize(120, 120))

	img := win.Canvas().Capture()
	bounds := img.Bounds()
	background := img.At(bounds.Min.X+1, bounds.Min.Y+1)

	drawn := 0

	for y := bounds.Min.Y; y < bounds.Max.Y; y += 4 {
		for x := bounds.Min.X; x < bounds.Max.X; x += 4 {
			if !sameColour(img.At(x, y), background) {
				drawn++
			}
		}
	}

	// The window is 30 by 30 samples; a face fills most of a disc of it.
	if drawn < 300 {
		t.Fatalf("only %d of 900 samples differ from the background", drawn)
	}
}

// TestAvatarDrawsEachFaceOnce builds the same machine's picture twice, as two
// page builds do, and holds it to one parse: the face is a bitmap the second
// avatar reuses, and Fyne is never handed the SVG, which it would parse again
// on every refresh.
func TestAvatarDrawsEachFaceOnce(t *testing.T) {
	test.NewTempApp(t)

	// A fingerprint nothing has drawn in this process, so the cache starts
	// without it however many times the test runs.
	fingerprint := "SHA256:drawn-once-" + strconv.FormatInt(time.Now().UnixNano(), 36)

	before := kit.RasterDraws()

	first := newAvatar(57)
	first.set(fingerprint)

	second := newAvatar(57)
	second.set(fingerprint)
	second.face.Refresh()

	if drawn := kit.RasterDraws() - before; drawn != 1 {
		t.Fatalf("two avatars of one face drew it %d times", drawn)
	}

	for _, a := range []*avatar{first, second} {
		if a.face.Resource != nil || a.face.Image == nil {
			t.Fatal("the face was handed to Fyne as a resource rather than a bitmap")
		}
	}

	if first.face.Image != second.face.Image {
		t.Error("the second avatar did not reuse the first one's bitmap")
	}

	// Another size is another bitmap.
	third := newAvatar(58)
	third.set(fingerprint)

	if drawn := kit.RasterDraws() - before; drawn != 2 {
		t.Errorf("a face at a second size drew %d times in all, want 2", drawn)
	}
}

// TestAvatarWithoutAFingerprint is the disc, in the idle colour.
func TestAvatarWithoutAFingerprint(t *testing.T) {
	test.NewTempApp(t)

	face := newAvatar(40)
	face.set("")

	if face.face.Visible() || !face.disc.Visible() {
		t.Fatal("no fingerprint should draw the disc")
	}
}

func sameColour(a, b color.Color) bool {
	ar, ag, ab, aa := a.RGBA()
	br, bg, bb, ba := b.RGBA()

	return ar == br && ag == bg && ab == bb && aa == ba
}

// TestTheAppIconIsADisc: the sidebar's app icon is cut to a disc in the
// bitmap, filling it as the machine's face does: clear at the corners,
// opaque at the centre and at the middle of each edge.
func TestTheAppIconIsADisc(t *testing.T) {
	img := appIconDisc()
	b := img.Bounds()

	alpha := func(x, y int) uint32 {
		_, _, _, a := img.At(x, y).RGBA()

		return a >> 8
	}

	if b.Dx() != b.Dy() || b.Dx() < 68 {
		t.Fatalf("the icon is %v, too small for a 34-point disc at twice the scale", b)
	}

	for _, corner := range [][2]int{{0, 0}, {b.Dx() - 1, 0}, {0, b.Dy() - 1}, {b.Dx() - 1, b.Dy() - 1}} {
		if a := alpha(corner[0], corner[1]); a != 0 {
			t.Errorf("corner %v has alpha %d", corner, a)
		}
	}

	mid := b.Dx() / 2
	for _, p := range [][2]int{{mid, mid}, {mid, 1}, {1, mid}, {mid, b.Dy() - 2}, {b.Dx() - 2, mid}} {
		if a := alpha(p[0], p[1]); a < 200 {
			t.Errorf("%v has alpha %d, so the disc is not filled to its edge", p, a)
		}
	}
}
