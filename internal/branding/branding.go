// Package branding is the application's own picture, for the one place a desktop
// needs it as bytes.
//
// icon-1024.png beside this file is the master — the one drawing anybody makes
// by hand, and what every other size in the tree is derived from. What is
// embedded here is a downscale of it, because a tray icon is sent to the bar as
// pixels and 1024×1024 of them is a megabyte of binary to draw something 22
// pixels wide. `make icons` regenerates it and a test in this package fails if
// the two drift apart, which is the whole reason a copy is allowed to exist.
//
// The master lives here because the Linux packages need the drawing whatever
// else is ever built from it, and a Go module cannot depend on a file in a
// Swift one anyway. Any copy of it kept outside this repository is compared by
// nothing here (§21).
//
// It is its own package rather than part of the desktop application because
// the check that the embedded icon still matches the master should run in `go
// test ./...` on any machine, including the ones with no display.
package branding

import (
	"bytes"
	_ "embed"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"sync"

	"github.com/hugowetterberg/ladulas/internal/desktop"
)

// trayPNG is the icon at the size a bar draws it, give or take. A
// StatusNotifierItem is one pixmap and the host scales it, so this is chosen to
// have something left after being scaled down to 22 or 24 pixels rather than to
// match any particular bar.
//
// What it loses at that size is the frosted glass: the barn is pale against pale
// teal, and contrast is the first thing to go. It is still the app's icon, which
// is the point — a crisper tray glyph would be a second drawing to keep in step
// with this one, and that is a design decision rather than a build step.
//
//go:embed tray-128.png
var trayPNG []byte

// AppIcon is the application's icon, as PNG bytes: the embedded downscale
// with no dot, which is what Fyne's App.SetIcon is given for the windows and
// the notifications.
//
// Under Wails this could not exist. GTK 4 has no API that takes an icon as
// bytes, so the desktop entry's Icon= resolved against the icon theme was the
// whole mechanism, and a tree run without `make install-desktop` had windows
// with no icon at all (decision BB). The entry still names the theme icon for
// the menu; the windows no longer depend on it.
func AppIcon() []byte {
	out := make([]byte, len(trayPNG))
	copy(out, trayPNG)

	return out
}

// TrayIcon is the tray icon for a rank, as PNG bytes, for a host that wants
// pixels.
//
// Fyne's tray has no label, so what the tray has to say is said by the
// picture: the app's icon as it is when all is well, and the same icon with a
// dot in its corner for anything else, coloured by how urgent it is
// (desktop.Rank). The dot is drawn here, over the embedded icon, rather than
// kept as a second set of files: a copy is a thing that goes stale, and this
// one is composed from the drawing the test below holds to the master.
//
// The slice is copied because the caller is handing it to a library: a toolkit
// keeps the bytes it is given, and a cached slice that anything could write
// through is a picture that could change under whoever is drawing it.
func TrayIcon(rank desktop.Rank) []byte {
	icon := trayIcon(rank)

	out := make([]byte, len(icon))
	copy(out, icon)

	return out
}

// TrayDot is the colour of the dot each rank draws, and the absence of one for
// a rank that has nothing to say. The table is read-only.
var TrayDot = map[desktop.Rank]color.NRGBA{
	// Amber: the keys are here, and this machine is not answering for them.
	desktop.RankSoftLocked: {R: 0xd9, G: 0x9a, B: 0x06, A: 0xff},
	// Blue: news, not a fault.
	desktop.RankPeerBehind: {R: 0x2f, G: 0x6f, B: 0xd6, A: 0xff},
	// Orange: something to resolve.
	desktop.RankSyncConflict: {R: 0xe0, G: 0x6a, B: 0x10, A: 0xff},
	// Magenta: a child of the daemon is down, sync or the broker.
	desktop.RankChildDown: {R: 0xb0, G: 0x2a, B: 0x8a, A: 0xff},
	// Slate: nothing here can sign — sealed, no store, or no daemon.
	desktop.RankSealed: {R: 0x4b, G: 0x55, B: 0x63, A: 0xff},
	// Red: somebody is waiting on an answer.
	desktop.RankApproval: {R: 0xd0, G: 0x30, B: 0x30, A: 0xff},
}

var (
	trayMu    sync.Mutex
	trayCache = map[desktop.Rank][]byte{}
)

// trayIcon is the composed icon, made once per rank. A rank with no dot, or
// one whose dot could not be drawn, is the plain icon: a tray with the wrong
// badge is better than a tray with no icon at all, and the test of every rank
// is what keeps the second case from happening.
func trayIcon(rank desktop.Rank) []byte {
	dot, ok := TrayDot[rank]
	if !ok {
		return trayPNG
	}

	trayMu.Lock()
	defer trayMu.Unlock()

	if icon, ok := trayCache[rank]; ok {
		return icon
	}

	icon, err := withDot(trayPNG, dot)
	if err != nil {
		return trayPNG
	}

	trayCache[rank] = icon

	return icon
}

// withDot draws a dot with a white ring in the lower right corner of a PNG.
// The edges are sampled four by four per pixel so that the circle is round at
// the size a bar scales it down to.
func withDot(source []byte, dot color.NRGBA) ([]byte, error) {
	decoded, err := png.Decode(bytes.NewReader(source))
	if err != nil {
		return nil, fmt.Errorf("decode the tray icon: %w", err)
	}

	bounds := decoded.Bounds()
	canvas := image.NewNRGBA(bounds)
	draw.Draw(canvas, bounds, decoded, bounds.Min, draw.Src)

	size := float64(bounds.Dx())
	centre := size * 0.74
	radius := size * 0.24
	ring := size * 0.05

	white := color.NRGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff}

	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			inner, outer := coverage(float64(x-bounds.Min.X), float64(y-bounds.Min.Y),
				centre, radius-ring, radius)
			if outer == 0 {
				continue
			}

			under := canvas.NRGBAAt(x, y)
			over := blend(under, white, outer)
			canvas.SetNRGBA(x, y, blend(over, dot, inner))
		}
	}

	var out bytes.Buffer

	if err := png.Encode(&out, canvas); err != nil {
		return nil, fmt.Errorf("encode the tray icon: %w", err)
	}

	return out.Bytes(), nil
}

// coverage is how much of the pixel at x, y lies inside a circle of radius
// inner and one of radius outer, both centred at centre, centre.
func coverage(x, y, centre, inner, outer float64) (float64, float64) {
	const samples = 4

	var in, out int

	for sy := range samples {
		for sx := range samples {
			dx := x + (float64(sx)+0.5)/samples - centre
			dy := y + (float64(sy)+0.5)/samples - centre
			distance := dx*dx + dy*dy

			if distance <= outer*outer {
				out++
			}

			if distance <= inner*inner {
				in++
			}
		}
	}

	return float64(in) / samples / samples, float64(out) / samples / samples
}

// blend lays an opaque colour over another at a coverage.
func blend(under, over color.NRGBA, amount float64) color.NRGBA {
	mix := func(a, b uint8) uint8 {
		return uint8(float64(a)*(1-amount) + float64(b)*amount + 0.5)
	}

	return color.NRGBA{
		R: mix(under.R, over.R),
		G: mix(under.G, over.G),
		B: mix(under.B, over.B),
		A: mix(under.A, over.A),
	}
}
