package webbundle_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/webbundle"
)

// assetHash is the 16 hex digits writeHashed puts in a file name. The
// golden masks it: a PNG's bytes, and so its name, follow the Go version's
// encoder, while every other byte of the manifest is Build's own.
var assetHash = regexp.MustCompile(`-[0-9a-f]{16}\.`)

const regenerate = "UPDATE_GOLDEN=1 go test ./... -run TestBuildWritesTheManifest"

// topKeys returns the member names of the JSON object body in order.
func topKeys(t testing.TB, body []byte) []string {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(body))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		t.Fatalf("the manifest is not a JSON object: %v %v", tok, err)
	}
	var keys []string
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, tok.(string))
		if err := dec.Decode(new(json.RawMessage)); err != nil {
			t.Fatal(err)
		}
	}
	return keys
}

func TestBuildWritesTheManifest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, golden string
		shortcuts    []webbundle.Shortcut
		keys         []string
	}{
		{
			name: "Shortcuts", golden: "manifest-shortcuts.golden",
			shortcuts: []webbundle.Shortcut{{Name: "Inbox", URL: "/inbox?view=unread", Icon: "mail"}, {Name: "Sent <mail> & more", URL: "/sent", Icon: "mail"}},
			keys:      []string{"id", "name", "short_name", "description", "start_url", "scope", "display", "launch_handler", "theme_color", "background_color", "color_scheme_dark", "icons", "shortcuts"},
		},
		{
			name: "None", golden: "manifest-none.golden",
			keys: []string{"id", "name", "short_name", "description", "start_url", "scope", "display", "launch_handler", "theme_color", "background_color", "color_scheme_dark", "icons"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newFixture(t, nil)
			withUI(t, c.Src)
			c.Manifest.Shortcuts = tc.shortcuts
			mustBuild(t, c)
			b := readBundle(t, c.Out)
			manifests := listed(b, stemmed("manifest", ".webmanifest"))
			if len(manifests) != 1 {
				t.Fatalf("listed manifests %q, want one", manifests)
			}
			body := readFile(t, c.Out, manifests[0])

			if got := topKeys(t, body); !slices.Equal(got, tc.keys) {
				t.Errorf("the manifest's members are %q, want %q", got, tc.keys)
			}
			var m struct {
				ThemeColor      string `json:"theme_color"`
				BackgroundColor string `json:"background_color"`
				ColorSchemeDark struct {
					ThemeColor      string `json:"theme_color"`
					BackgroundColor string `json:"background_color"`
				} `json:"color_scheme_dark"`
				Icons     []struct{ Src, Sizes, Type, Purpose string } `json:"icons"`
				Shortcuts []struct {
					Name, URL string
					Icons     []struct{ Src, Sizes, Type string } `json:"icons"`
				} `json:"shortcuts"`
			}
			if err := json.Unmarshal(body, &m); err != nil {
				t.Fatal(err)
			}
			for got, want := range map[string]string{
				m.ThemeColor: fixtureLightShell, m.BackgroundColor: fixtureLightPage,
				m.ColorSchemeDark.ThemeColor: fixtureDarkShell, m.ColorSchemeDark.BackgroundColor: fixtureDarkPage,
			} {
				if got != want {
					t.Errorf("a theme colour is %q, want %q", got, want)
				}
			}
			var srcs []string
			for _, i := range m.Icons {
				srcs = append(srcs, i.Src)
			}
			for i, s := range m.Shortcuts {
				if s.Name != tc.shortcuts[i].Name || s.URL != tc.shortcuts[i].URL {
					t.Errorf("shortcut %d is %q %q, want %+v", i, s.Name, s.URL, tc.shortcuts[i])
				}
				for _, i := range s.Icons {
					srcs = append(srcs, i.Src)
				}
			}
			for _, src := range srcs {
				if _, ok := b.Files[strings.TrimPrefix(src, "/")]; !ok || !strings.HasPrefix(src, "/assets/") {
					t.Errorf("icon src %q is not a listed file under /assets/", src)
				}
			}

			masked := assetHash.ReplaceAll(body, []byte("-@HASH@."))
			golden := filepath.Join("testdata", tc.golden)
			if os.Getenv("UPDATE_GOLDEN") == "1" {
				if err := os.WriteFile(golden, masked, 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatalf("read %s: %v; write it with %s", golden, err, regenerate)
			}
			if !bytes.Equal(masked, want) {
				t.Errorf("the manifest, hashes masked, is\n%s\nwant %s\n%s\nregenerate with %s", masked, golden, want, regenerate)
			}
		})
	}
}

func repeat(n int) string { return strings.Repeat("a", n) }

// TestBuildRefusesBrandAndManifest holds every check of the brand block,
// the theme colours and the manifest, each refused before Out is cleared.
func TestBuildRefusesBrandAndManifest(t *testing.T) {
	t.Parallel()
	type row struct {
		edit  func(c *webbundle.Config)
		extra files
		name  string
		want  []string
		noUI  bool
	}
	mark := func(name, fixture string, want ...string) row {
		return row{name: name, extra: files{"brand/x.svg": brandSVG(t, fixture)}, edit: func(c *webbundle.Config) { c.Brand.Mark = "brand/x.svg" }, want: append([]string{"Config.Brand.Mark", "brand/x.svg"}, want...)}
	}
	const badEscape = `holds a "%" that two hex digits do not follow`
	shortcut := func(name string, s webbundle.Shortcut, want ...string) row {
		return row{name: name, edit: func(c *webbundle.Config) {
			c.Manifest.Shortcuts = []webbundle.Shortcut{{Name: "Inbox", URL: "/inbox", Icon: "mail"}, s}
		}, want: want}
	}
	ok := webbundle.Shortcut{Name: "Sent", URL: "/sent", Icon: "mail"}
	with := func(edit func(s *webbundle.Shortcut)) webbundle.Shortcut {
		s := ok
		edit(&s)
		return s
	}
	rows := []row{
		{name: "MarkEmpty", edit: func(c *webbundle.Config) { c.Brand.Mark = "" }, want: []string{"Config.Brand.Mark"}},
		{name: "MarkMissing", edit: func(c *webbundle.Config) { c.Brand.Mark = "brand/none.svg" }, want: []string{"Config.Brand.Mark", "brand/none.svg"}},
		{name: "MarkOutsideSrc", edit: func(c *webbundle.Config) { c.Brand.Mark = "../mark.svg" }, want: []string{"Config.Brand.Mark", "../mark.svg"}},
		{name: "MarkNotSVG", edit: func(c *webbundle.Config) { c.Brand.Mark = "package.json" }, want: []string{"Config.Brand.Mark", "package.json", ".svg"}},
		{
			name:  "MarkOverTheCap",
			extra: files{"brand/x.svg": strings.Replace(fixtureBrandMark, "<path", "<!--"+strings.Repeat("x", 256<<10)+"--><path", 1)},
			edit:  func(c *webbundle.Config) { c.Brand.Mark = "brand/x.svg" },
			want:  []string{"Config.Brand.Mark", "brand/x.svg", "262144"},
		},
		mark("MarkNotXML", "not-xml.svg", "XML"),
		mark("MarkRootNotSVG", "not-svg-root.svg", "<svg>"),
		mark("MarkNoNamespace", "no-namespace.svg", "namespace"),
		mark("MarkBadViewBox", "bad-viewbox.svg", "viewBox"),
		mark("MarkText", "refused-text.svg", "<text>"),
		mark("MarkTextNoNamespace", "refused-text-nons.svg", "<text>"),
		mark("MarkFilter", "refused-filter.svg", "<filter>"),
		mark("MarkMask", "refused-mask.svg", "<mask>"),
		mark("MarkClipPath", "refused-clipPath.svg", "<clipPath>"),
		mark("MarkImage", "refused-image.svg", "<image>"),
		mark("MarkForeignObject", "refused-foreignObject.svg", "<foreignObject>"),
		mark("MarkStyle", "refused-style.svg", "<style>"),
		mark("MarkExternalUse", "mark-external-use.svg", "other.svg#a"),
		mark("MarkCurrentColorLowerCase", "mark-lowercase.svg", `"currentcolor"`),
		mark("MarkTwoColours", "mark-two-colour.svg", "#3372bf"),
		mark("MarkTwoColoursInStyle", "mark-two-colour-style.svg", "style declaration", "fill:#3372bf"),
		mark("MarkStrokeInStyle", "mark-stroke-style.svg", "stroke:#fff"),
		mark("MarkNamespacedStyle", "mark-namespaced-style.svg", "style declaration", "fill:#3372bf"),
		mark("MarkHiddenLayer", "hidden-display-style.svg", `"display:none"`, "hides content"),
		{
			name: "TileHiddenShape", extra: files{"brand/x.svg": brandSVG(t, "hidden-visibility.svg")},
			edit: func(c *webbundle.Config) { c.Brand.Tile = "brand/x.svg" }, want: []string{"Config.Brand.Tile", "brand/x.svg", "visibility", "hides content"},
		},
		{
			name: "TileRefusedElement", extra: files{"brand/x.svg": brandSVG(t, "refused-filter.svg")},
			edit: func(c *webbundle.Config) { c.Brand.Tile = "brand/x.svg" }, want: []string{"Config.Brand.Tile", "brand/x.svg", "<filter>"},
		},
		{
			name: "MaskableRefusedElement", extra: files{"brand/x.svg": brandSVG(t, "refused-image-nons.svg")},
			edit: func(c *webbundle.Config) { c.Brand.Maskable = "brand/x.svg" }, want: []string{"Config.Brand.Maskable", "brand/x.svg", "<image>"},
		},
		{
			name: "MonochromeRefusedElement", extra: files{"brand/x.svg": brandSVG(t, "refused-mask.svg")},
			edit: func(c *webbundle.Config) { c.Brand.Monochrome = "brand/x.svg" }, want: []string{"Config.Brand.Monochrome", "brand/x.svg", "<mask>"},
		},
		{name: "MonochromeMissing", edit: func(c *webbundle.Config) { c.Brand.Monochrome = "brand/none.svg" }, want: []string{"Config.Brand.Monochrome", "brand/none.svg"}},
		{name: "FillEmpty", edit: func(c *webbundle.Config) { c.Brand.Fill = "" }, want: []string{"Config.Brand.Fill", `""`}},
		{name: "FillShortHex", edit: func(c *webbundle.Config) { c.Brand.Fill = "#fff" }, want: []string{"Config.Brand.Fill", `"#fff"`}},
		{name: "FillName", edit: func(c *webbundle.Config) { c.Brand.Fill = "red" }, want: []string{"Config.Brand.Fill", `"red"`}},

		{name: "NameEmpty", edit: func(c *webbundle.Config) { c.Manifest.Name = "" }, want: []string{"Config.Manifest.Name"}},
		{name: "Name46Runes", edit: func(c *webbundle.Config) { c.Manifest.Name = strings.Repeat("é", 46) }, want: []string{"Config.Manifest.Name", "45"}},
		{name: "NameNotUTF8", edit: func(c *webbundle.Config) { c.Manifest.Name = "Fixture \xff" }, want: []string{"Config.Manifest.Name", "UTF-8"}},
		{name: "NameBell", edit: func(c *webbundle.Config) { c.Manifest.Name = "Fixture\aApp" }, want: []string{"Config.Manifest.Name", "U+0007"}},
		{name: "NameNextLine", edit: func(c *webbundle.Config) { c.Manifest.Name = "Fixture\u0085App" }, want: []string{"Config.Manifest.Name", "U+0085"}},
		{name: "NameLeadingSpace", edit: func(c *webbundle.Config) { c.Manifest.Name = " Fixture" }, want: []string{"Config.Manifest.Name", "white space"}},
		{name: "NameTrailingSpace", edit: func(c *webbundle.Config) { c.Manifest.Name = "Fixture " }, want: []string{"Config.Manifest.Name", "white space"}},
		{name: "ShortNameEmpty", edit: func(c *webbundle.Config) { c.Manifest.ShortName = "" }, want: []string{"Config.Manifest.ShortName"}},
		{name: "ShortName13Runes", edit: func(c *webbundle.Config) { c.Manifest.ShortName = repeat(13) }, want: []string{"Config.Manifest.ShortName", "12"}},
		{name: "DescriptionEmpty", edit: func(c *webbundle.Config) { c.Manifest.Description = "" }, want: []string{"Config.Manifest.Description"}},
		{name: "Description301Runes", edit: func(c *webbundle.Config) { c.Manifest.Description = repeat(301) }, want: []string{"Config.Manifest.Description", "300"}},
		{name: "FourShortcuts", edit: func(c *webbundle.Config) { c.Manifest.Shortcuts = []webbundle.Shortcut{ok, ok, ok, ok} }, want: []string{"Config.Manifest.Shortcuts", "4", "3"}},
		shortcut("ShortcutNameEmpty", with(func(s *webbundle.Shortcut) { s.Name = "" }), "Config.Manifest.Shortcuts[1].Name"),
		shortcut("ShortcutName46Runes", with(func(s *webbundle.Shortcut) { s.Name = repeat(46) }), "Config.Manifest.Shortcuts[1].Name", "45"),
		shortcut("ShortcutNameControl", with(func(s *webbundle.Shortcut) { s.Name = "Sent\x1f" }), "Config.Manifest.Shortcuts[1].Name", "U+001F"),
		shortcut("ShortcutURLEmpty", with(func(s *webbundle.Shortcut) { s.URL = "" }), "Config.Manifest.Shortcuts[1].URL"),
		shortcut("ShortcutURLOtherHost", with(func(s *webbundle.Shortcut) { s.URL = "//x" }), "Config.Manifest.Shortcuts[1].URL", "root-relative"),
		shortcut("ShortcutURLBackslash", with(func(s *webbundle.Shortcut) { s.URL = `/\x` }), "Config.Manifest.Shortcuts[1].URL", "root-relative"),
		shortcut("ShortcutURLRelative", with(func(s *webbundle.Shortcut) { s.URL = "x" }), "Config.Manifest.Shortcuts[1].URL", "root-relative"),
		shortcut("ShortcutURLAbsolute", with(func(s *webbundle.Shortcut) { s.URL = "https://example.com/" }), "Config.Manifest.Shortcuts[1].URL", "root-relative"),
		shortcut("ShortcutURLDotSegment", with(func(s *webbundle.Shortcut) { s.URL = "/a/../b" }), "Config.Manifest.Shortcuts[1].URL", "dot segment"),
		shortcut("ShortcutURLEncodedDotSegment", with(func(s *webbundle.Shortcut) { s.URL = "/a/%2E%2e/b" }), "Config.Manifest.Shortcuts[1].URL", "dot segment"),
		shortcut("ShortcutURLBadEscape", with(func(s *webbundle.Shortcut) { s.URL = "/a%zz" }), "Config.Manifest.Shortcuts[1].URL", badEscape),
		shortcut("ShortcutURLBadQueryEscape", with(func(s *webbundle.Shortcut) { s.URL = "/a?q=%zz" }), "Config.Manifest.Shortcuts[1].URL", badEscape),
		shortcut("ShortcutURLShortQueryEscape", with(func(s *webbundle.Shortcut) { s.URL = "/a?q=%7" }), "Config.Manifest.Shortcuts[1].URL", badEscape),
		shortcut("ShortcutURLBadFragmentEscape", with(func(s *webbundle.Shortcut) { s.URL = "/a#%zz" }), "Config.Manifest.Shortcuts[1].URL", badEscape),
		// JSON writes the byte 0xff as U+FFFD, three bytes of another URL.
		shortcut("ShortcutURLNotUTF8", with(func(s *webbundle.Shortcut) { s.URL = "/a\xffb" }), "Config.Manifest.Shortcuts[1].URL", "not valid UTF-8"),
		shortcut("ShortcutURL513Bytes", with(func(s *webbundle.Shortcut) { s.URL = "/" + repeat(512) }), "Config.Manifest.Shortcuts[1].URL", "512"),
		shortcut("ShortcutURL514BytesEncoded", with(func(s *webbundle.Shortcut) { s.URL = "/" + repeat(510) + "|" }), "Config.Manifest.Shortcuts[1].URL", "514 bytes as written to the manifest"),
		shortcut("ShortcutURLControl", with(func(s *webbundle.Shortcut) { s.URL = "/sent\u0085" }), "Config.Manifest.Shortcuts[1].URL", "U+0085"),
		shortcut("ShortcutIconEmpty", with(func(s *webbundle.Shortcut) { s.Icon = "" }), "Config.Manifest.Shortcuts[1].Icon"),
		shortcut("ShortcutIconUpperCase", with(func(s *webbundle.Shortcut) { s.Icon = "Library" }), "Config.Manifest.Shortcuts[1].Icon", `"Library"`),
		shortcut("ShortcutIconDoubleHyphen", with(func(s *webbundle.Shortcut) { s.Icon = "a--b" }), "Config.Manifest.Shortcuts[1].Icon", `"a--b"`),
		shortcut("ShortcutIconLeadingHyphen", with(func(s *webbundle.Shortcut) { s.Icon = "-a" }), "Config.Manifest.Shortcuts[1].Icon", `"-a"`),
		shortcut("ShortcutIconPath", with(func(s *webbundle.Shortcut) { s.Icon = "../mail" }), "Config.Manifest.Shortcuts[1].Icon", `"../mail"`),
		shortcut("ShortcutIconMissing", with(func(s *webbundle.Shortcut) { s.Icon = "library" }), `Config.Manifest.Shortcuts[1].Icon "library"`, "node_modules/@cplieger/ui/icons/svg/library.svg"),
		{
			name: "ShortcutIconRefused", extra: files{"node_modules/@cplieger/ui/icons/svg/text.svg": brandSVG(t, "refused-text.svg")},
			edit: func(c *webbundle.Config) {
				c.Manifest.Shortcuts = []webbundle.Shortcut{ok, {Name: "Text", URL: "/text", Icon: "text"}}
			},
			want: []string{`Config.Manifest.Shortcuts[1].Icon "text"`, "icons/svg/text.svg", "<text>"},
		},
		{
			name: "ShortcutIconHidden", extra: files{"node_modules/@cplieger/ui/icons/svg/hidden.svg": brandSVG(t, "hidden-display-style.svg")},
			edit: func(c *webbundle.Config) {
				c.Manifest.Shortcuts = []webbundle.Shortcut{{Name: "Hidden", URL: "/hidden", Icon: "hidden"}}
			},
			want: []string{`Config.Manifest.Shortcuts[0].Icon "hidden"`, "icons/svg/hidden.svg", "hides content"},
		},
		{
			name: "NoUIInstalled", noUI: true,
			edit: func(c *webbundle.Config) { c.Manifest.Shortcuts = []webbundle.Shortcut{ok} },
			want: []string{`Config.Manifest.Shortcuts[0].Icon "mail"`, "node_modules/@cplieger/ui/icons/svg/mail.svg"},
		},
	}
	themes := []struct {
		field string
		set   func(c *webbundle.Config, v string)
	}{
		{"Config.ThemeColor.Light.Shell", func(c *webbundle.Config, v string) { c.ThemeColor.Light.Shell = v }},
		{"Config.ThemeColor.Light.Page", func(c *webbundle.Config, v string) { c.ThemeColor.Light.Page = v }},
		{"Config.ThemeColor.Dark.Shell", func(c *webbundle.Config, v string) { c.ThemeColor.Dark.Shell = v }},
		{"Config.ThemeColor.Dark.Page", func(c *webbundle.Config, v string) { c.ThemeColor.Dark.Page = v }},
	}
	for _, th := range themes {
		for _, v := range []string{"", "#fff", "red"} {
			rows = append(rows, row{
				name: strings.ReplaceAll(strings.TrimPrefix(th.field, "Config."), ".", "") + map[string]string{"": "Empty", "#fff": "ShortHex", "red": "Name"}[v],
				edit: func(c *webbundle.Config) { th.set(c, v) },
				want: []string{th.field, `"` + v + `"`, "cp-shell-colours"},
			})
		}
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newFixture(t, tc.extra)
			if !tc.noUI {
				withUI(t, c.Src)
			}
			tc.edit(&c)
			buildRefused(t, c, tc.want...)
			outMissing(t, c.Out)
		})
	}
}

// The overrides may hold any colour: a Tile or Maskable override is the
// app's art as drawn.
func TestBuildTakesColouredOverrides(t *testing.T) {
	t.Parallel()
	c := newFixture(t, files{"brand/two.svg": brandSVG(t, "mark-two-colour.svg"), "brand/style.svg": brandSVG(t, "mark-two-colour-style.svg")})
	c.Brand.Tile, c.Brand.Maskable, c.Brand.Monochrome = "brand/two.svg", "brand/style.svg", "brand/two.svg"
	if _, err := webbundle.Build(c); err != nil {
		t.Errorf("Build refused two-colour overrides: %v", err)
	}
}

// TestBuildWritesShortcutURLsPathEncoded holds httpserver.CanonicalPaths'
// rule: a raw '|' or '^' in a shortcut's path is written %7C and %5E, and
// an escape, the query and the fragment are written as given.
func TestBuildWritesShortcutURLsPathEncoded(t *testing.T) {
	t.Parallel()
	// A manifest holds at most 3 shortcuts, so the cases go in two builds.
	for _, cases := range [][]struct{ url, want string }{
		{
			{"/a|b^c", "/a%7Cb%5Ec"},
			{"/a%7Cb%5Ec%41", "/a%7Cb%5Ec%41"},
			{"/a|b?q=x|y^z#f|g", "/a%7Cb?q=x|y^z#f|g"},
		},
		{
			{"/a%7C|b", "/a%7C%7Cb"},
			{"/a^b#f^g", "/a%5Eb#f^g"},
			{"/" + repeat(508) + "|", "/" + repeat(508) + "%7C"},
		},
	} {
		c := newFixture(t, nil)
		withUI(t, c.Src)
		for _, tc := range cases {
			c.Manifest.Shortcuts = append(c.Manifest.Shortcuts, webbundle.Shortcut{Name: "Inbox", URL: tc.url, Icon: "mail"})
		}
		mustBuild(t, c)
		manifests := listed(readBundle(t, c.Out), stemmed("manifest", ".webmanifest"))
		if len(manifests) != 1 {
			t.Fatalf("listed manifests %q, want one", manifests)
		}
		var m struct{ Shortcuts []struct{ URL string } }
		if err := json.Unmarshal(readFile(t, c.Out, manifests[0]), &m); err != nil {
			t.Fatal(err)
		}
		if len(m.Shortcuts) != len(cases) {
			t.Fatalf("the manifest has %d shortcuts, want %d", len(m.Shortcuts), len(cases))
		}
		for i, tc := range cases {
			if got := m.Shortcuts[i].URL; got != tc.want {
				t.Errorf("shortcut URL %q is written %q, want %q", tc.url, got, tc.want)
			}
		}
	}
}

// TestBuildRefusesAShortcutURLWithoutEchoingIt holds that a refused
// shortcut URL's error names the field and a fixed reason, not the URL.
func TestBuildRefusesAShortcutURLWithoutEchoingIt(t *testing.T) {
	t.Parallel()
	for _, u := range []string{"//evil.example", `/\evil`, "evil", "https://evil.example/", "/a/../evil", "/evil%zz", "/evil?q=%zz", "/evil#%zz", "/evil\xff", "/evil" + strings.Repeat("|", 200)} {
		c := newFixture(t, nil)
		withUI(t, c.Src)
		c.Manifest.Shortcuts = []webbundle.Shortcut{{Name: "Inbox", URL: u, Icon: "mail"}}
		_, err := webbundle.Build(c)
		if err == nil {
			t.Fatalf("Build took the shortcut URL %q", u)
		}
		if msg := err.Error(); !strings.Contains(msg, "Config.Manifest.Shortcuts[0].URL") || strings.Contains(msg, "evil") || strings.Contains(msg, "%zz") {
			t.Errorf("the error for %q is %q, want the field and no part of the URL", u, msg)
		}
	}
}

// A dot segment counts in the path only: a fragment or query may hold one.
func TestBuildTakesADotSegmentPastThePath(t *testing.T) {
	t.Parallel()
	c := newFixture(t, nil)
	withUI(t, c.Src)
	c.Manifest.Shortcuts = []webbundle.Shortcut{{Name: "Inbox", URL: "/a?p=/../b", Icon: "mail"}, {Name: "Feed", URL: "/a#/../b", Icon: "mail"}}
	mustBuild(t, c)
}
