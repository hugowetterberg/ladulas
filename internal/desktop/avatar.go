package desktop

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/hugowetterberg/ladulas/pkg/avatar"
)

// The machine's face, made drawable by a renderer that only knows flat SVG.
//
// pkg/avatar composes two DiceBear documents into one, and the result leans on
// three things Fyne's SVG renderer (oksvg) does not do: a nested <svg> with its
// own viewBox, <use> pointing into <defs>, and clip paths. Fed as it is, oksvg
// draws the backdrop's first rectangle at its own unit size in a corner and
// nothing else — which is why phase 4 of the Fyne shell drew a coloured disc
// instead. Flattening is the smaller of the two fixes: the nesting becomes
// transformed groups, every <use> becomes a copy of what it names, and the
// clips are dropped, because each one clips to the whole of its own canvas
// and the image is clipped to the tile anyway. What is left is paths and
// rectangles in groups, which is the subset oksvg does draw.
//
// The one thing lost is the backdrop's mix-blend-mode, which oksvg ignores:
// the pattern's overlay strokes are drawn faint instead (overlayOpacity).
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
// element it names, and <defs>, <metadata>, <clipPath> and clip-path
// references are dropped.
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

	for _, child := range root.children {
		if err := emit(&out, child, ids, 0); err != nil {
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

// overlayOpacity is how faint an overlay-blended group is drawn.
const overlayOpacity = "0.3"

// maxUseDepth bounds how far <use> may chain, so that a document whose
// references loop is an error rather than a hang.
const maxUseDepth = 32

func emit(out *bytes.Buffer, n *svgNode, ids map[string]*svgNode, depth int) error {
	if depth > maxUseDepth {
		return errors.New("flatten the avatar: references nest too deeply")
	}

	switch n.name {
	case "defs", "metadata", "clipPath", "title", "desc", "style":
		return nil
	case "svg":
		groups := openTransform(out, nestedTransform(n))

		out.WriteString(`<g`)
		writeAttrs(out, n.attrs, "fill", "opacity", "stroke")
		out.WriteString(`>`)

		for _, child := range n.children {
			if err := emit(out, child, ids, depth); err != nil {
				return err
			}
		}

		out.WriteString(strings.Repeat(`</g>`, groups+1))

		return nil
	case "use":
		ref := strings.TrimPrefix(orDefault(n.attr("href"), hrefXlink(n)), "#")

		target, ok := ids[ref]
		if !ok {
			return nil
		}

		transform := n.attr("transform")
		if x, y := n.attr("x"), n.attr("y"); x != "" || y != "" {
			transform = strings.TrimSpace(transform + " translate(" +
				orDefault(x, "0") + " " + orDefault(y, "0") + ")")
		}

		groups := openTransform(out, transform)

		out.WriteString(`<g`)
		writeAttrs(out, n.attrs, "fill", "opacity", "stroke", "stroke-width")
		out.WriteString(`>`)

		// The element a <use> names is drawn as a group of its children when
		// it is a group, and as itself otherwise.
		if target.name == "g" {
			for _, child := range target.children {
				if err := emit(out, child, ids, depth+1); err != nil {
					return err
				}
			}
		} else if err := emit(out, target, ids, depth+1); err != nil {
			return err
		}

		out.WriteString(strings.Repeat(`</g>`, groups+1))

		return nil
	}

	groups := openTransform(out, n.attr("transform"))

	out.WriteString(`<`)
	out.WriteString(n.name)
	writeAttrsExcept(out, n.attrs, "id", "clip-path", "class", "style", "transform")

	// oksvg has no blend modes. The backdrop's pattern is drawn in overlay,
	// which on its saturated colours mostly lightens and darkens a little,
	// so it is approximated as the same strokes made faint.
	if strings.Contains(n.attr("style"), "mix-blend-mode:overlay") && n.attr("opacity") == "" {
		out.WriteString(` opacity="` + overlayOpacity + `"`)
	}

	out.WriteString(`>`)

	for _, child := range n.children {
		if err := emit(out, child, ids, depth); err != nil {
			return err
		}
	}

	out.WriteString(`</`)
	out.WriteString(n.name)
	out.WriteString(`>`)
	out.WriteString(strings.Repeat(`</g>`, groups))

	return nil
}

var transformStep = regexp.MustCompile(`([a-zA-Z]+)\s*\(([^)]*)\)`)

// openTransform writes a transform list as nested groups, one transform
// each with its arguments comma-separated, and says how many it opened.
// oksvg reads neither a list of transforms in one attribute, nor arguments
// separated by spaces, nor a one-argument scale, and DiceBear writes all
// three.
func openTransform(out *bytes.Buffer, transform string) int {
	steps := transformStep.FindAllStringSubmatch(transform, -1)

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

		args := strings.Join(fields, ",")

		out.WriteString(`<g transform="`)
		out.WriteString(escape(step[1] + "(" + args + ")"))
		out.WriteString(`">`)
	}

	return len(steps)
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

func writeAttrs(out *bytes.Buffer, attrs []xml.Attr, keep ...string) {
	for _, a := range attrs {
		for _, k := range keep {
			if a.Name.Local == k && a.Name.Space == "" {
				writeAttr(out, a)
			}
		}
	}
}

func writeAttrsExcept(out *bytes.Buffer, attrs []xml.Attr, drop ...string) {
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
			writeAttr(out, a)
		}
	}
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
