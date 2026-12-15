package branding_test

import (
	"bytes"
	"image"
	"image/color"
	_ "image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/hugowetterberg/ladulas/internal/branding"
	"github.com/hugowetterberg/ladulas/internal/desktop"
)

// masterIcon is the drawing everything else is derived from, and the thing the
// embedded copy is a downscale of.
const masterIcon = "icon-1024.png"

// trayGlyph is the drawing the tray icons are made from.
const trayGlyph = "source/tray.png"

func TestTrayIconIsAPNG(t *testing.T) {
	t.Parallel()

	icon := branding.TrayIcon(desktop.RankAllWell)

	if len(icon) == 0 {
		t.Fatal("there is no tray icon embedded")
	}

	if !bytes.HasPrefix(icon, []byte("\x89PNG\r\n\x1a\n")) {
		t.Error("the tray icon is not a PNG, and the bar decodes it as one")
	}

	config, format, err := image.DecodeConfig(bytes.NewReader(icon))
	if err != nil {
		t.Fatalf("decode the tray icon: %v", err)
	}

	if format != "png" {
		t.Errorf("the tray icon decodes as %s", format)
	}

	if config.Width != config.Height {
		t.Errorf("the tray icon is %dx%d; a tray draws it square",
			config.Width, config.Height)
	}
}

// The embedded icons are copies, and a copy is a thing that goes stale. These
// are what make it safe to keep them: change a drawing without running `make
// icons` and one of them says so, in the words of what to do about it.
//
// They compare what survives scaling rather than bytes — a downscale is not
// reproducible across ImageMagick versions — which is enough to catch the
// failure that matters: a new drawing in one size and the old one in another.
//
// What they cannot catch is a copy kept outside this repository: nothing here
// compares those, and going stale silently is what they do.
func TestAppIconIsTheMaster(t *testing.T) {
	t.Parallel()

	master, err := os.ReadFile(filepath.Clean(masterIcon))
	if err != nil {
		t.Fatalf("the master icon is not beside the package that embeds it: %v", err)
	}

	same(t, "the embedded app icon", masterIcon, blocks(t, master), blocks(t, branding.AppIcon()))
}

// The tray glyph is trimmed and squared on its way in, so the comparison is
// of what the glyph covers in each, not of the whole canvas.
func TestTrayIconIsTheGlyph(t *testing.T) {
	t.Parallel()

	source, err := os.ReadFile(filepath.Clean(trayGlyph))
	if err != nil {
		t.Fatalf("the tray glyph is not beside the package that embeds it: %v", err)
	}

	same(t, "the embedded light tray icon", trayGlyph,
		blocksOf(t, trimmed(t, source)), blocksOf(t, trimmed(t, branding.TrayIconFor(desktop.RankAllWell, false))))
}

// The dark bar's glyph is the light bar's inverted, pixel for pixel where it
// is drawn at all.
func TestDarkTrayIconIsTheLightOneInverted(t *testing.T) {
	t.Parallel()

	light := decode(t, branding.TrayIconFor(desktop.RankAllWell, false))
	dark := decode(t, branding.TrayIconFor(desktop.RankAllWell, true))

	if light.Bounds() != dark.Bounds() {
		t.Fatalf("the tray icons differ in size: %v and %v", light.Bounds(), dark.Bounds())
	}

	b := light.Bounds()

	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			l := color.NRGBAModel.Convert(light.At(x, y)).(color.NRGBA) //nolint:forcetypeassert // the model's own type
			d := color.NRGBAModel.Convert(dark.At(x, y)).(color.NRGBA)  //nolint:forcetypeassert // the model's own type

			if l.A != d.A {
				t.Fatalf("the dark tray icon is not shaped as the light one at %d,%d: "+
					"run `make icons` to regenerate it", x, y)
			}

			if l.A < 0x80 {
				continue
			}

			if diff(int(l.R), 255-int(d.R)) > 2 || diff(int(l.G), 255-int(d.G)) > 2 ||
				diff(int(l.B), 255-int(d.B)) > 2 {
				t.Fatalf("the dark tray icon is not the light one inverted at %d,%d: "+
					"run `make icons` to regenerate it", x, y)
			}
		}
	}
}

func same(t *testing.T, what, source string, want, got [16][3]int) {
	t.Helper()

	for i := range want {
		for channel := range want[i] {
			if diff(want[i][channel], got[i][channel]) > tolerance {
				t.Fatalf("%s is not a copy of %s any more (block %d differs): "+
					"run `make icons` to regenerate it", what, source, i)
			}
		}
	}
}

func decode(t *testing.T, encoded []byte) image.Image {
	t.Helper()

	img, _, err := image.Decode(bytes.NewReader(encoded))
	if err != nil {
		t.Fatalf("decode an icon: %v", err)
	}

	return img
}

// trimmed is the part of an icon its alpha covers.
func trimmed(t *testing.T, encoded []byte) image.Image {
	t.Helper()

	img := decode(t, encoded)
	b := img.Bounds()
	box := image.Rectangle{Min: b.Max, Max: b.Min}

	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if _, _, _, a := img.At(x, y).RGBA(); a>>8 > 0x10 {
				box = box.Union(image.Rect(x, y, x+1, y+1))
			}
		}
	}

	sub, ok := img.(interface {
		SubImage(r image.Rectangle) image.Image
	})
	if !ok {
		t.Fatalf("an icon decodes to %T, which cannot be cropped", img)
	}

	return sub.SubImage(box)
}

// tolerance is how far one block's average channel may drift. Scaling and
// PNG-writing move these by a few levels; a different picture moves them by
// dozens.
const tolerance = 12

// blocks is the average colour of each cell of a 4×4 grid over the image, which
// is a fingerprint of the composition: coarse enough to survive being scaled from
// 1024 to 128, specific enough that another drawing does not match it.
func blocks(t *testing.T, encoded []byte) [16][3]int {
	t.Helper()

	return blocksOf(t, decode(t, encoded))
}

func blocksOf(t *testing.T, img image.Image) [16][3]int {
	t.Helper()

	bounds := img.Bounds()
	cellX := bounds.Dx() / 4
	cellY := bounds.Dy() / 4

	if cellX == 0 || cellY == 0 {
		t.Fatalf("an icon is %dx%d, which is too small to compare",
			bounds.Dx(), bounds.Dy())
	}

	var out [16][3]int

	for cell := range out {
		var sums [3]int64
		var count int64

		startX := bounds.Min.X + (cell%4)*cellX
		startY := bounds.Min.Y + (cell/4)*cellY

		for y := startY; y < startY+cellY; y++ {
			for x := startX; x < startX+cellX; x++ {
				r, g, b, _ := img.At(x, y).RGBA()

				sums[0] += int64(r >> 8)
				sums[1] += int64(g >> 8)
				sums[2] += int64(b >> 8)
				count++
			}
		}

		for channel := range out[cell] {
			out[cell][channel] = int(sums[channel] / count)
		}
	}

	return out
}

func diff(a, b int) int {
	if a > b {
		return a - b
	}

	return b - a
}

// TestTrayIconByRank: every rank but all-well draws the app's icon with its
// own dot on it, and all-well is the app's icon untouched.
func TestTrayIconByRank(t *testing.T) {
	t.Parallel()

	plain := branding.TrayIcon(desktop.RankAllWell)
	seen := map[string]desktop.Rank{string(plain): desktop.RankAllWell}

	for rank := range branding.TrayDot {
		icon := branding.TrayIcon(rank)

		if bytes.Equal(icon, plain) {
			t.Errorf("%s draws the plain icon; its dot was not composed", rank)

			continue
		}

		if other, ok := seen[string(icon)]; ok {
			t.Errorf("%s draws the same icon as %s", rank, other)
		}

		seen[string(icon)] = rank

		img, _, err := image.Decode(bytes.NewReader(icon))
		if err != nil {
			t.Fatalf("decode the %s icon: %v", rank, err)
		}

		// The dot's centre is the rank's colour; the opposite corner is
		// the icon as it was.
		size := img.Bounds().Dx()
		r, g, b, _ := img.At(size*74/100, size*74/100).RGBA()
		want := branding.TrayDot[rank]

		if diff(int(r>>8), int(want.R)) > 2 || diff(int(g>>8), int(want.G)) > 2 ||
			diff(int(b>>8), int(want.B)) > 2 {
			t.Errorf("the %s dot is %d,%d,%d, want %v", rank, r>>8, g>>8, b>>8, want)
		}

		if blocks(t, icon)[0] != blocks(t, plain)[0] {
			t.Errorf("the %s icon changed outside its corner", rank)
		}
	}

	for _, rank := range []desktop.Rank{
		desktop.RankSoftLocked, desktop.RankPeerBehind, desktop.RankSyncConflict,
		desktop.RankSealed, desktop.RankApproval,
	} {
		if _, ok := branding.TrayDot[rank]; !ok {
			t.Errorf("%s has no dot", rank)
		}
	}
}
