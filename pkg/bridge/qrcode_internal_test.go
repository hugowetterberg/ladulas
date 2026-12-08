package bridge

import (
	"testing"
)

// TestQRImageIsTheSymbol: the bitmap is the encoder's symbol module for
// module, with the quiet zone around it blank, so a camera reads the code the
// encoder was given.
func TestQRImageIsTheSymbol(t *testing.T) {
	texts := []string{
		"ladulas:1:short",
		"ladulas-pair:v2:123456:ABCDE-FGHJK:" +
			"AAAAC3NzaC1lZDI1NTE5AAAAIOn6z7k0x5d0bm9yZWFsa2V5YnV0bG9uZ2Vub3VnaA:" +
			"192.168.1.20:7443,100.64.0.9:7443,[fe80::1%25eth0]:7443",
	}

	for _, text := range texts {
		code, err := encodeQR(text)
		if err != nil {
			t.Fatalf("encode: %v", err)
		}

		img, err := QRImage(text)
		if err != nil {
			t.Fatalf("draw the bitmap: %v", err)
		}

		side := code.Size + 2*qrQuietZone

		if b := img.Bounds(); b.Dx() != side || b.Dy() != side {
			t.Fatalf("the bitmap is %v, the symbol %d modules square", b, side)
		}

		var dark int

		for y := range side {
			for x := range side {
				px := img.GrayAt(x, y).Y

				mx, my := x-qrQuietZone, y-qrQuietZone
				inside := mx >= 0 && my >= 0 && mx < code.Size && my < code.Size
				want := inside && code.Black(mx, my)

				switch {
				case want && px != 0:
					t.Fatalf("module %d,%d is dark in the symbol and %d in the bitmap", x, y, px)
				case !want && px != 0xff:
					t.Fatalf("module %d,%d is light in the symbol and %d in the bitmap", x, y, px)
				}

				if want {
					dark++
				}
			}
		}

		if dark == 0 {
			t.Fatal("the symbol has no modules")
		}
	}

	if _, err := QRImage(""); err == nil {
		t.Error("an empty code drew a picture")
	}
}
