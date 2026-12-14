package webbundle

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func readBrand(t *testing.T, name string) []byte {
	t.Helper()
	body, err := os.ReadFile("testdata/brand/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestCheckSVG(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, file string
		mark       bool
		want       []string // substrings of the error; nil means it passes
	}{
		{"Mark", "mark.svg", true, nil},
		{"CurrentColorAttribute", "mark-currentcolor.svg", true, nil},
		{"CurrentColorStyle", "mark-style.svg", true, nil},
		{"WideMark", "mark-wide.svg", true, nil},
		{"ViewBoxOrigin", "mark-origin.svg", true, nil},
		{"SameDocumentXlinkUse", "mark-xlink-use.svg", true, nil},
		{"NoViewBoxUnitlessSize", "no-viewbox.svg", true, nil},
		{"LucideIcon", "ui/icons/svg/mail.svg", false, nil},
		{"OverrideTwoColour", "mark-two-colour.svg", false, nil},
		{"OverrideTwoColourStyle", "mark-two-colour-style.svg", false, nil},
		{"OverrideTile", "tile.svg", false, nil},
		{"NotXML", "not-xml.svg", true, []string{"not-xml.svg", "not XML"}},
		{"RootNotSVG", "not-svg-root.svg", true, []string{"not-svg-root.svg", "<html>"}},
		{"RootInNoNamespace", "no-namespace.svg", true, []string{"no-namespace.svg", "SVG namespace"}},
		{"ViewBoxThreeNumbers", "bad-viewbox.svg", true, []string{"bad-viewbox.svg", "viewBox"}},
		{"ViewBoxZeroWidth", "zero-viewbox.svg", true, []string{"zero-viewbox.svg", "viewBox"}},
		{"SizeWithUnits", "unit-size.svg", true, []string{"unit-size.svg", "width"}},
		{"ExternalUse", "mark-external-use.svg", true, []string{"mark-external-use.svg", "other.svg#a"}},
		{"CurrentColorLowerCase", "mark-lowercase.svg", true, []string{"mark-lowercase.svg", "currentcolor"}},
		{"CurrentColorLowerCaseOverride", "mark-lowercase.svg", false, []string{"mark-lowercase.svg", "currentcolor"}},
		{"TwoColourAttributes", "mark-two-colour.svg", true, []string{"mark-two-colour.svg", "<rect>", `fill="#3372bf"`}},
		{"TwoColourStyle", "mark-two-colour-style.svg", true, []string{"mark-two-colour-style.svg", "<rect>", "style declaration", "fill:#3372bf"}},
		{"StrokeInStyle", "mark-stroke-style.svg", true, []string{"mark-stroke-style.svg", "<path>", "stroke:#fff"}},
		{"NamespacedStyle", "mark-namespaced-style.svg", true, []string{"mark-namespaced-style.svg", "<rect>", "style declaration", "fill:#3372bf"}},
		{"ShownDisplayAndVisibility", "shown-display.svg", true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := checkSVG("Brand.Mark", "brand/"+tc.file, readBrand(t, tc.file), tc.mark)
			assertSVGError(t, err, tc.want)
		})
	}
	t.Run("Refuses", func(t *testing.T) {
		t.Parallel()
		for _, elem := range []string{"text", "filter", "mask", "clipPath", "image", "foreignObject", "style"} {
			for _, file := range []string{"refused-" + elem + ".svg", "refused-" + elem + "-nons.svg"} {
				t.Run(file, func(t *testing.T) {
					t.Parallel()
					for _, mark := range []bool{true, false} {
						err := checkSVG("Brand.Tile", "brand/"+file, readBrand(t, file), mark)
						assertSVGError(t, err, []string{"Brand.Tile", file, "<" + elem + ">"})
					}
				})
			}
		}
	})
	// oksvg draws what display and visibility hide, so a hidden shape would
	// show in every PNG and not in the SVG tab icon.
	t.Run("RefusesHidden", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct{ file, what string }{
			{"hidden-display.svg", `<g> attribute display="None"`},
			{"hidden-display-style.svg", `<g> style declaration "display:none"`},
			{"hidden-visibility.svg", `<rect> attribute visibility=" hidden "`},
			{"hidden-visibility-style.svg", `<rect> style declaration "visibility:Collapse"`},
		} {
			t.Run(tc.file, func(t *testing.T) {
				t.Parallel()
				for _, mark := range []bool{true, false} {
					err := checkSVG("Brand.Tile", "brand/"+tc.file, readBrand(t, tc.file), mark)
					assertSVGError(t, err, []string{"Brand.Tile", tc.file, tc.what, "hides content"})
				}
			})
		}
	})
	// oksvg applies an element's attributes and style declarations in
	// attribute order, while a browser gives style precedence, so a property
	// set both ways draws one way in the PNGs and another in the SVG.
	t.Run("RefusesAPropertySetTwice", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct{ file, what string }{
			{"both-fill.svg", "<path> sets fill"},
			{"both-stroke.svg", "<path> sets stroke"},
		} {
			t.Run(tc.file, func(t *testing.T) {
				t.Parallel()
				for _, mark := range []bool{true, false} {
					err := checkSVG("Brand.Tile", "brand/"+tc.file, readBrand(t, tc.file), mark)
					assertSVGError(t, err, []string{"Brand.Tile", tc.file, tc.what, "both as an attribute and in its style"})
				}
			})
		}
	})
	t.Run("NotSVGFile", func(t *testing.T) {
		t.Parallel()
		err := checkSVG("Brand.Mark", "brand/mark.png", readBrand(t, "mark.svg"), true)
		assertSVGError(t, err, []string{"brand/mark.png", ".svg"})
	})
	t.Run("OverTheSizeCap", func(t *testing.T) {
		t.Parallel()
		body := readBrand(t, "mark.svg")
		body = append(body, "<!--"...)
		body = append(body, bytes.Repeat([]byte("x"), maxSVG-len(body)-3+1)...)
		body = append(body, "-->"...)
		if len(body) != maxSVG+1 {
			t.Fatalf("fixture is %d bytes, want %d", len(body), maxSVG+1)
		}
		assertSVGError(t, checkSVG("Brand.Mark", "brand/big.svg", body, true), []string{"brand/big.svg", "262144"})
		if err := checkSVG("Brand.Mark", "brand/big.svg", body[:0:0], true); err == nil {
			t.Error("an empty file passed")
		}
	})
}

func assertSVGError(t *testing.T, err error, want []string) {
	t.Helper()
	switch {
	case want == nil && err != nil:
		t.Errorf("refused: %v", err)
	case want != nil && err == nil:
		t.Errorf("passed, want an error naming %q", want)
	case err != nil:
		if !strings.HasPrefix(err.Error(), "webbundle: ") {
			t.Errorf("error %q does not start webbundle:", err)
		}
		for _, w := range want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("error %q does not name %q", err, w)
			}
		}
	}
}
