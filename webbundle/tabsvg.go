package webbundle

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// tabSide is the side of the tab SVG's view box, in user units.
const tabSide = 100

// tabSVG is the any composition as an SVG, the shell's rel=icon SVG: Fill
// full-bleed, then the mark nested in the centred tileBox, or Brand.Tile
// nested full-bleed, with currentColor the ink. A favicon is loaded as an
// image, so no page colour reaches it and the bare mark would draw black.
func (br *brandArt) tabSVG() ([]byte, error) {
	art, box := br.mark, tileBox
	if br.tile != nil {
		art, box = *br.tile, fullBleed
	}
	var buf bytes.Buffer
	e := xml.NewEncoder(&buf)
	side := strconv.Itoa(tabSide)
	ink := hexOf(inkFor(br.fill))
	root := xml.StartElement{Name: xml.Name{Space: svgNS, Local: "svg"}, Attr: []xml.Attr{
		attr("viewBox", "0 0 "+side+" "+side), attr("color", ink),
	}}
	rect := xml.StartElement{Name: xml.Name{Local: "rect"}, Attr: []xml.Attr{
		attr("width", side), attr("height", side), attr(fillProperty, hexOf(br.fill)),
	}}
	err := errors.Join(e.EncodeToken(root), e.EncodeToken(rect), e.EncodeToken(rect.End()))
	if err == nil {
		err = nestArt(e, art, box, br.tile == nil, ink)
	}
	if err == nil {
		err = errors.Join(e.EncodeToken(root.End()), e.Close())
	}
	if err != nil {
		return nil, fmt.Errorf("webbundle: %s %s: writing the tab SVG: %w", art.field, art.file, err)
	}
	return buf.Bytes(), nil
}

func attr(name, value string) xml.Attr {
	return xml.Attr{Name: xml.Name{Local: name}, Value: value}
}

// nestArt writes a's root element, checked by checkSVG, as an <svg> fit in
// the centred box of that fraction of the side, its children copied, each
// element in the SVG namespace: oksvg reads an element by its local name
// alone. A mark's root that sets no fill gains fill="currentColor", since
// the PNG paints a fill-less shape in the ink and a browser paints it black.
// A root transform moves to a <g> around the children, since oksvg applies
// it in the view box's space and a browser in the parent's.
func nestArt(e *xml.Encoder, a svgArt, box float64, mark bool, ink string) error {
	d := xml.NewDecoder(bytes.NewReader(a.body))
	root, err := rootElement(d, ink)
	if err != nil {
		return err
	}
	var moved []xml.Attr
	root.Attr, moved = nestedRootAttrs(root.Attr, box, mark)
	open := []xml.StartElement{root}
	if moved != nil {
		open = append(open, xml.StartElement{Name: xml.Name{Local: "g"}, Attr: moved})
	}
	for _, se := range open {
		if err := e.EncodeToken(se); err != nil {
			return err
		}
	}
	if err := copyChildren(e, d, ink); err != nil {
		return err
	}
	for _, se := range slices.Backward(open) {
		if err := e.EncodeToken(se.End()); err != nil {
			return err
		}
	}
	return nil
}

// copyChildren copies d's tokens up to the end tag of the element just
// read, each element as svgElement writes it, and that end tag left out.
func copyChildren(e *xml.Encoder, d *xml.Decoder, ink string) error {
	for depth := 1; ; {
		tok, err := d.Token()
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			tok, depth = svgElement(t, ink), depth+1
		case xml.EndElement:
			depth--
			if depth == 0 {
				return nil
			}
			tok = xml.EndElement{Name: xml.Name{Local: t.Name.Local}}
		case xml.CharData:
		default:
			continue
		}
		if err := e.EncodeToken(tok); err != nil {
			return err
		}
	}
}

// rootElement reads d up to its first element, as svgElement writes it.
func rootElement(d *xml.Decoder, ink string) (xml.StartElement, error) {
	for {
		tok, err := d.Token()
		if err != nil {
			return xml.StartElement{}, err
		}
		if se, ok := tok.(xml.StartElement); ok {
			return svgElement(se, ink), nil
		}
	}
}

// caseFolded are the attribute names the PNG's drawing reads in any case,
// as oksvg lower-cases a name before reading it (icon_cursor.go PushState),
// while a browser matches each exactly.
var caseFolded = append([]string{styleAttr, "transform"}, paintProperties...)

// svgElement is se as the browser must read it to draw what the PNG draws:
// in the output's default SVG namespace, without its namespace declarations
// (the encoder declares each namespace an attribute it writes is in), each
// caseFolded name lower-cased, and currentColor in each value replaced by
// ink, as oksvg's ReadReplacingCurrentColor does to the bytes. A name
// written twice keeps its last value, which oksvg reads, or for style both
// declarations in order; a browser refuses an element repeating a name.
func svgElement(se xml.StartElement, ink string) xml.StartElement {
	out := xml.StartElement{Name: xml.Name{Local: se.Name.Local}}
	for _, a := range se.Attr {
		if a.Name.Space == "xmlns" || a.Name.Space == "" && a.Name.Local == "xmlns" {
			continue
		}
		if a.Name.Space == "" && containsFold(caseFolded, a.Name.Local) {
			a.Name.Local = strings.ToLower(a.Name.Local)
		}
		a.Value = strings.ReplaceAll(a.Value, currentColor, ink)
		i := slices.IndexFunc(out.Attr, func(o xml.Attr) bool { return o.Name == a.Name })
		switch {
		case i < 0:
			out.Attr = append(out.Attr, a)
		case a.Name == xml.Name{Local: styleAttr}:
			out.Attr[i].Value += ";" + a.Value
		default:
			out.Attr[i].Value = a.Value
		}
	}
	return out
}

// placement are the root attributes nestedRootAttrs replaces.
var placement = []string{"x", "y", "width", "height", "viewBox", "preserveAspectRatio", "overflow"}

// nestedRootAttrs places the art's root in the box: its view box kept, or
// made from its width and height, and its own placement dropped, since the
// PNG fits the view box uniformly and centred whatever they say, as the
// default xMidYMid meet does, and draws past the view box, as overflow
// visible does. moved is the root's transform, nil when it sets none.
func nestedRootAttrs(attrs []xml.Attr, box float64, mark bool) (out, moved []xml.Attr) {
	side := box * tabSide
	offset := strconv.FormatFloat((tabSide-side)/2, 'f', -1, 64)
	length := strconv.FormatFloat(side, 'f', -1, 64)
	own := map[string]string{}
	kept := make([]xml.Attr, 0, len(attrs))
	fill := false
	for _, a := range attrs {
		switch {
		case a.Name.Space == "" && slices.Contains(placement, a.Name.Local):
			own[a.Name.Local] = a.Value
			continue
		case a.Name == xml.Name{Local: "transform"}:
			moved = []xml.Attr{a}
			continue
		}
		fill = fill || a.Name.Space == "" && (a.Name.Local == fillProperty || a.Name.Local == styleAttr && styleSetsFill(a.Value))
		kept = append(kept, a)
	}
	vb, ok := own["viewBox"]
	if !ok {
		vb = "0 0 " + own["width"] + " " + own["height"]
	}
	out = append([]xml.Attr{attr("x", offset), attr("y", offset), attr("width", length), attr("height", length), attr("viewBox", vb), attr("overflow", "visible")}, kept...)
	if mark && !fill {
		out = append(out, attr(fillProperty, currentColor))
	}
	return out, moved
}

func styleSetsFill(style string) bool {
	for name := range styleDeclarations(style) {
		if name == fillProperty {
			return true
		}
	}
	return false
}
