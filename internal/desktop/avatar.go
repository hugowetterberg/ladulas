package desktop

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/hugowetterberg/ladulas/internal/svgoutline"
	"github.com/hugowetterberg/ladulas/pkg/avatar"
)

// The machine's face, made drawable by a renderer that only knows flat SVG.
//
// pkg/avatar composes two DiceBear documents into one, and the result leans on
// four things Fyne's SVG renderer (oksvg) does not do: a nested <svg> with its
// own viewBox, <use> pointing into <defs>, clip paths and masks. Fed as it is, oksvg
// draws the backdrop's first rectangle at its own unit size in a corner and
// nothing else — which is why phase 4 of the Fyne shell drew a coloured disc
// instead. Flattening is the smaller of the two fixes: the nesting becomes
// transformed groups, every <use> becomes a copy of what it names, and the
// clips are dropped, because each one clips to the whole of its own canvas
// and the image is clipped to the tile anyway. What is left is paths and
// rectangles in groups, which is the subset oksvg does draw.
//
// Two things are worked out ahead of time rather than dropped, because
// dropping them changes the picture:
//
//   - A mask becomes the mask's own shapes painted in the masked content's
//     colour. The beards draw the mouth through one — a 40% white rectangle,
//     masked to the mouth — and a mask that is ignored draws the whole
//     rectangle instead: a white veil over the backdrop, the hair and the
//     beard, which is what the desktop showed until 2026-12-14.
//   - The backdrop's mix-blend-mode:overlay becomes the colour the blend
//     would have produced over the backdrop's fill (overlay), which is exact
//     for a pattern drawn over one flat colour, and that is all Loops draws.
//
// The face is still the face — the same seed, the same features — so a
// machine looks like itself on the desktop and the phone.

// AvatarSVG is a machine's face as a flat SVG document oksvg can draw, or an
// error for an empty fingerprint or a drawing that did not parse. Results are
// kept, since a face is drawn on every refresh of the sidebar and a
// fingerprint always draws the same one.
func AvatarSVG(fingerprint string) ([]byte, error) {
	if fingerprint == "" {
		return nil, errors.New("no fingerprint to draw")
	}

	avatarCache.mu.Lock()
	defer avatarCache.mu.Unlock()

	if flat, ok := avatarCache.faces[fingerprint]; ok {
		return flat, nil
	}

	doc, err := avatar.SVG(fingerprint)
	if err != nil {
		return nil, fmt.Errorf("draw the avatar: %w", err)
	}

	flat, err := FlattenSVG([]byte(doc))
	if err != nil {
		return nil, err
	}

	// The backdrop's loops are strokes, which oksvg draws at a fixed
	// pixel width whatever size the face is shown at; outlined, they
	// scale with it (see svgoutline).
	flat, err = svgoutline.Outline(flat, svgoutline.WithResolution(avatarResolution))
	if err != nil {
		return nil, fmt.Errorf("outline the avatar: %w", err)
	}

	if avatarCache.faces == nil {
		avatarCache.faces = map[string][]byte{}
	}

	avatarCache.faces[fingerprint] = flat

	return flat, nil
}

var avatarCache struct {
	mu    sync.Mutex
	faces map[string][]byte
}

// svgNode is an element of the parsed document.
type svgNode struct {
	name     string
	attrs    []xml.Attr
	children []*svgNode
}

func (n *svgNode) attr(name string) string {
	for _, a := range n.attrs {
		if a.Name.Local == name {
			return a.Value
		}
	}

	return ""
}

// FlattenSVG rewrites an SVG document into the subset oksvg draws: nested
// <svg> elements become transformed groups, <use> becomes a copy of the
// element it names, masked content becomes the mask's shapes in the
// content's colour, overlay-blended colours are blended ahead of time, and
// <defs>, <metadata>, <clipPath> and clip-path references are dropped.
func FlattenSVG(doc []byte) ([]byte, error) {
	root, err := parseSVG(doc)
	if err != nil {
		return nil, err
	}

	ids := map[string]*svgNode{}
	collectIDs(root, ids)

	var out bytes.Buffer

	out.WriteString(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="`)
	out.WriteString(escape(orDefault(root.attr("viewBox"), "0 0 100 100")))
	out.WriteString(`">`)

	f := flattener{out: &out, ids: ids}

	for _, child := range root.children {
		if err := f.emit(child, paint{scale: 1}, 0); err != nil {
			return nil, err
		}
	}

	out.WriteString(`</svg>`)

	return out.Bytes(), nil
}

func parseSVG(doc []byte) (*svgNode, error) {
	dec := xml.NewDecoder(bytes.NewReader(doc))

	var (
		stack []*svgNode
		root  *svgNode
	)

	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return nil, fmt.Errorf("parse the avatar: %w", err)
		}

		switch t := tok.(type) {
		case xml.StartElement:
			node := &svgNode{name: t.Name.Local, attrs: t.Copy().Attr}

			if len(stack) > 0 {
				parent := stack[len(stack)-1]
				parent.children = append(parent.children, node)
			} else {
				root = node
			}

			stack = append(stack, node)
		case xml.EndElement:
			stack = stack[:len(stack)-1]
		}
	}

	if root == nil || root.name != "svg" {
		return nil, errors.New("parse the avatar: not an svg document")
	}

	return root, nil
}

func collectIDs(n *svgNode, ids map[string]*svgNode) {
	if id := n.attr("id"); id != "" {
		ids[id] = n
	}

	for _, child := range n.children {
		collectIDs(child, ids)
	}
}

// maxUseDepth bounds how far <use> may chain, so that a document whose
// references loop is an error rather than a hang.
const maxUseDepth = 32

type flattener struct {
	out *bytes.Buffer
	ids map[string]*svgNode

	// backdrop is the fill of the last rectangle drawn, which is what an
	// overlay-blended colour is blended against.
	backdrop string
}

// paint is how the colours of the elements being emitted are rewritten.
type paint struct {
	// solid replaces every fill and stroke that is not "none": the shapes
	// of a mask, drawn in the colour of what the mask lets through.
	solid string
	// overlay blends every colour over this backdrop, as
	// mix-blend-mode:overlay would have.
	overlay string
	// scale is how much the transforms above an element enlarge it, which
	// its stroke-width is multiplied by: oksvg draws a stroke at the width
	// it is written with, whatever the transforms do to the path.
	scale float64
}

func (f *flattener) emit(n *svgNode, p paint, depth int) error {
	if depth > maxUseDepth {
		return errors.New("flatten the avatar: references nest too deeply")
	}

	out := f.out

	switch n.name {
	case "defs", "metadata", "clipPath", "mask", "title", "desc", "style":
		return nil
	case "svg":
		groups, scale := openTransform(out, nestedTransform(n))
		p.scale *= scale

		out.WriteString(`<g`)
		f.writePaintAttrs(n.attrs, p, "fill", "opacity", "stroke")
		out.WriteString(`>`)

		for _, child := range n.children {
			if err := f.emit(child, p, depth); err != nil {
				return err
			}
		}

		out.WriteString(strings.Repeat(`</g>`, groups+1))

		return nil
	case "use":
		ref := strings.TrimPrefix(orDefault(n.attr("href"), hrefXlink(n)), "#")

		target, ok := f.ids[ref]
		if !ok {
			return nil
		}

		transform := n.attr("transform")
		if x, y := n.attr("x"), n.attr("y"); x != "" || y != "" {
			transform = strings.TrimSpace(transform + " translate(" +
				orDefault(x, "0") + " " + orDefault(y, "0") + ")")
		}

		groups, scale := openTransform(out, transform)

		// The <use> element's own attributes are in the coordinates
		// outside its transform, so its stroke-width is scaled before the
		// transform is counted.
		out.WriteString(`<g`)
		f.writePaintAttrs(n.attrs, p, "fill", "opacity", "stroke", "stroke-width")
		p.scale *= scale
		out.WriteString(`>`)

		// The element a <use> names is drawn as a group of its children when
		// it is a group, and as itself otherwise.
		if target.name == "g" {
			for _, child := range target.children {
				if err := f.emit(child, p, depth+1); err != nil {
					return err
				}
			}
		} else if err := f.emit(target, p, depth+1); err != nil {
			return err
		}

		out.WriteString(strings.Repeat(`</g>`, groups+1))

		return nil
	}

	if strings.Contains(n.attr("style"), "mix-blend-mode:overlay") && f.backdrop != "" {
		p.overlay = f.backdrop
	}

	groups, scale := openTransform(out, n.attr("transform"))
	p.scale *= scale

	out.WriteString(`<`)
	out.WriteString(n.name)
	f.writePaintAttrsExcept(n.attrs, p, "id", "clip-path", "mask", "class", "style", "transform")
	out.WriteString(`>`)

	if n.name == "rect" && p.solid == "" && p.overlay == "" {
		if fill := n.attr("fill"); isHexColour(fill) {
			f.backdrop = fill
		}
	}

	// Masked content is drawn as the mask's shapes, in the colour of the
	// content. That is exact for the one way DiceBear uses a mask — a flat
	// colour that covers the mask entirely — and a reasonable stand-in for
	// anything else, where drawing the content unmasked would cover whatever
	// lies under the mask's bounds.
	if mask, ok := f.maskOf(n); ok {
		inner := p
		inner.solid = orDefault(firstPaint(n), "#000000")

		if p.solid == "" {
			inner.solid = f.repaint(inner.solid, p)
		} else {
			inner.solid = p.solid
		}

		for _, child := range mask.children {
			if err := f.emit(child, inner, depth+1); err != nil {
				return err
			}
		}
	} else {
		for _, child := range n.children {
			if err := f.emit(child, p, depth); err != nil {
				return err
			}
		}
	}

	out.WriteString(`</`)
	out.WriteString(n.name)
	out.WriteString(`>`)
	out.WriteString(strings.Repeat(`</g>`, groups))

	return nil
}

// maskOf is the mask an element is drawn through, if any.
func (f *flattener) maskOf(n *svgNode) (*svgNode, bool) {
	ref := n.attr("mask")
	if !strings.HasPrefix(ref, "url(#") || !strings.HasSuffix(ref, ")") {
		return nil, false
	}

	mask, ok := f.ids[strings.TrimSuffix(strings.TrimPrefix(ref, "url(#"), ")")]
	if !ok || mask.name != "mask" {
		return nil, false
	}

	return mask, true
}

// firstPaint is the first fill or stroke colour in an element or under it.
func firstPaint(n *svgNode) string {
	for _, name := range []string{"fill", "stroke"} {
		if v := n.attr(name); v != "" && v != "none" {
			return v
		}
	}

	for _, child := range n.children {
		if v := firstPaint(child); v != "" {
			return v
		}
	}

	return ""
}

// repaint is a colour as the paint draws it.
func (f *flattener) repaint(colour string, p paint) string {
	if colour == "" || colour == "none" {
		return colour
	}

	if p.solid != "" {
		return p.solid
	}

	if p.overlay != "" {
		return overlay(p.overlay, colour)
	}

	return colour
}

func (f *flattener) writePaintAttrs(attrs []xml.Attr, p paint, keep ...string) {
	for _, a := range attrs {
		for _, k := range keep {
			if a.Name.Local == k && a.Name.Space == "" {
				f.writePaintAttr(a, p)
			}
		}
	}
}

func (f *flattener) writePaintAttrsExcept(attrs []xml.Attr, p paint, drop ...string) {
	for _, a := range attrs {
		if a.Name.Space != "" || a.Name.Local == "xmlns" {
			continue
		}

		dropped := false

		for _, d := range drop {
			if a.Name.Local == d {
				dropped = true
			}
		}

		if !dropped {
			f.writePaintAttr(a, p)
		}
	}
}

func (f *flattener) writePaintAttr(a xml.Attr, p paint) {
	switch a.Name.Local {
	case "fill", "stroke":
		a.Value = f.repaint(a.Value, p)
	case "stroke-width":
		if width, err := strconv.ParseFloat(a.Value, 64); err == nil && p.scale != 1 {
			a.Value = trim(width * p.scale)
		}
	}

	writeAttr(f.out, a)
}

// overlay is the colour mix-blend-mode:overlay draws when top is painted
// over backdrop: the backdrop's dark channels multiplied, its light ones
// screened. A colour that is not a hex colour comes back unchanged.
func overlay(backdrop, top string) string {
	b, okB := parseHex(backdrop)
	t, okT := parseHex(top)

	if !okB || !okT {
		return top
	}

	var mixed [3]float64

	for i := range mixed {
		if b[i] <= 0.5 {
			mixed[i] = 2 * b[i] * t[i]
		} else {
			mixed[i] = 1 - 2*(1-b[i])*(1-t[i])
		}
	}

	return fmt.Sprintf("#%02x%02x%02x",
		channel(mixed[0]), channel(mixed[1]), channel(mixed[2]))
}

func channel(v float64) int {
	return int(math.Round(math.Max(0, math.Min(1, v)) * 255))
}

func isHexColour(s string) bool {
	_, ok := parseHex(s)

	return ok
}

// parseHex reads #rgb and #rrggbb as channels from 0 to 1.
func parseHex(s string) ([3]float64, bool) {
	var rgb [3]float64

	hex := strings.TrimPrefix(s, "#")
	if hex == s {
		return rgb, false
	}

	if len(hex) == 3 {
		hex = string([]byte{hex[0], hex[0], hex[1], hex[1], hex[2], hex[2]})
	}

	if len(hex) != 6 {
		return rgb, false
	}

	for i := range rgb {
		v, err := strconv.ParseUint(hex[i*2:i*2+2], 16, 8)
		if err != nil {
			return rgb, false
		}

		rgb[i] = float64(v) / 255
	}

	return rgb, true
}

var transformStep = regexp.MustCompile(`([a-zA-Z]+)\s*\(([^)]*)\)`)

// openTransform writes a transform list as nested groups, one transform
// each with its arguments comma-separated, and says how many it opened and
// how much they enlarge what is inside them. oksvg reads neither a list of
// transforms in one attribute, nor arguments separated by spaces, nor a
// one-argument scale, and DiceBear writes all three.
func openTransform(out *bytes.Buffer, transform string) (int, float64) {
	steps := transformStep.FindAllStringSubmatch(transform, -1)
	scale := 1.0

	for _, step := range steps {
		fields := strings.Fields(strings.ReplaceAll(step[2], ",", " "))

		// The one-argument forms are spelled out, because oksvg drops a
		// scale with one argument rather than reading it as uniform.
		if len(fields) == 1 {
			switch step[1] {
			case "scale":
				fields = append(fields, fields[0])
			case "translate":
				fields = append(fields, "0")
			}
		}

		scale *= stepScale(step[1], fields)

		args := strings.Join(fields, ",")

		out.WriteString(`<g transform="`)
		out.WriteString(escape(step[1] + "(" + args + ")"))
		out.WriteString(`">`)
	}

	return len(steps), scale
}

// stepScale is how much one transform enlarges an area's side, on
// average: the square root of the area it scales by.
func stepScale(name string, fields []string) float64 {
	switch {
	case name == "scale" && len(fields) == 2:
		return math.Sqrt(math.Abs(number(fields[0], 1) * number(fields[1], 1)))
	case name == "matrix" && len(fields) == 6:
		a, b := number(fields[0], 1), number(fields[1], 0)
		c, d := number(fields[2], 0), number(fields[3], 1)

		return math.Sqrt(math.Abs(a*d - b*c))
	default:
		return 1
	}
}

func hrefXlink(n *svgNode) string {
	for _, a := range n.attrs {
		if a.Name.Local == "href" {
			return a.Value
		}
	}

	return ""
}

// nestedTransform is what a nested <svg> does to its contents, as a
// transform: placed at x,y, and its viewBox scaled into width by height.
// preserveAspectRatio's slice takes the larger scale and meet the smaller,
// centred as xMidYMid says, which is the only alignment DiceBear writes.
func nestedTransform(n *svgNode) string {
	x := number(n.attr("x"), 0)
	y := number(n.attr("y"), 0)

	box := strings.Fields(strings.ReplaceAll(n.attr("viewBox"), ",", " "))
	if len(box) != 4 {
		return fmt.Sprintf("translate(%s %s)", trim(x), trim(y))
	}

	minX, minY := number(box[0], 0), number(box[1], 0)
	boxW, boxH := number(box[2], 1), number(box[3], 1)
	width := number(n.attr("width"), boxW)
	height := number(n.attr("height"), boxH)

	if boxW <= 0 || boxH <= 0 {
		return fmt.Sprintf("translate(%s %s)", trim(x), trim(y))
	}

	sx, sy := width/boxW, height/boxH
	scale := min(sx, sy)

	if strings.Contains(n.attr("preserveAspectRatio"), "slice") {
		scale = max(sx, sy)
	}

	offX := x + (width-boxW*scale)/2 - minX*scale
	offY := y + (height-boxH*scale)/2 - minY*scale

	return fmt.Sprintf("translate(%s %s) scale(%s)",
		trim(offX), trim(offY), trim(scale))
}

func number(s string, fallback float64) float64 {
	v, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(s), "px"), 64)
	if err != nil {
		return fallback
	}

	return v
}

func trim(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

func orDefault(v, fallback string) string {
	if v == "" {
		return fallback
	}

	return v
}

func writeAttr(out *bytes.Buffer, a xml.Attr) {
	out.WriteString(` `)
	out.WriteString(a.Name.Local)
	out.WriteString(`="`)
	out.WriteString(escape(a.Value))
	out.WriteString(`"`)
}

var attrEscaper = strings.NewReplacer(
	"&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")

func escape(s string) string {
	return attrEscaper.Replace(s)
}

// avatarResolution is the size the face is outlined at. The largest it is
// shown is the unlock gate's face, a little over a hundred points, so 512
// keeps the flattened curves finer than a pixel on a 4x screen, at a third
// of the default's size.
const avatarResolution = 512
