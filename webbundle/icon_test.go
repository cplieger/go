package webbundle_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"image"
	"image/png"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpserver/v3/httpservertest"
	"github.com/cplieger/go/webbundle"
)

// purposeSizes are the PNGs Build needs of each purpose.
var purposeSizes = map[webbundle.IconPurpose][]int{
	webbundle.PurposeAny:        {32, 180, 192, 512},
	webbundle.PurposeMaskable:   {192, 512},
	webbundle.PurposeMonochrome: {192, 512},
}

// purposeFill is each purpose's PNG fill, so two purposes' PNGs of one size
// differ.
var purposeFill = map[webbundle.IconPurpose]byte{
	webbundle.PurposeAny:        0x80,
	webbundle.PurposeMaskable:   0x40,
	webbundle.PurposeMonochrome: 0x20,
}

// sizesOf maps each PNG purpose p needs to the size it is drawn at.
func sizesOf(p webbundle.IconPurpose) map[webbundle.IconPNG]int {
	m := map[webbundle.IconPNG]int{}
	for _, size := range purposeSizes[p] {
		m[webbundle.IconPNG{Purpose: p, Size: size}] = size
	}
	return m
}

var (
	anyPNGs        = sizesOf(webbundle.PurposeAny)
	maskablePNGs   = sizesOf(webbundle.PurposeMaskable)
	monochromePNGs = sizesOf(webbundle.PurposeMonochrome)
)

func decodePNG(t testing.TB, body []byte) image.Image {
	t.Helper()
	img, err := png.Decode(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("decode PNG: %v", err)
	}
	return img
}

func solidPNG(t testing.TB, size int, fill byte) string {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	for i := range img.Pix {
		img.Pix[i] = fill
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

// committedPNGs adds a solid PNG to tree for each key, drawn at the size
// the key maps to, and returns IconPNGs naming them.
func committedPNGs(t testing.TB, tree files, sizes map[webbundle.IconPNG]int) map[webbundle.IconPNG]string {
	t.Helper()
	names := map[webbundle.IconPNG]string{}
	for k, drawn := range sizes {
		names[k] = "icons/" + cmp.Or(string(k.Purpose), "any") + "-" + strconv.Itoa(k.Size) + ".png"
		tree[names[k]] = solidPNG(t, drawn, purposeFill[k.Purpose])
	}
	return names
}

// iconSet adds icon.svg and the PNGs of PurposeAny and of each of purposes
// to tree, and returns IconPNGs naming the PNGs.
func iconSet(t testing.TB, tree files, purposes ...webbundle.IconPurpose) map[webbundle.IconPNG]string {
	t.Helper()
	tree["icon.svg"] = fixtureMark
	sizes := maps.Clone(anyPNGs)
	for _, p := range purposes {
		maps.Copy(sizes, sizesOf(p))
	}
	return committedPNGs(t, tree, sizes)
}

// pngsBySize maps each PNG b lists under assets/ to its width, failing on a
// PNG that is not square.
func pngsBySize(t testing.TB, out string, b httpserver.Bundle) map[int]string {
	t.Helper()
	got := map[int]string{}
	for _, name := range listed(b, regexp.MustCompile(`^assets/.+\.png$`)) {
		bounds := decodePNG(t, readFile(t, out, name)).Bounds()
		if bounds.Dx() != bounds.Dy() {
			t.Errorf("%s is %dx%d, not square", name, bounds.Dx(), bounds.Dy())
		}
		got[bounds.Dx()] = name
	}
	return got
}

var linkTag = regexp.MustCompile(`(?is)<link\b[^>]*>`)

func attr(tag, name string) string {
	m := regexp.MustCompile(`(?i)\s` + name + `\s*=\s*"([^"]*)"`).FindStringSubmatch(tag)
	if m == nil {
		return ""
	}
	return m[1]
}

func TestIconWritesHashedFilesAndLinks(t *testing.T) {
	t.Parallel()
	tree := files{"manifest.json": `{"name": "Fixture App"}`}
	names := iconSet(t, tree)
	c := newFixture(t, tree)
	c.Icon, c.IconPNGs, c.Manifest = "icon.svg", names, "manifest.json"
	mustBuild(t, c)
	b := readBundle(t, c.Out)

	svgs := listed(b, regexp.MustCompile(`^assets/[^/]+\.svg$`))
	if len(svgs) != 1 || string(readFile(t, c.Out, svgs[0])) != fixtureMark || !hashedName("icon.svg").MatchString(svgs[0]) {
		t.Fatalf("listed SVGs %q, want one assets/icon-<hash>.svg holding the icon's bytes", svgs)
	}
	pngs := pngsBySize(t, c.Out, b)
	if got := slices.Sorted(maps.Keys(pngs)); !slices.Equal(got, purposeSizes[webbundle.PurposeAny]) {
		t.Fatalf("listed PNG sizes %v, want %v", got, purposeSizes[webbundle.PurposeAny])
	}
	for k, name := range names {
		if string(readFile(t, c.Out, pngs[k.Size])) != tree[name] {
			t.Errorf("the %d px PNG %q does not hold %s's bytes", k.Size, pngs[k.Size], name)
		}
		if want := hashedName(path.Base(name)); !want.MatchString(pngs[k.Size]) {
			t.Errorf("the %d px PNG is at %q, want %s", k.Size, pngs[k.Size], want)
		}
	}
	manifests := listed(b, regexp.MustCompile(`^assets/[^/]+\.webmanifest$`))
	if len(manifests) != 1 {
		t.Fatalf("listed manifests %q, want one", manifests)
	}
	got := decodeJSON(t, readFile(t, c.Out, manifests[0]))
	want := map[string]any{
		"name": "Fixture App",
		"icons": []any{
			map[string]any{"src": "/" + pngs[192], "sizes": "192x192", "type": "image/png"},
			map[string]any{"src": "/" + pngs[512], "sizes": "512x512", "type": "image/png"},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("manifest %v, want %v", got, want)
	}

	shell := string(readFile(t, c.Out, "index.html"))
	head, _, ok := strings.Cut(shell, "</head>")
	if !ok {
		t.Fatalf("index.html has no </head>:\n%s", shell)
	}
	links := map[string][]string{}
	for _, tag := range linkTag.FindAllString(head, -1) {
		links[attr(tag, "rel")] = append(links[attr(tag, "rel")], attr(tag, "href"))
	}
	slices.Sort(links["icon"])
	for rel, want := range map[string][]string{
		"icon":             slices.Sorted(slices.Values([]string{"/" + svgs[0], "/" + pngs[32]})),
		"apple-touch-icon": {"/" + pngs[180]},
		"manifest":         {"/" + manifests[0]},
	} {
		if !slices.Equal(links[rel], want) {
			t.Errorf("rel=%s links %q, want %q", rel, links[rel], want)
		}
	}
	last := linkTag.FindAllStringIndex(head, -1)
	if len(last) == 0 || strings.TrimSpace(head[last[len(last)-1][1]:]) != "" {
		t.Errorf("the icon links are not the end of <head>:\n%s", head)
	}
	if i := strings.Index(head, `rel="stylesheet"`); i < 0 || i > strings.Index(head, "apple-touch-icon") {
		t.Errorf("the icon links do not follow the shell's own head:\n%s", head)
	}

	cfg := httpserver.SPAConfig{Assets: os.DirFS(c.Out), Pages: spaPages(c.Pages), APIPrefix: c.APIPrefix}
	h, err := httpserver.SPA(cfg)
	if err != nil {
		t.Fatalf("httpserver.SPA refuses the built tree: %v", err)
	}
	httpservertest.CheckSPA(t, h, cfg)
}

func TestIconRefusesShellWithIconLink(t *testing.T) {
	t.Parallel()
	for _, rel := range []string{"icon", "apple-touch-icon", "manifest"} {
		t.Run(rel, func(t *testing.T) {
			t.Parallel()
			tree := files{"index.html": strings.Replace(fixtureShell, "</head>", `<link rel="`+rel+`" href="/mine">`+"\n</head>", 1)}
			names := iconSet(t, tree)
			c := newFixture(t, tree)
			c.Icon, c.IconPNGs = "icon.svg", names
			buildRefused(t, c, "index.html", rel)
		})
	}
}

// manifestIconsOf reads the built manifest's icons of one purpose ("" for
// those listed with none) by size, failing on a purpose the manifest spec
// does not define, a size listed twice, or an icon not listed in
// bundle.json. It also returns every icon's purpose in manifest order.
func manifestIconsOf(t testing.TB, out, purpose string) (bySize map[int]string, order []string) {
	t.Helper()
	b := readBundle(t, out)
	manifests := listed(b, regexp.MustCompile(`^assets/[^/]+\.webmanifest$`))
	if len(manifests) != 1 {
		t.Fatalf("listed manifests %q, want one", manifests)
	}
	var m struct {
		Icons []struct{ Src, Sizes, Type, Purpose string } `json:"icons"`
	}
	if err := json.Unmarshal(readFile(t, out, manifests[0]), &m); err != nil {
		t.Fatal(err)
	}
	bySize = map[int]string{}
	for _, i := range m.Icons {
		order = append(order, i.Purpose)
		if !slices.Contains([]string{"", "maskable", "monochrome"}, i.Purpose) {
			t.Errorf("icon %s has purpose %q; want none, \"maskable\" or \"monochrome\"", i.Src, i.Purpose)
		}
		if i.Purpose != purpose {
			continue
		}
		w, h, _ := strings.Cut(i.Sizes, "x")
		size, err := strconv.Atoi(w)
		if err != nil || w != h || i.Type != "image/png" {
			t.Fatalf("icon %+v: want a square image/png", i)
		}
		file := strings.TrimPrefix(i.Src, "/")
		if _, ok := b.Files[file]; !ok || !strings.HasPrefix(i.Src, "/assets/") {
			t.Errorf("icon src %q is not a listed file under /assets/", i.Src)
		}
		if _, dup := bySize[size]; dup {
			t.Errorf("two %q icons of %d px", purpose, size)
		}
		bySize[size] = file
	}
	return bySize, order
}

// Each of the manifest spec's three purposes
// (https://www.w3.org/TR/appmanifest/#purpose-member) comes from its own
// committed PNGs, listed only in the manifest but for "any".
func TestIconPurposes(t *testing.T) {
	t.Parallel()
	t.Run("ListedInTheManifest", func(t *testing.T) {
		t.Parallel()
		tree := files{"manifest.json": `{"name": "Fixture App"}`}
		names := iconSet(t, tree, webbundle.PurposeMaskable, webbundle.PurposeMonochrome)
		c := newFixture(t, tree)
		c.Icon, c.IconPNGs, c.Manifest = "icon.svg", names, "manifest.json"
		mustBuild(t, c)
		shell := string(readFile(t, c.Out, "index.html"))
		var order []string
		for _, p := range []webbundle.IconPurpose{webbundle.PurposeAny, webbundle.PurposeMaskable, webbundle.PurposeMonochrome} {
			var got map[int]string
			got, order = manifestIconsOf(t, c.Out, string(p))
			if len(got) != 2 {
				t.Errorf("the manifest lists %q icons %v; want 192 and 512 px", p, got)
			}
			for _, size := range []int{192, 512} {
				name := names[webbundle.IconPNG{Purpose: p, Size: size}]
				if string(readFile(t, c.Out, got[size])) != tree[name] {
					t.Errorf("the %d px %q icon %q does not hold %s's bytes", size, p, got[size], name)
				}
				if !hashedName(path.Base(name)).MatchString(got[size]) {
					t.Errorf("the %d px %q icon is at %q", size, p, got[size])
				}
				if p != webbundle.PurposeAny && strings.Contains(shell, got[size]) {
					t.Errorf("index.html links the %q icon %s; only the manifest lists it", p, got[size])
				}
			}
		}
		if want := []string{"", "", "maskable", "maskable", "monochrome", "monochrome"}; !slices.Equal(order, want) {
			t.Errorf("the manifest lists icons by purpose %q, want %q", order, want)
		}
	})
	t.Run("AnyAlone", func(t *testing.T) {
		t.Parallel()
		tree := files{"manifest.json": `{"name": "Fixture App"}`}
		names := iconSet(t, tree)
		c := newFixture(t, tree)
		c.Icon, c.IconPNGs, c.Manifest = "icon.svg", names, "manifest.json"
		mustBuild(t, c)
		if _, order := manifestIconsOf(t, c.Out, ""); !slices.Equal(order, []string{"", ""}) {
			t.Errorf("the manifest lists icons by purpose %q with only PurposeAny's PNGs", order)
		}
	})
}

func TestIconPNGsRefused(t *testing.T) {
	t.Parallel()
	with := func(edit func(map[webbundle.IconPNG]int), bases ...map[webbundle.IconPNG]int) map[webbundle.IconPNG]int {
		m := map[webbundle.IconPNG]int{}
		for _, b := range bases {
			maps.Copy(m, b)
		}
		if edit != nil {
			edit(m)
		}
		return m
	}
	mask := func(size int) webbundle.IconPNG {
		return webbundle.IconPNG{Purpose: webbundle.PurposeMaskable, Size: size}
	}
	mono := func(size int) webbundle.IconPNG {
		return webbundle.IconPNG{Purpose: webbundle.PurposeMonochrome, Size: size}
	}
	refusals := []struct {
		sizes map[webbundle.IconPNG]int
		edit  func(c *webbundle.Config)
		name  string
		want  []string
	}{
		{name: "IconAlone", want: []string{"Config.Icon", "icon.svg", "Config.IconPNGs", "PurposeAny", "32, 180, 192 and 512 px"}},
		{name: "IconWithoutAnyPNG", sizes: maskablePNGs, want: []string{"icon.svg", "PurposeAny", "32, 180, 192 and 512 px"}},
		{name: "WrongSize", sizes: with(func(m map[webbundle.IconPNG]int) { m[webbundle.IconPNG{Size: 32}] = 16 }, anyPNGs), want: []string{"icons/any-32.png", "32"}},
		{name: "SizeMissing", sizes: with(func(m map[webbundle.IconPNG]int) { delete(m, webbundle.IconPNG{Size: 180}) }, anyPNGs), want: []string{"180"}},
		{name: "ExtraSize", sizes: with(func(m map[webbundle.IconPNG]int) { m[webbundle.IconPNG{Size: 64}] = 64 }, anyPNGs), want: []string{"64"}},
		{name: "WithoutIcon", sizes: anyPNGs, edit: func(c *webbundle.Config) { c.Icon = "" }, want: []string{"IconPNGs", "Icon"}},
		{name: "IconNotSVG", sizes: anyPNGs, edit: func(c *webbundle.Config) { c.Icon = "icons/any-32.png" }, want: []string{"icons/any-32.png", ".svg"}},
		{name: "IconMissing", sizes: anyPNGs, edit: func(c *webbundle.Config) { c.Icon = "none.svg" }, want: []string{"none.svg"}},
		{name: "MaskableWithoutManifest", sizes: with(nil, anyPNGs, maskablePNGs), edit: func(c *webbundle.Config) { c.Manifest = "" }, want: []string{"maskable", "Manifest"}},
		{name: "MonochromeWithoutManifest", sizes: with(nil, anyPNGs, monochromePNGs), edit: func(c *webbundle.Config) { c.Manifest = "" }, want: []string{"monochrome", "Manifest"}},
		{name: "MaskableTabSize", sizes: with(func(m map[webbundle.IconPNG]int) { m[mask(32)] = 32 }, anyPNGs, maskablePNGs), want: []string{"32", "maskable"}},
		{name: "MaskableSizeMissing", sizes: with(func(m map[webbundle.IconPNG]int) { delete(m, mask(512)) }, anyPNGs, maskablePNGs), want: []string{"512", "maskable"}},
		{name: "MaskableWrongSize", sizes: with(func(m map[webbundle.IconPNG]int) { m[mask(192)] = 180 }, anyPNGs, maskablePNGs), want: []string{"icons/maskable-192.png", "192"}},
		{name: "MonochromeTouchSize", sizes: with(func(m map[webbundle.IconPNG]int) { m[mono(180)] = 180 }, anyPNGs, monochromePNGs), want: []string{"180", "monochrome"}},
		{name: "MonochromeSizeMissing", sizes: with(func(m map[webbundle.IconPNG]int) { delete(m, mono(192)) }, anyPNGs, monochromePNGs), want: []string{"192", "monochrome"}},
		{name: "UnknownPurpose", sizes: with(func(m map[webbundle.IconPNG]int) { m[webbundle.IconPNG{Purpose: "any", Size: 192}] = 192 }, anyPNGs), want: []string{`"any"`}},
	}
	for _, tc := range refusals {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tree := files{"icon.svg": fixtureMark, "manifest.json": `{"name": "Fixture App"}`}
			names := committedPNGs(t, tree, tc.sizes)
			c := newFixture(t, tree)
			c.Icon, c.Manifest = "icon.svg", "manifest.json"
			if len(names) > 0 {
				c.IconPNGs = names
			}
			if tc.edit != nil {
				tc.edit(&c)
			}
			buildRefused(t, c, tc.want...)
			outMissing(t, c.Out)
		})
	}
	// An interrupted export leaves a header DecodeConfig reads and pixel data
	// cut short.
	t.Run("Truncated", func(t *testing.T) {
		t.Parallel()
		tree := files{}
		names := iconSet(t, tree)
		name := names[webbundle.IconPNG{Size: 512}]
		tree[name] = tree[name][:len(tree[name])/2]
		c := newFixture(t, tree)
		c.Icon, c.IconPNGs = "icon.svg", names
		buildRefused(t, c, name, "does not decode")
		outMissing(t, c.Out)
	})
	t.Run("NotPNG", func(t *testing.T) {
		t.Parallel()
		tree := files{}
		names := iconSet(t, tree)
		tree[names[webbundle.IconPNG{Size: 180}]] = "not a png"
		c := newFixture(t, tree)
		c.Icon, c.IconPNGs = "icon.svg", names
		buildRefused(t, c, names[webbundle.IconPNG{Size: 180}])
		outMissing(t, c.Out)
	})
}

// A committed file's name may hold a character a URL reads otherwise: '#'
// starts a fragment and '%' an escape. Each emitted URL, parsed as a
// browser parses it, requests the file written.
func TestIconURLsEscapeTheFileName(t *testing.T) {
	t.Parallel()
	tree := files{
		"brand/mark#1.svg":    fixtureMark,
		"icons/short#cut.png": solidPNG(t, 96, 0x10),
		"manifest.json":       `{"name": "Fixture App", "shortcuts": [{"name": "Library", "url": "/library", "icons": [{"src": "icons/short%23cut.png", "sizes": "96x96"}]}]}`,
	}
	names := map[webbundle.IconPNG]string{}
	for k, size := range anyPNGs {
		names[k] = "icons/mark#dark 100%-" + strconv.Itoa(size) + ".png"
		tree[names[k]] = solidPNG(t, size, purposeFill[k.Purpose])
	}
	c := newFixture(t, tree)
	c.Icon, c.IconPNGs, c.Manifest = "brand/mark#1.svg", names, "manifest.json"
	mustBuild(t, c)
	b := readBundle(t, c.Out)

	head, _, _ := strings.Cut(string(readFile(t, c.Out, "index.html")), "</head>")
	var urls []string
	for _, tag := range linkTag.FindAllString(head, -1) {
		if rel := attr(tag, "rel"); rel == "icon" || rel == "apple-touch-icon" || rel == "manifest" {
			urls = append(urls, attr(tag, "href"))
		}
	}
	manifests := listed(b, regexp.MustCompile(`^assets/[^/]+\.webmanifest$`))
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
	if len(urls) != 7 {
		t.Fatalf("the shell and manifest name %d icon URLs %q, want 7", len(urls), urls)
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
