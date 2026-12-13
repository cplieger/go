package webbundle

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
	"testing"
)

var (
	white = color.NRGBA{255, 255, 255, 255}
	black = color.NRGBA{0, 0, 0, 255}
)

func art(t *testing.T, field, name string) svgArt {
	t.Helper()
	return svgArt{field: field, file: "brand/" + name, body: readBrand(t, name)}
}

func nrgbaAt(img image.Image, x, y int) color.NRGBA {
	return color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
}

// drawnBounds is the smallest rectangle holding every pixel with alpha.
func drawnBounds(img image.Image) image.Rectangle {
	var r image.Rectangle
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if _, _, _, a := img.At(x, y).RGBA(); a != 0 {
				r = r.Union(image.Rect(x, y, x+1, y+1))
			}
		}
	}
	return r
}

func TestInkFor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		fill string
		want color.NRGBA
	}{
		{"#1a1a1a", white},
		{"#f0f0f0", black},
		{"#000000", white},
		{"#ffffff", black},
		{"#3372bf", white},
		{"#ffff00", black},
	} {
		if got := inkFor(parseHex(tc.fill)); got != tc.want {
			t.Errorf("inkFor(%s) = %v, want %v", tc.fill, got, tc.want)
		}
	}
}

func TestDrawSVGMask(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"mark.svg", "mark-currentcolor.svg", "mark-style.svg", "ui/icons/svg/mail.svg", "mark-xlink-use.svg", "no-viewbox.svg"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			img, err := drawSVG(art(t, "Brand.Mark", name), maskInk, smallIcon, 1)
			if err != nil {
				t.Fatal(err)
			}
			if drawnBounds(img).Empty() {
				t.Error("the mask has no pixel with alpha")
			}
			if err := checkDraws(art(t, "Brand.Mark", name)); err != nil {
				t.Errorf("checkDraws: %v", err)
			}
		})
	}
	t.Run("DrawsNothing", func(t *testing.T) {
		t.Parallel()
		err := checkDraws(art(t, "Brand.Mark", "mark-empty.svg"))
		assertSVGError(t, err, []string{"Brand.Mark", "brand/mark-empty.svg"})
	})
	t.Run("WideMarkKeepsItsAspect", func(t *testing.T) {
		t.Parallel()
		img, err := drawSVG(art(t, "Brand.Mark", "mark-wide.svg"), maskInk, smallIcon, 1)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := drawnBounds(img), image.Rect(0, 48, 192, 144); got != want {
			t.Errorf("drawn bounds %v, want %v", got, want)
		}
	})
	t.Run("ViewBoxOriginDrawsFromIt", func(t *testing.T) {
		t.Parallel()
		img, err := drawSVG(art(t, "Brand.Mark", "mark-origin.svg"), maskInk, smallIcon, 0.5)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := drawnBounds(img), image.Rect(48, 48, 144, 144); got != want {
			t.Errorf("drawn bounds %v, want %v", got, want)
		}
	})
}

func TestComposeTile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		fill string
		ink  color.NRGBA
	}{{"#1a1a1a", white}, {"#f0f0f0", black}} {
		t.Run(tc.fill, func(t *testing.T) {
			t.Parallel()
			fill := parseHex(tc.fill)
			img, err := composeTile(art(t, "Brand.Mark", "mark-currentcolor.svg"), fill, smallIcon, tileBox)
			if err != nil {
				t.Fatal(err)
			}
			if img.Bounds() != image.Rect(0, 0, smallIcon, smallIcon) {
				t.Fatalf("bounds %v", img.Bounds())
			}
			for y := range smallIcon {
				for x := range smallIcon {
					if c := nrgbaAt(img, x, y); c.A != 255 {
						t.Fatalf("pixel (%d,%d) has alpha %d", x, y, c.A)
					}
				}
			}
			if got := nrgbaAt(img, 0, 0); got != fill {
				t.Errorf("corner %v, want the fill %v", got, fill)
			}
			if got := nrgbaAt(img, 96, 96); got != tc.ink {
				t.Errorf("centre %v, want the ink %v", got, tc.ink)
			}
			// The mark fills 80% of its view box inside a 70% box: 28% of the side, 53.8 px, from the centre.
			if got := nrgbaAt(img, 96+58, 96); got != fill {
				t.Errorf("pixel at 30%% from the centre %v, want the fill", got)
			}
		})
	}
}

func TestComposeMaskable(t *testing.T) {
	t.Parallel()
	fill := parseHex("#3372bf")
	img, err := composeTile(art(t, "Brand.Mark", "mark.svg"), fill, largeIcon, maskableBox)
	if err != nil {
		t.Fatal(err)
	}
	c := largeIcon / 2
	for _, p := range []image.Point{{0, 0}, {c + int(math.Ceil(0.41*largeIcon)), c}, {c - int(math.Ceil(0.41*largeIcon)), c}} {
		if got := nrgbaAt(img, p.X, p.Y); got != fill {
			t.Errorf("pixel %v is %v, want the fill", p, got)
		}
	}
	// The safe zone's inscribed square reaches 0.40/sqrt(2) of the side, 144.8 px, from the centre.
	for _, p := range []image.Point{{c, c}, {c + 143, c}, {c, c - 143}} {
		if got := nrgbaAt(img, p.X, p.Y); got != white {
			t.Errorf("pixel %v is %v, want the ink", p, got)
		}
	}
}

func TestComposeOverride(t *testing.T) {
	t.Parallel()
	fill := parseHex("#1a1a1a")
	t.Run("Tile", func(t *testing.T) {
		t.Parallel()
		img, err := composeOverride(art(t, "Brand.Tile", "tile.svg"), fill, smallIcon)
		if err != nil {
			t.Fatal(err)
		}
		if got := nrgbaAt(img, 0, 0); got != (color.NRGBA{255, 0, 0, 255}) {
			t.Errorf("corner %v, want the override's red full-bleed", got)
		}
		if got := nrgbaAt(img, 96, 96); got != white {
			t.Errorf("centre %v, want currentColor read as the ink", got)
		}
	})
	t.Run("OverFill", func(t *testing.T) {
		t.Parallel()
		img, err := composeOverride(art(t, "Brand.Maskable", "monochrome.svg"), fill, smallIcon)
		if err != nil {
			t.Fatal(err)
		}
		if got := nrgbaAt(img, 0, 0); got != fill {
			t.Errorf("corner %v, want the fill behind the override", got)
		}
		if got := nrgbaAt(img, 96, 96); got != (color.NRGBA{255, 0, 0, 255}) {
			t.Errorf("centre %v, want the override's colour as drawn", got)
		}
	})
}

func TestComposeMonochrome(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		art  string
		box  float64
		// a pixel the art covers and one it leaves transparent
		in, out image.Point
	}{
		{"Mark", "mark.svg", monochromeBox, image.Pt(96, 96), image.Pt(5, 5)},
		{"ColouredOverride", "monochrome.svg", 1, image.Pt(96, 96), image.Pt(5, 5)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			img, err := composeMonochrome(art(t, "Brand.Monochrome", tc.art), smallIcon, tc.box)
			if err != nil {
				t.Fatal(err)
			}
			for y := range smallIcon {
				for x := range smallIcon {
					if c := nrgbaAt(img, x, y); c.A != 0 && (c.R != 255 || c.G != 255 || c.B != 255) {
						t.Fatalf("pixel (%d,%d) is %v, not white", x, y, c)
					}
				}
			}
			if got := nrgbaAt(img, tc.in.X, tc.in.Y); got != white {
				t.Errorf("covered pixel %v is %v, want opaque white", tc.in, got)
			}
			if got := nrgbaAt(img, tc.out.X, tc.out.Y); got.A != 0 {
				t.Errorf("uncovered pixel %v is %v, want transparent", tc.out, got)
			}
		})
	}
}

func TestEncodePNGIsDeterministic(t *testing.T) {
	t.Parallel()
	var outs [2][]byte
	for i := range outs {
		img, err := composeTile(art(t, "Brand.Mark", "ui/icons/svg/mail.svg"), parseHex("#3372bf"), largeIcon, tileBox)
		if err != nil {
			t.Fatal(err)
		}
		if outs[i], err = encodePNG(img); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(outs[0], outs[1]) {
		t.Error("two encodes of one input differ")
	}
	img, err := png.Decode(bytes.NewReader(outs[0]))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds() != image.Rect(0, 0, largeIcon, largeIcon) {
		t.Errorf("decoded bounds %v", img.Bounds())
	}
}
