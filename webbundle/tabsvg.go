package webbundle

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"slices"
	"strconv"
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
	root := xml.StartElement{Name: xml.Name{Space: svgNS, Local: "svg"}, Attr: []xml.Attr{
		attr("viewBox", "0 0 "+side+" "+side), attr("color", hexOf(inkFor(br.fill))),
	}}
	rect := xml.StartElement{Name: xml.Name{Local: "rect"}, Attr: []xml.Attr{
		attr("width", side), attr("height", side), attr(fillProperty, hexOf(br.fill)),
	}}
	err := errors.Join(e.EncodeToken(root), e.EncodeToken(rect), e.EncodeToken(rect.End()))
	if err == nil {
		err = nestArt(e, art, box, br.tile == nil)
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
// the centred box of that fraction of the side, its children copied as
// written. A mark's root that sets no fill gains fill="currentColor", since
// the PNG paints a fill-less shape in the ink and a browser paints it black.
// Every element is written in the SVG namespace: oksvg reads an element by
// its local name alone, so the browser then draws what the PNG draws.
func nestArt(e *xml.Encoder, a svgArt, box float64, mark bool) error {
	d := xml.NewDecoder(bytes.NewReader(a.body))
	root, err := rootElement(d)
	if err != nil {
		return err
	}
	root.Attr = nestedRootAttrs(root.Attr, box, mark)
	if err := e.EncodeToken(root); err != nil {
		return err
	}
	for depth := 1; depth > 0; {
		tok, err := d.Token()
		if err != nil {
			return err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			tok, depth = svgElement(t), depth+1
		case xml.EndElement:
			tok, depth = xml.EndElement{Name: xml.Name{Local: t.Name.Local}}, depth-1
		case xml.CharData:
		default:
			continue
		}
		if err := e.EncodeToken(tok); err != nil {
			return err
		}
	}
	return nil
}

// rootElement reads d up to its first element, as svgElement writes it.
func rootElement(d *xml.Decoder) (xml.StartElement, error) {
	for {
		tok, err := d.Token()
		if err != nil {
			return xml.StartElement{}, err
		}
		if se, ok := tok.(xml.StartElement); ok {
			return svgElement(se), nil
		}
	}
}

// svgElement is se in the output's default SVG namespace, without its
// namespace declarations: the encoder declares each namespace an attribute
// it writes is in.
func svgElement(se xml.StartElement) xml.StartElement {
	out := xml.StartElement{Name: xml.Name{Local: se.Name.Local}}
	for _, a := range se.Attr {
		if a.Name.Space != "xmlns" && (a.Name.Space != "" || a.Name.Local != "xmlns") {
			out.Attr = append(out.Attr, a)
		}
	}
	return out
}

// placement are the root attributes nestedRootAttrs replaces.
var placement = []string{"x", "y", "width", "height", "viewBox", "preserveAspectRatio"}

// nestedRootAttrs places the art's root in the box: its view box kept, or
// made from its width and height, and its own placement dropped, since the
// PNG fits the view box uniformly and centred whatever they say, as the
// default xMidYMid meet does.
func nestedRootAttrs(attrs []xml.Attr, box float64, mark bool) []xml.Attr {
	side := box * tabSide
	offset := strconv.FormatFloat((tabSide-side)/2, 'f', -1, 64)
	length := strconv.FormatFloat(side, 'f', -1, 64)
	own := map[string]string{}
	var kept []xml.Attr
	fill := false
	for _, a := range attrs {
		if a.Name.Space == "" && slices.Contains(placement, a.Name.Local) {
			own[a.Name.Local] = a.Value
			continue
		}
		fill = fill || a.Name.Space == "" && (a.Name.Local == fillProperty || a.Name.Local == "style" && styleSetsFill(a.Value))
		kept = append(kept, a)
	}
	vb, ok := own["viewBox"]
	if !ok {
		vb = "0 0 " + own["width"] + " " + own["height"]
	}
	out := append([]xml.Attr{attr("x", offset), attr("y", offset), attr("width", length), attr("height", length), attr("viewBox", vb)}, kept...)
	if mark && !fill {
		out = append(out, attr(fillProperty, currentColor))
	}
	return out
}

func styleSetsFill(style string) bool {
	for name := range styleDeclarations(style) {
		if name == fillProperty {
			return true
		}
	}
	return false
}
