package bridge

import (
	"fmt"
	"regexp"
	"strconv"
	"testing"
)

// svgModule is one dark module as qrSVG writes it.
var svgModule = regexp.MustCompile(`M(\d+) (\d+)h1v1h-1z`)

// TestQRImageMatchesTheSVG: the bitmap a Go shell draws is the symbol the
// webviews draw — the same modules dark, the same quiet zone, the same size —
// so a phone reads the same code off either.
func TestQRImageMatchesTheSVG(t *testing.T) {
	texts := []string{
		"ladulas:1:short",
		"ladulas-pair:v2:123456:ABCDE-FGHJK:" +
			"AAAAC3NzaC1lZDI1NTE5AAAAIOn6z7k0x5d0bm9yZWFsa2V5YnV0bG9uZ2Vub3VnaA:" +
			"192.168.1.20:7443,100.64.0.9:7443,[fe80::1%25eth0]:7443",
	}

	for _, text := range texts {
		svg, err := qrSVG(text)
		if err != nil {
			t.Fatalf("draw the SVG: %v", err)
		}

		img, err := QRImage(text)
		if err != nil {
			t.Fatalf("draw the bitmap: %v", err)
		}

		var side int

		_, err = fmt.Sscanf(svgViewBox.FindString(svg), `viewBox="0 0 %d`, &side)
		if err != nil {
			t.Fatalf("read the SVG's size: %v", err)
		}

		if b := img.Bounds(); b.Dx() != side || b.Dy() != side {
			t.Fatalf("the bitmap is %v, the SVG %d modules square", b, side)
		}

		dark := map[[2]int]bool{}

		for _, m := range svgModule.FindAllStringSubmatch(svg, -1) {
			x, errX := strconv.Atoi(m[1])
			y, errY := strconv.Atoi(m[2])

			if errX != nil || errY != nil {
				t.Fatalf("read the module %q", m[0])
			}

			dark[[2]int{x, y}] = true
		}

		if len(dark) == 0 {
			t.Fatal("the SVG has no modules")
		}

		for y := range side {
			for x := range side {
				px := img.GrayAt(x, y).Y

				switch {
				case dark[[2]int{x, y}] && px != 0:
					t.Fatalf("module %d,%d is dark in the SVG and %d in the bitmap", x, y, px)
				case !dark[[2]int{x, y}] && px != 0xff:
					t.Fatalf("module %d,%d is light in the SVG and %d in the bitmap", x, y, px)
				}
			}
		}

		// The quiet zone is part of the picture.
		for i := range qrQuietZone {
			if img.GrayAt(i, i).Y != 0xff || img.GrayAt(side-1-i, side-1-i).Y != 0xff {
				t.Fatal("the quiet zone is not blank")
			}
		}
	}

	if _, err := QRImage(""); err == nil {
		t.Error("an empty code drew a picture")
	}
}

var svgViewBox = regexp.MustCompile(`viewBox="0 0 \d+`)
