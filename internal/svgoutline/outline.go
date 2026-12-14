// Package svgoutline rewrites an SVG document so that it has no strokes,
// only filled shapes, which is what makes it draw at the right weight in
// Fyne.
//
// Fyne draws SVG through oksvg, and oksvg takes stroke-width in output
// pixels: it scales a path's points by the viewBox and every transform
// above it, and never scales the width of the line drawn along them. So a
// stroke-width of 2 in a 24-unit icon is two pixels whatever size the icon
// is drawn at — too heavy at sixteen pixels on an ordinary screen, too
// light on a HiDPI one, and centred on coordinates that land between
// pixels, which is the fuzz. The avatar backdrop's 8-unit loops came out
// as fat wedges in a 34-point disc for the same reason.
//
// The cure is to do oksvg's stroking once, at a size where a pixel is a
// small fraction of the drawing, and keep the outlines it produces: a
// stroke becomes the filled polygon around it, and polygons scale with the
// viewBox like everything else. The drawing is captured by handing oksvg a
// rasterx.Scanner that records what it is asked to fill instead of
// filling it, so the shapes, caps, joins and opacities are oksvg's own and
// nothing here reimplements them.
package svgoutline

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"math"
	"strconv"
	"strings"

	"github.com/fyne-io/oksvg"
	"github.com/srwiley/rasterx"
	"golang.org/x/image/math/fixed"
)

// DefaultResolution is how many units the outlined document spans along
// its longer side. Curves are flattened into straight segments at this
// resolution, so it has to be comfortably above any size the drawing is
// shown at; 1024 is more than a 4x screen asks of a 256-point picture.
const DefaultResolution = 1024

// Option changes how a document is outlined.
type Option func(*settings)

type settings struct {
	resolution int
}

// WithResolution sets how many units the outlined document spans along its
// longer side (DefaultResolution).
func WithResolution(units int) Option {
	return func(s *settings) {
		s.resolution = units
	}
}

// Outline is the document with every stroke turned into the filled shape
// it covers, and every fill flattened into straight segments, in a viewBox
// of the same aspect scaled to the resolution. Gradients are not
// supported, and a document that uses one is an error. A stroke-width is
// read in the viewBox's units: one under a transform that scales is drawn
// as though the transform did not, as oksvg would draw it.
func Outline(doc []byte, opts ...Option) ([]byte, error) {
	s := settings{resolution: DefaultResolution}

	for _, opt := range opts {
		opt(&s)
	}

	icon, err := oksvg.ReadIconStream(bytes.NewReader(doc), oksvg.IgnoreErrorMode)
	if err != nil {
		return nil, fmt.Errorf("read the svg: %w", err)
	}

	box := icon.ViewBox
	if box.W <= 0 || box.H <= 0 {
		return nil, errors.New("read the svg: no viewBox")
	}

	scale := float64(s.resolution) / math.Max(box.W, box.H)
	w, h := box.W*scale, box.H*scale

	icon.SetTarget(0, 0, w, h)

	// oksvg strokes at LineWidth output units, unscaled by the target or by
	// any transform. The target's scale is applied here; a scale inside the
	// document is not visible from outside oksvg and is the document's to
	// bake into its own stroke-width, which is what desktop.FlattenSVG does.
	for i := range icon.SVGPaths {
		style := &icon.SVGPaths[i].PathStyle
		style.LineWidth *= scale
		style.DashOffset *= scale

		for j := range style.Dash {
			style.Dash[j] *= scale
		}
	}

	rec := recorder{}
	dasher := rasterx.NewDasher(int(math.Ceil(w)), int(math.Ceil(h)), &rec)

	icon.Draw(dasher, 1)

	if rec.err != nil {
		return nil, rec.err
	}

	var out bytes.Buffer

	fmt.Fprintf(&out, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %s %s">`,
		num(w), num(h))

	for _, shape := range rec.shapes {
		shape.write(&out)
	}

	out.WriteString(`</svg>`)

	return out.Bytes(), nil
}

type shape struct {
	colour  color.NRGBA
	subpath [][]fixed.Point26_6
}

func (s shape) write(out *bytes.Buffer) {
	var d strings.Builder

	for _, cycle := range cycles(s.subpath) {
		for i, p := range cycle {
			if i == 0 {
				d.WriteString("M")
			} else {
				d.WriteString("L")
			}

			d.WriteString(fx(p.X))
			d.WriteString(" ")
			d.WriteString(fx(p.Y))
		}

		d.WriteString("Z")
	}

	if d.Len() == 0 {
		return
	}

	fmt.Fprintf(out, `<path d="%s" fill="#%02x%02x%02x"`,
		d.String(), s.colour.R, s.colour.G, s.colour.B)

	if s.colour.A != 0xff {
		fmt.Fprintf(out, ` fill-opacity="%s"`, num(float64(s.colour.A)/0xff))
	}

	out.WriteString(`/>`)
}

type edge struct {
	from, to fixed.Point26_6
}

// cycles chains the edges a shape was drawn with into closed loops.
//
// The rasterizer behind Fyne fills an unordered set of edges — it never
// closes a subpath — and the stroker leans on that, handing over each side
// of a stroke as its own two-point subpath. SVG closes every subpath it
// fills, so writing those as they came would add an edge back along each
// one and cancel it out. Following each edge into the next one that starts
// where it ends turns the set back into loops; any decomposition of a
// balanced set of edges into loops has the same winding everywhere, so
// which edge is followed when several meet does not matter. A loop that
// cannot be closed is written as it is, which is where SVG and the
// rasterizer would have disagreed anyway.
func cycles(subpaths [][]fixed.Point26_6) [][]fixed.Point26_6 {
	var edges []edge

	for _, points := range subpaths {
		for i := 1; i < len(points); i++ {
			if points[i] != points[i-1] {
				edges = append(edges, edge{points[i-1], points[i]})
			}
		}
	}

	from := map[fixed.Point26_6][]int{}

	for i := len(edges) - 1; i >= 0; i-- {
		from[edges[i].from] = append(from[edges[i].from], i)
	}

	used := make([]bool, len(edges))

	var loops [][]fixed.Point26_6

	for start := range edges {
		if used[start] {
			continue
		}

		used[start] = true
		loop := []fixed.Point26_6{edges[start].from, edges[start].to}
		at := edges[start].to

		for at != edges[start].from {
			next := -1
			waiting := from[at]

			for len(waiting) > 0 {
				candidate := waiting[len(waiting)-1]
				waiting = waiting[:len(waiting)-1]

				if !used[candidate] {
					next = candidate

					break
				}
			}

			from[at] = waiting

			if next < 0 {
				break
			}

			used[next] = true
			at = edges[next].to
			loop = append(loop, at)
		}

		if len(loop) > 3 || (len(loop) == 3 && loop[2] != loop[0]) {
			// The closing point repeats the first; Z says that.
			if loop[len(loop)-1] == loop[0] {
				loop = loop[:len(loop)-1]
			}

			loops = append(loops, loop)
		}
	}

	return loops
}

// recorder is a rasterx.Scanner that keeps the polygons it is asked to
// fill, with their colour, rather than filling them.
type recorder struct {
	current shape
	shapes  []shape
	err     error
}

func (r *recorder) Start(a fixed.Point26_6) {
	r.current.subpath = append(r.current.subpath, []fixed.Point26_6{a})
}

func (r *recorder) Line(b fixed.Point26_6) {
	if len(r.current.subpath) == 0 {
		r.Start(b)

		return
	}

	last := len(r.current.subpath) - 1
	r.current.subpath[last] = append(r.current.subpath[last], b)
}

func (r *recorder) Draw() {
	r.shapes = append(r.shapes, r.current)
	r.current = shape{colour: r.current.colour}
}

func (r *recorder) GetPathExtent() fixed.Rectangle26_6 {
	// Only gradients in object bounding box units ask, and those are
	// refused in SetColor.
	return fixed.Rectangle26_6{}
}

func (r *recorder) SetBounds(_, _ int) {
	// Nothing is drawn, so there is nothing to bound.
}

func (r *recorder) SetColor(c interface{}) {
	solid, ok := c.(color.Color)
	if !ok {
		r.err = errors.New("outline the svg: gradients are not supported")

		return
	}

	r.current.colour, _ = color.NRGBAModel.Convert(solid).(color.NRGBA)
}

func (r *recorder) SetWinding(_ bool) {
	// Fyne draws with rasterx's ScannerGV, which only knows the nonzero
	// rule, and so does the outlined document; there is nothing to keep.
}

func (r *recorder) Clear() {
	r.current.subpath = nil
}

func (r *recorder) SetClip(_ image.Rectangle) {
	// Nothing is drawn, so there is nothing to clip.
}

func fx(v fixed.Int26_6) string {
	return num(float64(v) / 64)
}

func num(v float64) string {
	return strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64)
}
