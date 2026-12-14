package desktop_test

import (
	"strings"
	"testing"

	"github.com/hugowetterberg/ladulas/internal/desktop"
)

// A masked group is drawn as the mask's shapes in the group's colour, not
// as the group: the beards' mouth is a white rectangle masked to the
// mouth, and drawn unmasked it veiled the whole face.
func TestFlattenDrawsMasksAsTheirShapes(t *testing.T) {
	doc := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100">` +
		`<defs><path id="mouth" d="M40 60h20v5h-20z" fill="#000000"/></defs>` +
		`<g opacity=".4"><mask id="m" style="mask-type:alpha"><use href="#mouth"/></mask>` +
		`<g mask="url(#m)"><path fill="white" d="M-300-500h900v900h-900z"/></g></g></svg>`

	flat, err := desktop.FlattenSVG([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}

	got := string(flat)

	if strings.Contains(got, "M-300-500") {
		t.Errorf("the masked rectangle is drawn whole: %s", got)
	}

	if !strings.Contains(got, `d="M40 60h20v5h-20z" fill="white"`) {
		t.Errorf("the mouth is not drawn in the masked colour: %s", got)
	}
}

// An overlay-blended colour is the blend over the backdrop's fill: white
// over a dark green brightens it to mint rather than to a faint white.
func TestFlattenBlendsOverlays(t *testing.T) {
	doc := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100">` +
		`<rect width="100" height="100" fill="#047857"/>` +
		`<g style="mix-blend-mode:overlay"><path d="M0 0h10" stroke="#ffffff"/></g></svg>`

	flat, err := desktop.FlattenSVG([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(flat), `stroke="#08f0ae"`) {
		t.Errorf("the overlay is not blended over the backdrop: %s", flat)
	}
}

// A stroke under a scaling transform has the scale baked into its width,
// since oksvg draws stroke-width as written whatever the transform.
func TestFlattenScalesStrokeWidths(t *testing.T) {
	doc := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100">` +
		`<g transform="scale(2.5)"><path d="M0 0h10" stroke="#000" stroke-width="4"/></g></svg>`

	flat, err := desktop.FlattenSVG([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(flat), `stroke-width="10"`) {
		t.Errorf("the stroke width is not scaled: %s", flat)
	}
}
