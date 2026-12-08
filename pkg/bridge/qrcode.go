package bridge

import (
	"fmt"
	"image"
	"image/color"

	"rsc.io/qr"
)

// The pairing QR, and why it is drawn here.
//
// The code a QR carries has been specified since M3 and the phone has read one
// since M6 (§7): the secret, the displaying instance's identity key and its
// addresses, so a camera is the integrity root and there is nothing left for
// anybody to compare character by character. Nothing rendered one. A headless
// box printed the string and the `qrencode` command line to turn it into a
// picture, which is a reasonable thing to ask of somebody with a terminal open
// and an absurd thing to ask of somebody looking at a window.
//
// The open question (§19, decision AE) was where the drawing comes from, and
// the answer is a Go dependency rather than a viewer one. The bundle stays
// dependency-free, which is a property its tests assert, and the picture is
// drawn where the code already is.
//
// It was drawn as SVG at first, served from GET /api/v1/pairings/qr for the
// viewer's pairing screen to put in an <img>. That screen was the desktop's,
// and when the desktop moved to Fyne (decision BB) it took the bitmap below
// instead; the phones scan a QR and never show one. So the route, its SVG and
// the InvitationView field that pointed at it went with the viewer's desktop
// screens (§12), and QRImage is the one drawing left.
//
// rsc.io/qr encodes at a fixed mask rather than choosing the one with the
// lowest penalty. That is a legal QR either way — the mask is in the format
// bits, and readers read whichever is there — so it costs contrast in the worst
// case and nothing else.

// qrQuietZone is the four modules of blank the standard requires around a
// symbol. Drawn as part of the picture rather than left to the page, because a
// QR flush against a dark background is one a camera will not find.
const qrQuietZone = 4

// QRImage draws a QR for text as a bitmap, at one pixel per module with the
// quiet zone included.
//
// One pixel per module is deliberate. The window scales it up with
// nearest-neighbour sampling to whatever space it has, which keeps every
// module a crisp square; a bitmap drawn at some guessed size and scaled
// smoothly from there is a blurred one, and a camera at arm's length reads
// edges.
func QRImage(text string) (*image.Gray, error) {
	code, err := encodeQR(text)
	if err != nil {
		return nil, err
	}

	side := code.Size + 2*qrQuietZone
	img := image.NewGray(image.Rect(0, 0, side, side))

	for i := range img.Pix {
		img.Pix[i] = 0xff
	}

	for y := range code.Size {
		for x := range code.Size {
			if code.Black(x, y) {
				img.SetGray(x+qrQuietZone, y+qrQuietZone, color.Gray{})
			}
		}
	}

	return img, nil
}

// encodeQR is the encoding, kept apart from the drawing so that a test can
// check the picture against the symbol.
func encodeQR(text string) (*qr.Code, error) {
	if text == "" {
		return nil, fmt.Errorf("bridge: nothing to draw")
	}

	// Level M — the middle of the four, and the one a code this long fits at.
	// A pairing code is read once, at arm's length, off a lit screen, so the
	// stronger levels would buy resilience nothing here needs and spend it on a
	// bigger symbol.
	code, err := qr.Encode(text, qr.M)
	if err != nil {
		return nil, fmt.Errorf("bridge: draw the pairing code: %w", err)
	}

	return code, nil
}
