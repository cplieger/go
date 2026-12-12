package webbundle_test

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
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
	marks := listed(b, stemmed("logo", ".svg"))
	if len(marks) != 1 || string(readFile(t, c.Out, marks[0])) != fixtureBrandMark {
		t.Fatalf("listed marks %q, want one assets/logo-<hash>.svg holding the mark's bytes", marks)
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
			`href="/` + marks[0] + `"`, `type="image/svg+xml"`,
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

// Each override is drawn full-bleed as written over Fill; the Monochrome
// override keeps only its alpha.
func TestBuildDrawsTheBrandOverrides(t *testing.T) {
	t.Parallel()
	c := newFixture(t, files{
		"brand/tile.svg":       brandSVG(t, "tile.svg"),
		"brand/maskable.svg":   brandSVG(t, "maskable.svg"),
		"brand/monochrome.svg": brandSVG(t, "monochrome.svg"),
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
		// monochrome.svg: a red square from 20% to 80%, made white.
		{stem: "icon-monochrome-512", size: 512, corner: color.NRGBA{}, centre: white},
	} {
		name, img := onePNG(t, c.Out, b, tc.stem, tc.size)
		if got := nrgba(img, 1, 1); got.A != tc.corner.A || got.A != 0 && got != tc.corner {
			t.Errorf("%s corner pixel is %v, want %v", name, got, tc.corner)
		}
		if got := nrgba(img, tc.size/2, tc.size/2); got != tc.centre {
			t.Errorf("%s centre pixel is %v, want %v", name, got, tc.centre)
		}
	}
	marks := listed(b, regexp.MustCompile(`^assets/[^/]+\.svg$`))
	if len(marks) != 1 || !stemmed("logo", ".svg").MatchString(marks[0]) {
		t.Errorf("listed SVGs %q, want the logo alone: an override is drawn, not shipped", marks)
	}
}

// A failure that needs drawing comes after Out is cleared and leaves no
// bundle.json.
func TestBuildDrawFailureLeavesNoBundle(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		edit func(c *webbundle.Config)
		name string
		ui   bool
		want []string
	}{
		{name: "MarkDrawsNothing", edit: func(c *webbundle.Config) { c.Brand.Mark = "brand/empty.svg" }, want: []string{"Config.Brand.Mark", "brand/empty.svg", "draws nothing"}},
		{name: "TileDrawsNothing", edit: func(c *webbundle.Config) { c.Brand.Tile = "brand/empty.svg" }, want: []string{"Config.Brand.Tile", "brand/empty.svg", "draws nothing"}},
		{
			name: "ShortcutIconMissing", ui: true,
			edit: func(c *webbundle.Config) {
				c.Manifest.Shortcuts = []webbundle.Shortcut{{Name: "Library", URL: "/library", Icon: "library"}}
			},
			want: []string{`"Library"`, `"library"`, "node_modules/@cplieger/ui/icons/svg/library.svg"},
		},
		{
			name: "NoUIInstalled",
			edit: func(c *webbundle.Config) {
				c.Manifest.Shortcuts = []webbundle.Shortcut{{Name: "Inbox", URL: "/inbox", Icon: "mail"}}
			},
			want: []string{`"Inbox"`, `"mail"`},
		},
		{
			name: "ShortcutIconRefused", ui: true,
			edit: func(c *webbundle.Config) {
				c.Manifest.Shortcuts = []webbundle.Shortcut{{Name: "Text", URL: "/text", Icon: "text"}}
			},
			want: []string{`"Text"`, "icons/svg/text.svg", "<text>"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newFixture(t, files{"brand/empty.svg": brandSVG(t, "mark-empty.svg")})
			if tc.ui {
				withUI(t, c.Src)
				writeFiles(t, c.Src, files{"node_modules/@cplieger/ui/icons/svg/text.svg": brandSVG(t, "refused-text.svg")})
			}
			tc.edit(&c)
			buildRefused(t, c, tc.want...)
			if _, err := os.Stat(c.Out); err != nil {
				t.Errorf("Out after a draw failure: %v; the failure comes after the clear", err)
			}
			unbuilt(t, c.Out)
		})
	}
}

// A brand file's name may hold a character a URL reads otherwise: '#'
// starts a fragment and '%' an escape. Each emitted URL, parsed as a
// browser parses it, requests the file written.
func TestIconURLsEscapeTheFileName(t *testing.T) {
	t.Parallel()
	c := newFixture(t, files{"brand/mark#1 100%.svg": fixtureBrandMark})
	c.Brand.Mark = "brand/mark#1 100%.svg"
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

// Build writes every icon link itself, so a shell carrying one, in any case
// and anywhere in the document, is refused before Out is cleared.
func TestBuildRefusesShellWithIconLink(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, rel, field string }{
		{"Icon", "icon", "Config.Brand"},
		{"IconUpperCase", "Icon", "Config.Brand"},
		{"ShortcutIcon", "shortcut icon", "Config.Brand"},
		{"AppleTouchIcon", "apple-touch-icon", "Config.Brand"},
		{"AppleTouchIconPrecomposed", "apple-touch-icon-precomposed", "Config.Brand"},
		{"Manifest", "manifest", "Config.Manifest"},
		{"ManifestUpperCase", "MANIFEST", "Config.Manifest"},
	} {
		for _, at := range []string{"</head>", "</body>"} {
			t.Run(tc.name+strings.Trim(at, "</>"), func(t *testing.T) {
				t.Parallel()
				c := newFixture(t, files{"index.html": strings.Replace(fixtureShell, at, `<link rel="`+tc.rel+`" href="/mine">`+"\n"+at, 1)})
				buildRefused(t, c, "shell index.html", `<link rel="`+tc.rel+`">`, "Build writes it from "+tc.field)
				outMissing(t, c.Out)
			})
		}
	}
}
