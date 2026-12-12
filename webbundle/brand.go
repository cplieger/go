package webbundle

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"path"
	"strconv"
	"strings"
)

// maxSVG caps a brand SVG or shortcut icon: a mark is a few kilobytes, and
// the cap bounds the XML walk and the drawing.
const maxSVG = 256 << 10

const (
	svgNS   = "http://www.w3.org/2000/svg"
	xlinkNS = "http://www.w3.org/1999/xlink"
	// currentColor is the one spelling oksvg's ReadReplacingCurrentColor
	// replaces; it matches the text exactly.
	currentColor = "currentColor"
)

// refusedSVGElements are drawn wrongly or not at all by oksvg, or reach
// outside the file, so an icon drawn from one would not be the art as shown.
var refusedSVGElements = []string{"text", "filter", "mask", "clipPath", "image", "foreignObject", "style"}

// paintProperties are the colour properties a single-colour mark may set
// only to currentColor or none.
var paintProperties = []string{"fill", "stroke", "color", "stop-color"}

// checkSVG checks the SVG body read from file for field before anything is
// drawn: the size cap, the root and its view box, the refused elements,
// same-document references only, the exact currentColor spelling and, for
// a mark, a single colour.
func checkSVG(field, file string, body []byte, mark bool) error {
	var err error
	switch {
	case path.Ext(file) != ".svg":
		err = errors.New("not an .svg file")
	case len(body) > maxSVG:
		err = fmt.Errorf("%d bytes, over the %d-byte cap", len(body), maxSVG)
	default:
		err = walkSVG(body, mark)
	}
	if err != nil {
		return fmt.Errorf("webbundle: %s %s: %w", field, file, err)
	}
	return nil
}

func walkSVG(body []byte, mark bool) error {
	d := xml.NewDecoder(bytes.NewReader(body))
	seen := false
	for {
		tok, err := d.Token()
		switch {
		case errors.Is(err, io.EOF) && seen:
			return nil
		case err != nil:
			return fmt.Errorf("not XML: %w", err)
		}
		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		if !seen {
			if err := checkSVGRoot(se); err != nil {
				return err
			}
			seen = true
		}
		if err := checkSVGElement(se, mark); err != nil {
			return err
		}
	}
}

func checkSVGRoot(se xml.StartElement) error {
	if se.Name.Local != "svg" || se.Name.Space != svgNS {
		return fmt.Errorf("the root element is <%s>, not <svg> in the SVG namespace %s", se.Name.Local, svgNS)
	}
	attrs := map[string]string{}
	for _, a := range se.Attr {
		if a.Name.Space == "" {
			attrs[a.Name.Local] = a.Value
		}
	}
	if vb, ok := attrs["viewBox"]; ok {
		return checkViewBox(vb)
	}
	for _, k := range []string{"width", "height"} {
		if n, ok := number(attrs[k]); !ok || n <= 0 {
			return fmt.Errorf("it has no viewBox and its %s %q is not a positive number with no unit", k, attrs[k])
		}
	}
	return nil
}

func checkViewBox(vb string) error {
	f := strings.FieldsFunc(vb, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' || r == '\r' })
	if len(f) != 4 {
		return fmt.Errorf("viewBox %q is not four numbers", vb)
	}
	for i, s := range f {
		if n, ok := number(s); !ok || (i >= 2 && n <= 0) {
			return fmt.Errorf("viewBox %q is not four numbers with a positive width and height", vb)
		}
	}
	return nil
}

// number parses a finite unitless number.
func number(s string) (float64, bool) {
	n, err := strconv.ParseFloat(s, 64)
	return n, err == nil && !math.IsInf(n, 0) && !math.IsNaN(n)
}

func checkSVGElement(se xml.StartElement, mark bool) error {
	for _, e := range refusedSVGElements {
		if se.Name.Local == e {
			return fmt.Errorf("it holds a <%s> element", e)
		}
	}
	for _, a := range se.Attr {
		if err := checkSVGAttr(se.Name.Local, a, mark); err != nil {
			return err
		}
	}
	return nil
}

func checkSVGAttr(elem string, a xml.Attr, mark bool) error {
	switch {
	case a.Name.Local == "href" && (a.Name.Space == "" || a.Name.Space == xlinkNS):
		if !strings.HasPrefix(a.Value, "#") {
			return fmt.Errorf("<%s> references %q; only a same-document #id is drawn", elem, a.Value)
		}
	case strings.EqualFold(a.Name.Local, "style") && a.Name.Space == "":
		return checkStyle(elem, a.Value, mark)
	default:
		if err := checkPaint(a.Name.Local, strings.TrimSpace(a.Value), mark); err != nil {
			return fmt.Errorf("<%s> attribute %s=%q %w", elem, a.Name.Local, a.Value, err)
		}
	}
	return nil
}

// checkStyle reads a style attribute as oksvg does (icon_cursor.go
// PushState): split on ';', each part at its first ':', both sides trimmed,
// the name compared case-insensitively, a part with no ':' ignored.
func checkStyle(elem, style string, mark bool) error {
	for decl := range strings.SplitSeq(style, ";") {
		name, value, ok := strings.Cut(decl, ":")
		if !ok {
			continue
		}
		name, value = strings.ToLower(strings.TrimSpace(name)), strings.TrimSpace(value)
		if err := checkPaint(name, value, mark); err != nil {
			return fmt.Errorf("<%s> style declaration %q %w", elem, name+":"+value, err)
		}
	}
	return nil
}

// checkPaint checks one property's value: currentColor spelled exactly, and
// on a mark a paint property holding only currentColor or none.
func checkPaint(name, value string, mark bool) error {
	switch {
	case strings.EqualFold(value, currentColor) && value != currentColor:
		return fmt.Errorf("spells currentColor as %q; write it currentColor", value)
	case mark && value != currentColor && value != "none" && containsFold(paintProperties, name):
		return errors.New("is a second colour; a mark is one shape drawn in currentColor, and Brand.Tile and Brand.Maskable take coloured art")
	}
	return nil
}

func containsFold(list []string, s string) bool {
	for _, v := range list {
		if strings.EqualFold(v, s) {
			return true
		}
	}
	return false
}
