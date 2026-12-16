package webbundle

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"image/color"
	"io"
	"iter"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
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

const (
	fillProperty = "fill"
	styleAttr    = "style"
)

// paintProperties are the colour properties a single-colour mark may set
// only to currentColor or none.
var paintProperties = []string{fillProperty, "stroke", "color", "stop-color"}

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
	return checkSetOnce(se)
}

// checkSetOnce refuses a property set both as an attribute and in the style
// attribute: oksvg applies them in attribute order, last one winning, while a
// browser ranks a presentation attribute below every style declaration
// (https://www.w3.org/TR/SVG2/styling.html#PresentationAttributes), so the
// PNGs and the SVG tab icon would draw the element differently.
func checkSetOnce(se xml.StartElement) error {
	attrs := map[string]bool{}
	for _, a := range se.Attr {
		if a.Name.Space == "" && !strings.EqualFold(a.Name.Local, styleAttr) {
			attrs[strings.ToLower(a.Name.Local)] = true
		}
	}
	for _, a := range se.Attr {
		if !strings.EqualFold(a.Name.Local, styleAttr) {
			continue
		}
		for name := range styleDeclarations(a.Value) {
			if attrs[name] {
				return fmt.Errorf("<%s> sets %s both as an attribute and in its style; set it once", se.Name.Local, name)
			}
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
	case strings.EqualFold(a.Name.Local, styleAttr):
		return checkStyle(elem, a.Value, mark)
	default:
		if err := checkPaint(a.Name.Local, strings.TrimSpace(a.Value), mark); err != nil {
			return fmt.Errorf("<%s> attribute %s=%q %w", elem, a.Name.Local, a.Value, err)
		}
	}
	return nil
}

func checkStyle(elem, style string, mark bool) error {
	for name, value := range styleDeclarations(style) {
		if err := checkPaint(name, value, mark); err != nil {
			return fmt.Errorf("<%s> style declaration %q %w", elem, name+":"+value, err)
		}
	}
	return nil
}

// styleDeclarations reads a style attribute as oksvg does (icon_cursor.go
// PushState): split on ';', each part's name before its first ':', trimmed
// and lower-cased, a part with no ':' ignored.
func styleDeclarations(style string) iter.Seq2[string, string] {
	return func(yield func(string, string) bool) {
		for decl := range strings.SplitSeq(style, ";") {
			name, value, ok := strings.Cut(decl, ":")
			if ok && !yield(strings.ToLower(strings.TrimSpace(name)), strings.TrimSpace(value)) {
				return
			}
		}
	}
}

// checkPaint checks one property's value: currentColor spelled exactly, no
// display or visibility that hides content, which oksvg draws anyway, and on
// a mark a paint property holding only currentColor or none.
func checkPaint(name, value string, mark bool) error {
	switch {
	case strings.EqualFold(name, "display") && strings.EqualFold(value, "none"),
		strings.EqualFold(name, "visibility") && (strings.EqualFold(value, "hidden") || strings.EqualFold(value, "collapse")):
		return errors.New("hides content the drawing library would draw; delete the hidden shapes")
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

// hexColour is an opaque sRGB colour as "#rrggbb".
var hexColour = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// brandArt is Config.Brand checked: each SVG with the bytes checked, which
// are the bytes drawn, and the fill.
type brandArt struct {
	tile, maskable, monochrome *svgArt // nil draws the generated composition
	mark                       svgArt
	fill                       color.NRGBA
}

func (b *build) checkBrand(br *Brand) error {
	if br.Mark == "" {
		return errors.New("webbundle: Config.Brand.Mark is empty; it names the SVG under Src every icon is drawn from")
	}
	mark, err := b.readSVG("Config.Brand.Mark", br.Mark, true)
	if err != nil {
		return err
	}
	b.brand.mark = mark
	for _, o := range []struct {
		dst         **svgArt
		field, name string
	}{
		{&b.brand.tile, "Config.Brand.Tile", br.Tile},
		{&b.brand.maskable, "Config.Brand.Maskable", br.Maskable},
		{&b.brand.monochrome, "Config.Brand.Monochrome", br.Monochrome},
	} {
		if o.name == "" {
			continue
		}
		a, err := b.readSVG(o.field, o.name, false)
		if err != nil {
			return err
		}
		*o.dst = &a
	}
	if !hexColour.MatchString(br.Fill) {
		return fmt.Errorf(`webbundle: Config.Brand.Fill is %q, not an opaque "#rrggbb" colour`, br.Fill)
	}
	b.brand.fill = parseHex(br.Fill)
	return nil
}

// readSVG reads the SVG name under Src for field and checks it.
func (b *build) readSVG(field, name string, mark bool) (svgArt, error) {
	p, err := b.srcFile(field, name)
	if err != nil {
		return svgArt{}, err
	}
	body, err := os.ReadFile(filepath.Join(b.src, filepath.FromSlash(p)))
	if err != nil {
		return svgArt{}, fmt.Errorf("webbundle: %s %s: %w", field, p, osErr(err))
	}
	if err := checkSVG(field, p, body, mark); err != nil {
		return svgArt{}, err
	}
	return svgArt{field: field, file: p, body: body}, nil
}

// files lists the brand's files under Src, each shipped or drawn.
func (br *brandArt) files() []string {
	files := []string{br.mark.file}
	for _, a := range []*svgArt{br.tile, br.maskable, br.monochrome} {
		if a != nil {
			files = append(files, a.file)
		}
	}
	return files
}

func checkThemeColor(tc *ThemeColor) error {
	for _, c := range []struct{ field, value string }{
		{"Light.Shell", tc.Light.Shell},
		{"Light.Page", tc.Light.Page},
		{"Dark.Shell", tc.Dark.Shell},
		{"Dark.Page", tc.Dark.Page},
	} {
		if !hexColour.MatchString(c.value) {
			return fmt.Errorf(`webbundle: Config.ThemeColor.%s is %q, not a "#rrggbb" colour; ui's cp-shell-colours writes the four values for the app's seeds`, c.field, c.value)
		}
	}
	return nil
}
