package kit

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"math"
	"sync"
	"sync/atomic"

	"fyne.io/fyne/v2"
	"github.com/fyne-io/oksvg"
	"github.com/srwiley/rasterx"
)

// Raster is an SVG drawn once into a bitmap of a given pixel size, for a
// canvas.Image to show as an image.Image rather than as an SVG resource.
//
// The difference is what a refresh costs. Fyne's canvas.Image parses an SVG
// resource again on every Refresh, only to learn its aspect ratio
// (updateAspectAndMinSize), and draws it again on every Resize; a bitmap is
// measured from its bounds and scaled on the GPU. A page builds its faces and
// icons each time it is drawn, so parsing was paid per face per build — the
// bulk of a window found at 2.6 GB of Go heap (2026-12-15). Here the parse and
// the drawing happen once per document and size, and every later build reuses
// the bitmap.
//
// name keys the cache, and has to name the document and everything that
// changes it — a colour, a stroke width — the way a Fyne resource's name
// does. pixels is the side of the square the drawing is fitted into, in
// device pixels (PixelSide), so the scale is part of the key. The cache is
// bounded (RasterCacheSize), and a document that cannot be drawn is an error.
func Raster(name string, doc []byte, pixels int) (image.Image, error) {
	if pixels <= 0 {
		return nil, errors.New("draw the svg: no size")
	}

	key := rasterKey{name: name, pixels: pixels}

	rasters.mu.Lock()
	img, ok := rasters.drawn[key]
	rasters.mu.Unlock()

	if ok {
		return img, nil
	}

	img, err := drawSVG(doc, pixels)
	if err != nil {
		return nil, err
	}

	rasterDraws.Add(1)

	rasters.mu.Lock()
	defer rasters.mu.Unlock()

	if have, ok := rasters.drawn[key]; ok {
		return have, nil
	}

	if rasters.drawn == nil {
		rasters.drawn = map[rasterKey]image.Image{}
	}

	// Oldest out first: a window draws a bounded set of faces and icons at
	// one or two scales, so the bound is met only by a mesh of many
	// machines, and then what goes is what was drawn longest ago.
	for len(rasters.order) >= RasterCacheSize {
		delete(rasters.drawn, rasters.order[0])
		rasters.order = rasters.order[1:]
	}

	rasters.drawn[key] = img
	rasters.order = append(rasters.order, key)

	return img, nil
}

// CachedRaster is the bitmap Raster drew for name at pixels, if it is still
// kept, for a caller whose document is itself expensive to make.
func CachedRaster(name string, pixels int) (image.Image, bool) {
	rasters.mu.Lock()
	defer rasters.mu.Unlock()

	img, ok := rasters.drawn[rasterKey{name: name, pixels: pixels}]

	return img, ok
}

// RasterCacheSize is how many bitmaps Raster keeps. A face at 120 points on
// a 2x screen is under a quarter of a megabyte, and most are icons of a few
// kilobytes.
const RasterCacheSize = 512

type rasterKey struct {
	name   string
	pixels int
}

var rasters struct {
	mu    sync.Mutex
	drawn map[rasterKey]image.Image
	order []rasterKey
}

// rasterDraws counts the documents Raster has parsed and drawn, for the tests
// that hold it to drawing each one once.
var rasterDraws atomic.Int64

// RasterDraws is how many times Raster has parsed and drawn a document since
// the process started.
func RasterDraws() int64 {
	return rasterDraws.Load()
}

// PixelSide is how many device pixels a square of side points covers on the
// screens this application draws on: the most of any of its windows, so a
// window on a HiDPI screen gets a sharp bitmap and an ordinary one scales it
// down. With no window to ask, it assumes a 2x screen, as Fyne's own SVG
// drawing does.
func PixelSide(side float32) int {
	most := 0

	if a := fyne.CurrentApp(); a != nil {
		for _, w := range a.Driver().AllWindows() {
			c := w.Canvas()
			if c == nil {
				continue
			}

			x, _ := c.PixelCoordinateForPosition(fyne.NewPos(side, side))
			most = max(most, x)
		}
	}

	if most <= 0 {
		most = int(math.Ceil(float64(side) * 2))
	}

	return most
}

// drawSVG parses doc and draws it fitted, centred, into a square of pixels.
func drawSVG(doc []byte, pixels int) (img image.Image, err error) {
	icon, err := oksvg.ReadIconStream(bytes.NewReader(doc), oksvg.IgnoreErrorMode)
	if err != nil {
		return nil, fmt.Errorf("read the svg: %w", err)
	}

	box := icon.ViewBox
	if box.W <= 0 || box.H <= 0 {
		return nil, errors.New("read the svg: no viewBox")
	}

	w, h := float64(pixels), float64(pixels)
	if aspect := box.W / box.H; aspect > 1 {
		h = w / aspect
	} else {
		w = h * aspect
	}

	icon.SetTarget((float64(pixels)-w)/2, (float64(pixels)-h)/2, w, h)

	out := image.NewRGBA(image.Rect(0, 0, pixels, pixels))
	scanner := rasterx.NewScannerGV(pixels, pixels, out, out.Bounds())
	raster := rasterx.NewDasher(pixels, pixels, scanner)

	// oksvg panics on some malformed documents rather than returning an
	// error; Fyne's own drawing recovers the same way.
	defer func() {
		if r := recover(); r != nil {
			img, err = nil, fmt.Errorf("draw the svg: %v", r)
		}
	}()

	icon.Draw(raster, 1)

	return out, nil
}
