package svgoutline_test

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"strings"
	"testing"

	"github.com/fyne-io/oksvg"
	"github.com/hugowetterberg/ladulas/internal/svgoutline"
	"github.com/srwiley/rasterx"
)

// A 2-unit stroke in a 24-unit icon is drawn at a twelfth of the icon's
// width once outlined, at any size; oksvg drew it two pixels wide at every
// size, which is the bug this package exists for.
func TestOutlineScalesStrokes(t *testing.T) {
	doc := []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" ` +
		`fill="none" stroke="#000000" stroke-width="2"><path d="M2 12h20"/></svg>`)

	out, err := svgoutline.Outline(doc, svgoutline.WithResolution(240))
	if err != nil {
		t.Fatal(err)
	}

	if bytes.Contains(out, []byte("stroke")) {
		t.Fatalf("the outline still strokes: %s", out)
	}

	for _, size := range []int{24, 96} {
		img := render(t, out, size)

		dark := 0

		for y := range size {
			if r, _, _, _ := img.At(size/2, y).RGBA(); r < 0x8000 {
				dark++
			}
		}

		if want := size / 12; dark != want {
			t.Errorf("at %d pixels the line is %d pixels thick, want %d", size, dark, want)
		}
	}
}

// Overlapping subpaths keep their winding: a stroked rectangle has a hole.
func TestOutlineKeepsHoles(t *testing.T) {
	doc := []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" ` +
		`fill="none" stroke="#000000" stroke-width="2"><rect x="4" y="4" width="16" height="16"/></svg>`)

	out, err := svgoutline.Outline(doc)
	if err != nil {
		t.Fatal(err)
	}

	img := render(t, out, 96)

	if r, _, _, _ := img.At(48, 48).RGBA(); r < 0x8000 {
		t.Error("the middle of a stroked rectangle is filled")
	}

	if r, _, _, _ := img.At(16, 48).RGBA(); r >= 0x8000 {
		t.Error("the rectangle's edge is not drawn")
	}
}

func TestOutlineRefusesGradients(t *testing.T) {
	doc := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10">` +
		`<defs><linearGradient id="g"><stop offset="0" stop-color="#000"/>` +
		`<stop offset="1" stop-color="#fff"/></linearGradient></defs>` +
		`<rect width="10" height="10" fill="url(#g)"/></svg>`

	_, err := svgoutline.Outline([]byte(doc))
	if err == nil || !strings.Contains(err.Error(), "gradient") {
		t.Fatalf("want a gradient error, got %v", err)
	}
}

func render(t *testing.T, doc []byte, size int) image.Image {
	t.Helper()

	icon, err := oksvg.ReadIconStream(bytes.NewReader(doc))
	if err != nil {
		t.Fatal(err)
	}

	icon.SetTarget(0, 0, float64(size), float64(size))

	img := image.NewRGBA(image.Rect(0, 0, size, size))
	draw.Draw(img, img.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	scanner := rasterx.NewScannerGV(size, size, img, img.Bounds())
	icon.Draw(rasterx.NewDasher(size, size, scanner), 1)

	return img
}
