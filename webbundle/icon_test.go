package webbundle_test

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"image"
	"image/color"
	"image/png"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpserver/v3/httpservertest"
	"github.com/cplieger/go/webbundle"
)

func decodePNG(t testing.TB, body []byte) image.Image {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("decode PNG: %v", err)
	}
	return img
}

var linkTag = regexp.MustCompile(`(?is)<link\b[^>]*>`)

func attr(tag, name string) string {
	m := regexp.MustCompile(`(?i)\s` + name + `\s*=\s*"([^"]*)"`).FindStringSubmatch(tag)
	if m == nil {
		return ""
	}
	return m[1]
}

// iconPNG is one PNG of docs/icons.md's icon set: its stem under assets/
// and its side in px.
type iconPNG struct {
	stem string
	size int
}

var iconPNGs = []iconPNG{
	{"icon-any-32", 32},
	{"icon-any-180", 180},
	{"icon-any-192", 192},
	{"icon-any-512", 512},
	{"icon-maskable-192", 192},
	{"icon-maskable-512", 512},
	{"icon-monochrome-96", 96},
	{"icon-monochrome-192", 192},
	{"icon-monochrome-512", 512},
}

// stemmed matches a file Build writes under a fixed stem.
func stemmed(stem, ext string) *regexp.Regexp {
	return regexp.MustCompile(`^assets/` + regexp.QuoteMeta(stem) + `-[0-9a-f]{16}` + regexp.QuoteMeta(ext) + `$`)
}

// onePNG returns the one listed PNG under stem, decoded and square of size.
func onePNG(t testing.TB, out string, b httpserver.Bundle, stem string, size int) (string, image.Image) {
	t.Helper()
	got := listed(b, stemmed(stem, ".png"))
	if len(got) != 1 {
		t.Fatalf("listed %q for %s, want one PNG", got, stem)
	}
	img := decodePNG(t, readFile(t, out, got[0]))
	if bounds := img.Bounds(); bounds.Dx() != size || bounds.Dy() != size {
		t.Errorf("%s is %dx%d, want %d px square", got[0], bounds.Dx(), bounds.Dy(), size)
	}
	return got[0], img
}

func nrgba(img image.Image, x, y int) color.NRGBA {
	return color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
}

// opaque reports the first pixel of img whose alpha is not 255.
func opaque(img image.Image) (image.Point, bool) {
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if nrgba(img, x, y).A != 255 {
				return image.Pt(x, y), false
			}
		}
	}
	return image.Point{}, true
}

// onlyWhite reports the first pixel of img with any alpha whose colour is
// not white.
func onlyWhite(img image.Image) (image.Point, bool) {
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if c := nrgba(img, x, y); c.A != 0 && (c.R != 255 || c.G != 255 || c.B != 255) {
				return image.Pt(x, y), false
			}
		}
	}
	return image.Point{}, true
}

var (
	white = color.NRGBA{R: 255, G: 255, B: 255, A: 255}
	// fixtureFillRGB is fixtureFill; white has the higher WCAG contrast on
	// it (4.9:1 against black's 4.3:1), so white is its ink.
	fixtureFillRGB = color.NRGBA{R: 0x33, G: 0x72, B: 0xbf, A: 255}
)

// headLinks maps each rel of the head's link elements to their tags.
func headLinks(t testing.TB, shell string) map[string][]string {
	t.Helper()
	head, _, ok := strings.Cut(shell, "</head>")
	if !ok {
		t.Fatalf("the shell has no </head>:\n%s", shell)
	}
	links := map[string][]string{}
	for _, tag := range linkTag.FindAllString(head, -1) {
		links[attr(tag, "rel")] = append(links[attr(tag, "rel")], tag)
	}
	return links
}

func TestBuildWritesTheIconSet(t *testing.T) {
	t.Parallel()
	c := newFixture(t, nil)
	withUI(t, c.Src)
	c.Manifest.Shortcuts = []webbundle.Shortcut{{Name: "Inbox", URL: "/inbox", Icon: "mail"}, {Name: "Sent", URL: "/sent", Icon: "mail"}}
	r := mustBuild(t, c)
	b := readBundle(t, c.Out)

	pngs := map[string]string{}
	for _, p := range iconPNGs {
		name, img := onePNG(t, c.Out, b, p.stem, p.size)
		pngs[p.stem] = name
		mono := strings.HasPrefix(p.stem, "icon-monochrome-")
		if at, ok := opaque(img); !mono && !ok {
			t.Errorf("%s has a pixel at %v with alpha below 255", name, at)
		}
		if mono {
			if at, ok := onlyWhite(img); !ok {
				t.Errorf("%s has a pixel at %v that is not white", name, at)
			}
			continue
		}
		if got := nrgba(img, 0, 0); got != fixtureFillRGB {
			t.Errorf("%s corner pixel is %v, want the fill %v", name, got, fixtureFillRGB)
		}
		if got := nrgba(img, p.size/2, p.size/2); got != white {
			t.Errorf("%s centre pixel is %v, want the ink %v", name, got, white)
		}
		// The mark fills its box, and a maskable icon's box lies inside the
		// circle of radius 40% (https://www.w3.org/TR/appmanifest/#icon-masks).
		if x := p.size/2 + p.size*41/100; strings.HasPrefix(p.stem, "icon-maskable-") && nrgba(img, x, p.size/2) != fixtureFillRGB {
			t.Errorf("%s pixel at radius 41%% is %v, want the fill %v", name, nrgba(img, x, p.size/2), fixtureFillRGB)
		}
	}
	shortcut, img := onePNG(t, c.Out, b, "shortcut-mail-192", 192)
	if at, ok := opaque(img); !ok {
		t.Errorf("%s has a pixel at %v with alpha below 255", shortcut, at)
	}
	if got := listed(b, regexp.MustCompile(`^assets/.+\.png$`)); len(got) != len(iconPNGs)+1 {
		t.Errorf("listed PNGs %q, want the icon set and one shortcut PNG for two shortcuts with one icon", got)
	}
	svgs := listed(b, regexp.MustCompile(`^assets/.+\.svg$`))
	if len(svgs) != 1 || !stemmed("icon-any", ".svg").MatchString(svgs[0]) {
		t.Fatalf("listed SVGs %q, want one assets/icon-any-<hash>.svg: the mark is drawn, not shipped", svgs)
	}

	tree := readTree(t, c.Out)
	for name, want := range map[string]string{
		"licenses/@cplieger/ui@0.0.0-fixture/LICENSE":              brandSVG(t, "ui/LICENSE"),
		"licenses/@cplieger/ui@0.0.0-fixture/icons/LICENSE-lucide": brandSVG(t, "ui/icons/LICENSE-lucide"),
	} {
		if got := string(tree[name]); got != want {
			t.Errorf("%s = %q, want the notice of the shipped icon's package", name, got)
		}
	}
	if !slices.Contains(r.Notices, "@cplieger/ui") {
		t.Errorf("Result.Notices = %q, want @cplieger/ui, whose icon ships", r.Notices)
	}

	manifests := listed(b, stemmed("manifest", ".webmanifest"))
	if len(manifests) != 1 {
		t.Fatalf("listed manifests %q, want one", manifests)
	}
	links := headLinks(t, string(tree["index.html"]))
	for rel, want := range map[string][]string{
		"icon": {
			`href="/` + svgs[0] + `"`, `type="image/svg+xml"`,
			`href="/` + pngs["icon-any-32"] + `"`, `sizes="32x32"`, `type="image/png"`,
		},
		"apple-touch-icon": {`href="/` + pngs["icon-any-180"] + `"`, `sizes="180x180"`},
		"manifest":         {`href="/` + manifests[0] + `"`},
	} {
		all := strings.Join(links[rel], "\n")
		for _, w := range want {
			if !strings.Contains(all, w) {
				t.Errorf("the rel=%s links %q do not hold %s", rel, links[rel], w)
			}
		}
	}

	cfg := httpserver.SPAConfig{Assets: os.DirFS(c.Out), Pages: spaPages(c.Pages), APIPrefix: c.APIPrefix}
	h, err := httpserver.SPA(cfg)
	if err != nil {
		t.Fatalf("httpserver.SPA refuses the built tree: %v", err)
	}
	httpservertest.CheckSPA(t, h, cfg)
}

func TestBuildWithoutShortcutsDrawsNoShortcutIcon(t *testing.T) {
	t.Parallel()
	c := newFixture(t, nil)
	r := mustBuild(t, c)
	if got := listed(readBundle(t, c.Out), regexp.MustCompile(`^assets/shortcut-`)); len(got) != 0 {
		t.Errorf("listed %q with no shortcuts", got)
	}
	if slices.Contains(r.Notices, "@cplieger/ui") {
		t.Errorf("Result.Notices = %q; no file of @cplieger/ui ships", r.Notices)
	}
}

// The Tile and Maskable overrides are drawn full-bleed as written over Fill;
// the Monochrome override is fit in the silhouette's 80% box and keeps only
// its alpha.
func TestBuildDrawsTheBrandOverrides(t *testing.T) {
	t.Parallel()
	c := newFixture(t, files{
		"brand/tile.svg":       brandSVG(t, "tile.svg"),
		"brand/maskable.svg":   brandSVG(t, "maskable.svg"),
		"brand/monochrome.svg": brandSVG(t, "monochrome-full.svg"),
	})
	c.Brand.Tile, c.Brand.Maskable, c.Brand.Monochrome = "brand/tile.svg", "brand/maskable.svg", "brand/monochrome.svg"
	mustBuild(t, c)
	b := readBundle(t, c.Out)
	red, green, blue := color.NRGBA{R: 255, A: 255}, color.NRGBA{G: 255, A: 255}, color.NRGBA{B: 255, A: 255}
	for _, tc := range []struct {
		stem           string
		size           int
		corner, centre color.NRGBA
	}{
		// tile.svg: a red square to the edges and a currentColor square
		// from 25% to 75%, drawn in the ink.
		{stem: "icon-any-512", size: 512, corner: red, centre: white},
		{stem: "icon-any-32", size: 32, corner: red, centre: white},
		// maskable.svg: green to the edges, blue from 40% to 60%.
		{stem: "icon-maskable-512", size: 512, corner: green, centre: blue},
		// monochrome-full.svg: red to the edges of its view box, made white
		// inside the 80% box, so the 10% band around it stays transparent.
		{stem: "icon-monochrome-512", size: 512, corner: color.NRGBA{}, centre: white},
		{stem: "icon-monochrome-96", size: 96, corner: color.NRGBA{}, centre: white},
	} {
		name, img := onePNG(t, c.Out, b, tc.stem, tc.size)
		if got := nrgba(img, 1, 1); got.A != tc.corner.A || got.A != 0 && got != tc.corner {
			t.Errorf("%s corner pixel is %v, want %v", name, got, tc.corner)
		}
		if got := nrgba(img, tc.size/2, tc.size/2); got != tc.centre {
			t.Errorf("%s centre pixel is %v, want %v", name, got, tc.centre)
		}
		if !strings.HasPrefix(tc.stem, "icon-monochrome-") {
			continue
		}
		band, box := tc.size/20, tc.size*3/20 // 5% and 15% of the side
		if got := nrgba(img, band, tc.size/2); got.A != 0 {
			t.Errorf("%s pixel at 5%% of the side is %v, want transparency outside the 80%% box", name, got)
		}
		if got := nrgba(img, box, tc.size/2); got != white {
			t.Errorf("%s pixel at 15%% of the side is %v, want white inside the 80%% box", name, got)
		}
	}
	svgs := listed(b, regexp.MustCompile(`^assets/[^/]+\.svg$`))
	if len(svgs) != 1 || !stemmed("icon-any", ".svg").MatchString(svgs[0]) {
		t.Errorf("listed SVGs %q, want the tab SVG alone: the overrides are drawn, not shipped as files", svgs)
	}
}

// A failure that needs drawing comes after Out is cleared and leaves no
// bundle.json.
func TestBuildDrawFailureLeavesNoBundle(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		edit func(c *webbundle.Config)
		name string
		want []string
	}{
		{name: "MarkDrawsNothing", edit: func(c *webbundle.Config) { c.Brand.Mark = "brand/empty.svg" }, want: []string{"Config.Brand.Mark", "brand/empty.svg", "draws nothing"}},
		{name: "TileDrawsNothing", edit: func(c *webbundle.Config) { c.Brand.Tile = "brand/empty.svg" }, want: []string{"Config.Brand.Tile", "brand/empty.svg", "draws nothing"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newFixture(t, files{"brand/empty.svg": brandSVG(t, "mark-empty.svg")})
			tc.edit(&c)
			buildRefused(t, c, tc.want...)
			if _, err := os.Stat(c.Out); err != nil {
				t.Errorf("Out after a draw failure: %v; the failure comes after the clear", err)
			}
			unbuilt(t, c.Out)
		})
	}
}

// A shortcut's ui icon is read and checked before Out is cleared, so a
// mistyped name leaves the last build's tree as it was.
func TestBuildRefusesShortcutIconBeforeClearingOut(t *testing.T) {
	t.Parallel()
	c := newFixture(t, nil)
	withUI(t, c.Src)
	c.Manifest.Shortcuts = []webbundle.Shortcut{{Name: "Inbox", URL: "/inbox", Icon: "mail"}}
	mustBuild(t, c)
	good := readTree(t, c.Out)

	c.Manifest.Shortcuts[0].Icon = "mial"
	buildRefused(t, c, `Config.Manifest.Shortcuts[0].Icon "mial"`, "node_modules/@cplieger/ui/icons/svg/mial.svg")
	if after := readTree(t, c.Out); !maps.EqualFunc(good, after, bytes.Equal) {
		t.Errorf("a refused build changed Out: %q, want %q", slices.Sorted(maps.Keys(after)), slices.Sorted(maps.Keys(good)))
	}
}

// Each icon URL the shell and the manifest name, parsed as a browser parses
// it, requests a file the bundle lists and answers its bytes.
func TestIconURLsRequestTheFilesWritten(t *testing.T) {
	t.Parallel()
	c := newFixture(t, nil)
	withUI(t, c.Src)
	c.Manifest.Shortcuts = []webbundle.Shortcut{{Name: "Inbox", URL: "/inbox", Icon: "mail"}}
	mustBuild(t, c)
	b := readBundle(t, c.Out)

	var urls []string
	for rel, tags := range headLinks(t, string(readFile(t, c.Out, "index.html"))) {
		if rel == "icon" || rel == "apple-touch-icon" || rel == "manifest" {
			for _, tag := range tags {
				urls = append(urls, attr(tag, "href"))
			}
		}
	}
	manifests := listed(b, stemmed("manifest", ".webmanifest"))
	if len(manifests) != 1 {
		t.Fatalf("listed manifests %q, want one", manifests)
	}
	var m struct {
		Icons     []struct{ Src string } `json:"icons"`
		Shortcuts []struct {
			Icons []struct{ Src string } `json:"icons"`
		} `json:"shortcuts"`
	}
	if err := json.Unmarshal(readFile(t, c.Out, manifests[0]), &m); err != nil {
		t.Fatal(err)
	}
	for _, i := range m.Icons {
		urls = append(urls, i.Src)
	}
	for _, s := range m.Shortcuts {
		for _, i := range s.Icons {
			urls = append(urls, i.Src)
		}
	}
	if len(urls) != 11 {
		t.Fatalf("the shell and manifest name %d icon URLs %q, want 11", len(urls), urls)
	}

	cfg := httpserver.SPAConfig{Assets: os.DirFS(c.Out), Pages: spaPages(c.Pages), APIPrefix: c.APIPrefix}
	h, err := httpserver.SPA(cfg)
	if err != nil {
		t.Fatalf("httpserver.SPA refuses the built tree: %v", err)
	}
	for _, raw := range urls {
		u, err := url.Parse(raw)
		if err != nil || u.Fragment != "" || u.RawQuery != "" {
			t.Errorf("icon URL %q parses as %+v (%v); want a path alone", raw, u, err)
			continue
		}
		file := strings.TrimPrefix(u.Path, "/")
		if _, ok := b.Files[file]; !ok {
			t.Errorf("icon URL %q requests %q, which %s does not list", raw, u.Path, httpserver.BundlePath)
			continue
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, raw, http.NoBody))
		if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), readFile(t, c.Out, file)) {
			t.Errorf("GET %s answers %d, not %s's bytes", raw, rec.Code, file)
		}
	}
}

// svgNode is one element of an SVG file, its attributes but the namespace
// declarations, which an encoder may place on any element.
type svgNode struct {
	XMLName xml.Name
	Attrs   []xml.Attr `xml:",any,attr"`
	Nodes   []svgNode  `xml:",any"`
}

func parseSVG(t testing.TB, body []byte) svgNode {
	t.Helper()
	var n svgNode
	if err := xml.Unmarshal(body, &n); err != nil {
		t.Fatalf("parse %s: %v", body, err)
	}
	return n
}

func (n *svgNode) attr(name string) (string, bool) {
	for _, a := range n.Attrs {
		if a.Name.Space == "" && a.Name.Local == name {
			return a.Value, true
		}
	}
	return "", false
}

// outline writes n's children as tags naming each element's namespace and
// attributes, namespace declarations left out, so two trees compare as text.
func (n *svgNode) outline() string {
	var b strings.Builder
	for _, c := range n.Nodes {
		b.WriteString("<{" + c.XMLName.Space + "}" + c.XMLName.Local)
		for _, a := range c.Attrs {
			if a.Name.Space == "xmlns" || a.Name.Space == "" && a.Name.Local == "xmlns" {
				continue
			}
			b.WriteString(" {" + a.Name.Space + "}" + a.Name.Local + "=" + strconv.Quote(a.Value))
		}
		b.WriteString(">" + c.outline() + "</>")
	}
	return b.String()
}

// asNested is n as the tab SVG nests it: each element in the SVG namespace,
// as a browser draws only those and oksvg reads any, and currentColor in
// each attribute the ink, as oksvg's ReadReplacingCurrentColor reads the
// bytes the PNG is drawn from.
func (n *svgNode) asNested(ink string) svgNode {
	out := svgNode{XMLName: xml.Name{Space: "http://www.w3.org/2000/svg", Local: n.XMLName.Local}}
	for _, a := range n.Attrs {
		a.Value = strings.ReplaceAll(a.Value, "currentColor", ink)
		out.Attrs = append(out.Attrs, a)
	}
	for _, c := range n.Nodes {
		out.Nodes = append(out.Nodes, c.asNested(ink))
	}
	return out
}

// tabSVG returns the file the shell links as its rel="icon" SVG.
func tabSVG(t testing.TB, out string) []byte {
	t.Helper()
	for _, tag := range headLinks(t, string(readFile(t, out, "index.html")))["icon"] {
		if attr(tag, "type") == "image/svg+xml" {
			return readFile(t, out, strings.TrimPrefix(attr(tag, "href"), "/"))
		}
	}
	t.Fatal("the shell links no rel=icon SVG")
	return nil
}

// The tab's SVG icon is the any tile in vector form, so it reads on a dark
// tab strip and draws what the PNG draws: Fill full-bleed, then the mark
// nested in the centred 70% box with its own view box, unclipped, its
// currentColor the ink. A mark's root setting no fill gains
// fill="currentColor", as the PNG paints a fill-less shape in the ink;
// Brand.Tile is nested full-bleed, its currentColor the ink whatever color it
// sets. A root transform applies in the view box's space, as oksvg applies it.
func TestBuildDrawsTheTabSVGAsTheTile(t *testing.T) {
	t.Parallel()
	const strokeMark = `<svg xmlns="http://www.w3.org/2000/svg" width="48" height="48" viewBox="0 0 24 24" preserveAspectRatio="xMinYMin" fill="none" stroke="currentColor"><path d="M4 12H20"/></svg>`
	const casedStrokeMark = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" Fill="none" stroke="currentColor"><path d="M4 12H20"/></svg>`
	const twiceStrokeMark = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 24 24" Fill="currentColor" fill="none" stroke="currentColor"><path d="M4 12H20"/></svg>`
	const styleMark = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100" style="stroke: none; Fill : currentColor"><path d="M10 10H90V90H10Z"/></svg>`
	const foreignMark = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100"><x:path xmlns:x="urn:x" d="M10 10H90V90H10Z"/></svg>`
	const overflowMark = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100" overflow="hidden"><path d="M-20 40H120V60H-20Z"/></svg>`
	const transformMark = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100" transform="translate(30 0)"><path d="M10 10H90V90H10Z"/></svg>`
	const colorTile = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100" color="#ff0000"><rect width="100" height="100" fill="#00ff00"/><path d="M25 25H75V75H25Z" fill="currentColor"/></svg>`
	for _, tc := range []struct {
		name, mark, tile, fill, ink string
		box, viewBox                string // the nested svg's x, y and side, and its viewBox
		markFill                    string // the nested svg's fill; "" is none set
		transform                   string // the root transform a <g> around the children takes
	}{
		{name: "NoFill", mark: fixtureBrandMark, fill: fixtureFill, ink: "#ffffff", box: "15 15 70", viewBox: "0 0 100 100", markFill: "currentColor"},
		{name: "LightFill", mark: brandSVG(t, "mark-currentcolor.svg"), fill: "#F7F5F4", ink: "#000000", box: "15 15 70", viewBox: "0 0 100 100", markFill: "currentColor"},
		{name: "RootFillNone", mark: strokeMark, fill: fixtureFill, ink: "#ffffff", box: "15 15 70", viewBox: "0 0 24 24", markFill: "none"},
		{name: "RootFillNoneCased", mark: casedStrokeMark, fill: fixtureFill, ink: "#ffffff", box: "15 15 70", viewBox: "0 0 24 24", markFill: "none"},
		{name: "RootFillTwice", mark: twiceStrokeMark, fill: fixtureFill, ink: "#ffffff", box: "15 15 70", viewBox: "0 0 24 24", markFill: "none"},
		{name: "RootStyleFill", mark: styleMark, fill: fixtureFill, ink: "#ffffff", box: "15 15 70", viewBox: "0 0 100 100"},
		{name: "NoViewBox", mark: brandSVG(t, "no-viewbox.svg"), fill: fixtureFill, ink: "#ffffff", box: "15 15 70", viewBox: "0 0 24 24", markFill: "currentColor"},
		{name: "XlinkUse", mark: brandSVG(t, "mark-xlink-use.svg"), fill: fixtureFill, ink: "#ffffff", box: "15 15 70", viewBox: "0 0 100 100", markFill: "currentColor"},
		{name: "ForeignNamespace", mark: foreignMark, fill: fixtureFill, ink: "#ffffff", box: "15 15 70", viewBox: "0 0 100 100", markFill: "currentColor"},
		{name: "Overflow", mark: overflowMark, fill: fixtureFill, ink: "#ffffff", box: "15 15 70", viewBox: "0 0 100 100", markFill: "currentColor"},
		{name: "RootTransform", mark: transformMark, fill: fixtureFill, ink: "#ffffff", box: "15 15 70", viewBox: "0 0 100 100", markFill: "currentColor", transform: "translate(30 0)"},
		{name: "Tile", mark: fixtureBrandMark, tile: brandSVG(t, "tile.svg"), fill: fixtureFill, ink: "#ffffff", box: "0 0 100", viewBox: "0 0 100 100"},
		{name: "TileColor", mark: fixtureBrandMark, tile: colorTile, fill: fixtureFill, ink: "#ffffff", box: "0 0 100", viewBox: "0 0 100 100"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			extra, art := files{"brand/logo.svg": tc.mark}, tc.mark
			if tc.tile != "" {
				extra["brand/tile.svg"], art = tc.tile, tc.tile
			}
			c := newFixture(t, extra)
			c.Brand.Fill = tc.fill
			if tc.tile != "" {
				c.Brand.Tile = "brand/tile.svg"
			}
			mustBuild(t, c)
			root := parseSVG(t, tabSVG(t, c.Out))
			if root.XMLName != (xml.Name{Space: "http://www.w3.org/2000/svg", Local: "svg"}) {
				t.Fatalf("the root is %v, want svg in the SVG namespace", root.XMLName)
			}
			for name, want := range map[string]string{"viewBox": "0 0 100 100", "color": tc.ink} {
				if got, _ := root.attr(name); got != want {
					t.Errorf("the root's %s is %q, want %q", name, got, want)
				}
			}
			if len(root.Nodes) != 2 {
				t.Fatalf("the root holds %d elements, want the Fill rectangle and the nested art: %s", len(root.Nodes), root.outline())
			}
			rect, nested := root.Nodes[0], root.Nodes[1]
			if got, want := (&svgNode{Nodes: []svgNode{rect}}).outline(), `<{http://www.w3.org/2000/svg}rect {}width="100" {}height="100" {}fill="`+strings.ToLower(tc.fill)+`"></>`; got != want {
				t.Errorf("the first element is %s, want the Fill rectangle %s", got, want)
			}
			box := strings.Fields(tc.box)
			for name, want := range map[string]string{"x": box[0], "y": box[1], "width": box[2], "height": box[2], "viewBox": tc.viewBox, "overflow": "visible", "fill": tc.markFill, "transform": ""} {
				if got, _ := nested.attr(name); got != want {
					t.Errorf("the nested svg's %s is %q, want %q", name, got, want)
				}
			}
			names := map[xml.Name]bool{}
			for _, a := range nested.Attrs {
				if names[a.Name] {
					t.Errorf("the nested svg sets %v twice, which a browser refuses", a.Name)
				}
				names[a.Name] = true
			}
			if _, ok := nested.attr("preserveAspectRatio"); ok {
				t.Error("the nested svg sets preserveAspectRatio; the default xMidYMid meet is the PNG's fit")
			}
			source := parseSVG(t, []byte(art))
			want := source.asNested(tc.ink)
			if tc.transform != "" {
				want = svgNode{Nodes: []svgNode{{XMLName: xml.Name{Space: "http://www.w3.org/2000/svg", Local: "g"}, Attrs: []xml.Attr{{Name: xml.Name{Local: "transform"}, Value: tc.transform}}, Nodes: want.Nodes}}}
			}
			if got, want := nested.outline(), want.outline(); got != want {
				t.Errorf("the nested svg holds\n%s\nwant the art's elements as drawn\n%s", got, want)
			}
		})
	}
}
