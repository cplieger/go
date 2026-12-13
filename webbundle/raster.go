package webbundle

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"

	"github.com/srwiley/oksvg"
	"github.com/srwiley/rasterx"
)

// The boxes, as a fraction of the side, each composition fits its art in.
const (
	tileBox       = 0.70
	monochromeBox = 0.80
	// maskableBox is the square inscribed in the centred circle of radius
	// 40% a mask always keeps (https://www.w3.org/TR/appmanifest/#icon-masks).
	maskableBox = 2 * 0.40 / math.Sqrt2
	fullBleed   = 1.0
)

// maskInk is the colour currentColor is read as when only the art's
// coverage is kept; any opaque colour gives the same mask.
const maskInk = "#000000"

// svgArt is one checked SVG: the field it came from, its path under Src
// and the bytes checkSVG read, which are the bytes drawn.
type svgArt struct {
	field, file string
	body        []byte
}

// parseHex reads a "#rrggbb" that hexColour has already matched.
func parseHex(s string) color.NRGBA {
	b, _ := hex.DecodeString(s[1:])
	return color.NRGBA{R: b[0], G: b[1], B: b[2], A: 255}
}

func hexOf(c color.NRGBA) string {
	return fmt.Sprintf("#%02x%02x%02x", c.R, c.G, c.B)
}

// inkFor is black or white, whichever has the higher WCAG 2 contrast ratio
// with fill, white on a tie, as CSS contrast-color() resolves
// (https://drafts.csswg.org/css-color-5/#contrast-color).
func inkFor(fill color.NRGBA) color.NRGBA {
	l := 0.2126*linear(fill.R) + 0.7152*linear(fill.G) + 0.0722*linear(fill.B)
	if 1.05/(l+0.05) >= (l+0.05)/0.05 {
		return color.NRGBA{R: 255, G: 255, B: 255, A: 255}
	}
	return color.NRGBA{A: 255}
}

// linear is an sRGB channel's linear value (https://www.w3.org/TR/WCAG21/#dfn-relative-luminance).
func linear(c uint8) float64 {
	v := float64(c) / 255
	if v <= 0.04045 {
		return v / 12.92
	}
	return math.Pow((v+0.055)/1.055, 2.4)
}

// drawSVG draws a on a transparent square of size px, its view box fit
// uniformly inside a centred square box of that fraction of the side, with
// currentColor read as current.
func drawSVG(a svgArt, current string, size int, box float64) (*image.RGBA, error) {
	icon, err := oksvg.ReadReplacingCurrentColor(bytes.NewReader(a.body), current, oksvg.StrictErrorMode)
	if err != nil {
		return nil, fmt.Errorf("webbundle: %s %s: %w", a.field, a.file, err)
	}
	vb := icon.ViewBox
	side := box * float64(size)
	scale := min(side/vb.W, side/vb.H)
	x, y := (float64(size)-vb.W*scale)/2, (float64(size)-vb.H*scale)/2
	// oksvg's SetTarget misplaces a non-zero viewBox origin, so the
	// transform is set here instead:
	// https://github.com/srwiley/oksvg/issues/66
	icon.Transform = rasterx.Identity.Translate(x, y).Scale(scale, scale).Translate(-vb.X, -vb.Y)
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	icon.Draw(rasterx.NewDasher(size, size, rasterx.NewScannerGV(size, size, img, img.Bounds())), 1)
	return img, nil
}

// checkDraws fails when a leaves every pixel transparent at 192 px.
func checkDraws(a svgArt) error {
	img, err := drawSVG(a, maskInk, smallIcon, fullBleed)
	if err != nil {
		return err
	}
	for i := 3; i < len(img.Pix); i += 4 {
		if img.Pix[i] != 0 {
			return nil
		}
	}
	return fmt.Errorf("webbundle: %s %s draws nothing", a.field, a.file)
}

// composeTile is fill full-bleed with mark's coverage, fit in box, painted
// in the ink, so the art's own colours never reach the icon.
func composeTile(mark svgArt, fill color.NRGBA, size int, box float64) (*image.RGBA, error) {
	mask, err := drawSVG(mark, maskInk, size, box)
	if err != nil {
		return nil, err
	}
	dst := filled(fill, size)
	draw.DrawMask(dst, dst.Bounds(), image.NewUniform(inkFor(fill)), image.Point{}, mask, image.Point{}, draw.Over)
	return dst, nil
}

// composeOverride is a drawn full-bleed as written over fill, its
// currentColor read as the ink.
func composeOverride(a svgArt, fill color.NRGBA, size int) (*image.RGBA, error) {
	art, err := drawSVG(a, hexOf(inkFor(fill)), size, fullBleed)
	if err != nil {
		return nil, err
	}
	dst := filled(fill, size)
	draw.Draw(dst, dst.Bounds(), art, image.Point{}, draw.Over)
	return dst, nil
}

// composeMonochrome is white with a's alpha, fit in box, so only its shape
// reaches the icon.
func composeMonochrome(a svgArt, size int, box float64) (*image.NRGBA, error) {
	mask, err := drawSVG(a, maskInk, size, box)
	if err != nil {
		return nil, err
	}
	dst := image.NewNRGBA(mask.Bounds())
	for i := 0; i < len(dst.Pix); i += 4 {
		dst.Pix[i], dst.Pix[i+1], dst.Pix[i+2], dst.Pix[i+3] = 255, 255, 255, mask.Pix[i+3]
	}
	return dst, nil
}

func filled(c color.NRGBA, size int) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, size, size))
	draw.Draw(dst, dst.Bounds(), image.NewUniform(c), image.Point{}, draw.Src)
	return dst
}

// encodePNG writes img at the best compression; one input and one Go
// version give the same bytes.
func encodePNG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(&buf, img); err != nil {
		return nil, fmt.Errorf("webbundle: encoding a PNG: %w", err)
	}
	return buf.Bytes(), nil
}
