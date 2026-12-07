package webbundle_test

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/webbundle"
)

// The families cplieger/ci configs/collect-licenses.sh copies for a Go module
// (copy_files): a regular file at the package root whose upper-cased name
// starts with LICENSE, LICENCE, COPYING or NOTICE, source extensions left out.
func TestNoticesFollowCollectLicensesFamilies(t *testing.T) {
	t.Parallel()
	t.Run("Families", func(t *testing.T) {
		t.Parallel()
		const pkg = "node_modules/@cplieger/fixture-a/"
		c := newFixture(t, files{
			pkg + "NOTICE":                               "fixture-a notice\n",
			pkg + "license.js":                           "export const license = \"MIT\";\n",
			pkg + "README.md":                            "# fixture-a\n",
			pkg + "copying":                              "fixture-a copying\n",
			pkg + "Licence.txt":                          "fixture-a licence text\n",
			pkg + "LICENSE.ts":                           "export {};\n",
			pkg + "licenses.d.ts":                        "export {};\n",
			pkg + "LICENSE-OFL-1.1":                      "fixture-a font licence\n",
			pkg + "COPYING.LESSER":                       "fixture-a lesser copying\n",
			pkg + "third_party_notices.txt":              "fixture-a third-party notices\n",
			pkg + "NOTICE.css":                           ".notice {}\n",
			pkg + "license.json":                         "{}\n",
			pkg + "LICENSE.js.map":                       "{}\n",
			pkg + "NOTICE.map":                           "{}\n",
			pkg + "LICENSES/extra":                       "nested\n",
			pkg + "lib/LICENSE":                          "nested\n",
			"node_modules/@cplieger/unused/package.json": `{"name": "@cplieger/unused", "version": "9.9.9"}`,
			"node_modules/@cplieger/unused/LICENSE":      "unused licence\n",
		})
		r := mustBuild(t, c)
		tree := readTree(t, c.Out)

		var copied []string
		for name := range tree {
			if rest, ok := strings.CutPrefix(name, "licenses/"); ok && rest != "index.txt" {
				copied = append(copied, rest)
			}
		}
		slices.Sort(copied)
		notices := []string{"COPYING.LESSER", "LICENSE-OFL-1.1", "LICENSE.md", "Licence.txt", "NOTICE", "copying", "third_party_notices.txt"}
		var want []string
		for _, n := range notices {
			want = append(want, "@cplieger/fixture-a@1.2.3/"+n)
		}
		if !slices.Equal(copied, want) {
			t.Errorf("licenses/ holds %q, want %q", copied, want)
		}
		for _, n := range notices {
			if src := readFile(t, c.Src, pkg+n); string(tree["licenses/@cplieger/fixture-a@1.2.3/"+n]) != string(src) {
				t.Errorf("licenses/@cplieger/fixture-a@1.2.3/%s does not hold the package file's bytes", n)
			}
		}
		if got, want := string(tree["licenses/index.txt"]), "@cplieger/fixture-a 1.2.3\n"; got != want {
			t.Errorf("licenses/index.txt = %q, want %q", got, want)
		}
		if want := []string{"@cplieger/fixture-a"}; !slices.Equal(r.Notices, want) {
			t.Errorf("Result.Notices = %q, want %q", r.Notices, want)
		}
		b := readBundle(t, c.Out)
		for _, name := range append(slices.Clone(want), "index.txt") {
			if _, ok := b.Files["licenses/"+name]; !ok {
				t.Errorf("%s does not list licenses/%s; it lists %q", httpserver.BundlePath, name, slices.Sorted(maps.Keys(b.Files)))
			}
		}
	})
	t.Run("PackageOfAStylesheet", func(t *testing.T) {
		t.Parallel()
		const font = "node_modules/@cplieger/fixture-font/"
		c := newFixture(t, files{
			"src/app.css":          "@import \"@cplieger/fixture-font/css/font.css\";\n",
			font + "package.json":  `{"name": "@cplieger/fixture-font", "version": "4.0.0"}`,
			font + "css/font.css":  "@font-face { font-family: F; src: url(\"../fonts/f.woff2\"); }\n",
			font + "fonts/f.woff2": "wOF2 fixture font bytes",
			font + "LICENSE":       "fixture-font licence\n",
		})
		r := mustBuild(t, c)
		if got := string(readFile(t, c.Out, "licenses/@cplieger/fixture-font@4.0.0/LICENSE")); got != "fixture-font licence\n" {
			t.Errorf("licenses/@cplieger/fixture-font@4.0.0/LICENSE = %q, want the package's licence", got)
		}
		if !slices.Contains(r.Notices, "@cplieger/fixture-font") {
			t.Errorf("Result.Notices = %q, want @cplieger/fixture-font among them", r.Notices)
		}
	})
	t.Run("BesideTheBundledFiles", func(t *testing.T) {
		t.Parallel()
		const ui = "node_modules/@cplieger/fixture-ui/"
		c := newFixture(t, files{
			"src/app.ts":                         "import { notice } from \"@cplieger/fixture-ui/src/feedback/notice/notice.js\";\nnotice();\n",
			"src/app.css":                        "@import \"@cplieger/fixture-ui/css/system.css\";\n",
			ui + "package.json":                  `{"name": "@cplieger/fixture-ui", "version": "1.3.0", "type": "module"}`,
			ui + "LICENSE":                       "ui licence\n",
			ui + "THIRD_PARTY_NOTICES.md":        "ui third-party notices\n",
			ui + "css/system.css":                "@font-face { font-family: F; src: url(\"../fonts/f.woff2\"); }\n.mark { background: url(\"../icons/svg/check.svg\"); }\n",
			ui + "fonts/f.woff2":                 "wOF2 fixture font bytes",
			ui + "fonts/LICENSE-fixture-font":    "font licence\n",
			ui + "fonts/notice.css":              ".notice {}\n",
			ui + "icons/LICENSE-glyphs":          "glyph licence\n",
			ui + "icons/svg/notice.svg":          fixtureMark,
			ui + "icons/svg/check.svg":           fixtureMark,
			ui + "src/feedback/notice/notice.js": "export function notice() { console.log(\"notice\"); }\n",
			ui + "src/feedback/notice/NOTICE.ts": "export {};\n",
			ui + "templates/LICENSE-unused":      "covers no bundled file\n",
		})
		mustBuild(t, c)
		tree := readTree(t, c.Out)
		const dir = "licenses/@cplieger/fixture-ui@1.3.0/"
		want := map[string]string{
			"LICENSE":                    "ui licence\n",
			"THIRD_PARTY_NOTICES.md":     "ui third-party notices\n",
			"fonts/LICENSE-fixture-font": "font licence\n",
			"icons/LICENSE-glyphs":       "glyph licence\n",
		}
		var got []string
		for name := range tree {
			if rest, ok := strings.CutPrefix(name, dir); ok {
				got = append(got, rest)
			}
		}
		slices.Sort(got)
		if keys := slices.Sorted(maps.Keys(want)); !slices.Equal(got, keys) {
			t.Errorf("%s holds %q, want %q", dir, got, keys)
		}
		for name, body := range want {
			if string(tree[dir+name]) != body {
				t.Errorf("%s%s = %q, want %q", dir, name, tree[dir+name], body)
			}
			if _, ok := readBundle(t, c.Out).Files[dir+name]; !ok {
				t.Errorf("%s does not list %s%s", httpserver.BundlePath, dir, name)
			}
		}
	})
	t.Run("RootWithNone", func(t *testing.T) {
		t.Parallel()
		const ui = "node_modules/@cplieger/fixture-ui/"
		c := newFixture(t, files{
			"src/app.css":                     "@import \"@cplieger/fixture-ui/css/system.css\";\n",
			ui + "package.json":               `{"name": "@cplieger/fixture-ui", "version": "1.3.0"}`,
			ui + "css/system.css":             "@font-face { font-family: F; src: url(\"../fonts/f.woff2\"); }\n",
			ui + "fonts/f.woff2":              "wOF2 fixture font bytes",
			ui + "fonts/LICENSE-fixture-font": "font licence\n",
		})
		buildRefused(t, c, "@cplieger/fixture-ui", "root")
	})
	t.Run("PackageWithNone", func(t *testing.T) {
		t.Parallel()
		c := newFixture(t, files{
			"src/app.ts": "import { greet } from \"@cplieger/fixture-a\";\nimport { quiet } from \"@cplieger/fixture-b\";\ngreet(quiet());\n",
			"node_modules/@cplieger/fixture-b/package.json": `{"name": "@cplieger/fixture-b", "version": "0.1.0", "type": "module", "main": "index.js"}`,
			"node_modules/@cplieger/fixture-b/index.js":     "export function quiet() { return \"shh\"; }\n",
			"node_modules/@cplieger/fixture-b/README.md":    "# fixture-b\n",
			"node_modules/@cplieger/fixture-b/license.js":   "export const license = \"MIT\";\n",
		})
		buildRefused(t, c, "@cplieger/fixture-b")
	})
}

// fixtureNested is a second package bundling its own copy of fixture-a at
// 2.0.0, nested under it as npm installs a version conflict.
func fixtureNested(nestedLicense string) files {
	const c, nested = "node_modules/@cplieger/fixture-c/", "node_modules/@cplieger/fixture-c/node_modules/@cplieger/fixture-a/"
	return files{
		"src/app.ts":            "import { greet } from \"@cplieger/fixture-a\";\nimport { hail } from \"@cplieger/fixture-c\";\ngreet(hail());\n",
		c + "package.json":      `{"name": "@cplieger/fixture-c", "version": "0.3.0", "type": "module", "main": "index.js"}`,
		c + "index.js":          "import { greet } from \"@cplieger/fixture-a\";\nexport function hail() { greet(\"c\"); return \"c\"; }\n",
		c + "COPYING":           "fixture-c copying\n",
		nested + "package.json": `{"name": "@cplieger/fixture-a", "version": "2.0.0", "type": "module", "main": "index.js"}`,
		nested + "index.js":     "export function greet(to) { console.info(\"hello v2\", to); }\n",
		nested + "LICENSE.md":   nestedLicense,
	}
}

func TestNoticesOfEveryBundledVersion(t *testing.T) {
	t.Parallel()
	c := newFixture(t, fixtureNested("fixture-a v2 licence\n"))
	r := mustBuild(t, c)
	tree := readTree(t, c.Out)
	want := "@cplieger/fixture-a 1.2.3\n@cplieger/fixture-a 2.0.0\n@cplieger/fixture-c 0.3.0\n"
	if got := string(tree["licenses/index.txt"]); got != want {
		t.Errorf("licenses/index.txt = %q, want %q", got, want)
	}
	for name, body := range map[string]string{
		"@cplieger/fixture-a@1.2.3/LICENSE.md": "fixture-a licence\n",
		"@cplieger/fixture-a@2.0.0/LICENSE.md": "fixture-a v2 licence\n",
		"@cplieger/fixture-c@0.3.0/COPYING":    "fixture-c copying\n",
	} {
		if got := string(tree["licenses/"+name]); got != body {
			t.Errorf("licenses/%s = %q, want %q", name, got, body)
		}
	}
	if want := []string{"@cplieger/fixture-a", "@cplieger/fixture-c"}; !slices.Equal(r.Notices, want) {
		t.Errorf("Result.Notices = %q, want %q", r.Notices, want)
	}
}

// A pnpm install links each package from node_modules/.pnpm, once per set of
// peers; the notices are filed under the package's own name, not the store
// path, and one version is one index line.
func TestNoticesOfAStorePackage(t *testing.T) {
	t.Parallel()
	const store = "node_modules/.pnpm/@cplieger+fixture-a@1.2.3/node_modules/@cplieger/fixture-a/"
	const peers = "node_modules/.pnpm/@cplieger+fixture-a@1.2.3_peer@1.0.0/node_modules/@cplieger/fixture-a/"
	c := newFixture(t, files{
		"src/app.ts":           "import { greet } from \"./store\";\nimport { greet as hail } from \"./peers\";\ngreet(\"x\");\nhail(\"y\");\n",
		"src/store.ts":         "export { greet } from \"../" + store + "index.js\";\n",
		"src/peers.ts":         "export { greet } from \"../" + peers + "index.js\";\n",
		store + "package.json": `{"name": "@cplieger/fixture-a", "version": "1.2.3", "type": "module", "main": "index.js"}`,
		store + "index.js":     "export function greet(to) { console.log(\"store\", to); }\n",
		store + "NOTICE.txt":   "store notice\n",
		peers + "package.json": `{"name": "@cplieger/fixture-a", "version": "1.2.3", "type": "module", "main": "index.js"}`,
		peers + "index.js":     "export function greet(to) { console.info(\"peers\", to); }\n",
		peers + "NOTICE.txt":   "store notice\n",
	})
	mustBuild(t, c)
	tree := readTree(t, c.Out)
	if got := string(tree["licenses/@cplieger/fixture-a@1.2.3/NOTICE.txt"]); got != "store notice\n" {
		t.Errorf("licenses/@cplieger/fixture-a@1.2.3/NOTICE.txt = %q, want the store package's notice", got)
	}
	if got, want := string(tree["licenses/index.txt"]), "@cplieger/fixture-a 1.2.3\n"; got != want {
		t.Errorf("licenses/index.txt = %q, want %q", got, want)
	}
}

func TestNoticesRefuseAVersionNamingNoDirectory(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ field, want string }{
		"Missing":  {``, "has no version"},
		"Empty":    {`"version": "", `, "has no version"},
		"Slash":    {`"version": "1.0.0/../x", `, "not a semver version"},
		"Space":    {`"version": "1.0.0 2", `, "not a semver version"},
		"NotDigit": {`"version": "latest", `, "not a semver version"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newFixture(t, files{
				"node_modules/@cplieger/fixture-a/package.json": `{"name": "@cplieger/fixture-a", ` + tc.field + `"type": "module", "main": "index.js"}`,
			})
			buildRefused(t, c, "@cplieger/fixture-a", tc.want)
		})
	}
}

// pnpm keeps one version once per set of peers; a patched copy whose notice
// differs from its twin cannot share the version's directory.
func TestNoticesRefuseTwoCopiesOfOneVersionThatDiffer(t *testing.T) {
	t.Parallel()
	const store = "node_modules/.pnpm/@cplieger+fixture-a@1.2.3/node_modules/@cplieger/fixture-a/"
	const peers = "node_modules/.pnpm/@cplieger+fixture-a@1.2.3_peer@1.0.0/node_modules/@cplieger/fixture-a/"
	c := newFixture(t, files{
		"src/app.ts":           "import { greet } from \"../" + store + "index.js\";\nimport { greet as hail } from \"../" + peers + "index.js\";\ngreet(\"x\");\nhail(\"y\");\n",
		store + "package.json": `{"name": "@cplieger/fixture-a", "version": "1.2.3", "type": "module", "main": "index.js"}`,
		store + "index.js":     "export function greet(to) { console.log(\"store\", to); }\n",
		store + "LICENSE":      "store licence\n",
		peers + "package.json": `{"name": "@cplieger/fixture-a", "version": "1.2.3", "type": "module", "main": "index.js"}`,
		peers + "index.js":     "export function greet(to) { console.info(\"peers\", to); }\n",
		peers + "LICENSE":      "patched licence\n",
	})
	buildRefused(t, c, "@cplieger/fixture-a@1.2.3", "LICENSE")
}

// A build with no npm package writes no licenses/ tree.
func TestNoticesNoneBundled(t *testing.T) {
	t.Parallel()
	c := newFixture(t, files{
		"src/app.ts": "import { PAGES } from \"../pages.gen\";\nconsole.log(PAGES.library);\n",
	})
	r := mustBuild(t, c)
	for name := range readTree(t, c.Out) {
		if strings.HasPrefix(name, "licenses/") {
			t.Errorf("the build wrote %s with no package bundled", name)
		}
	}
	if len(r.Notices) != 0 {
		t.Errorf("Result.Notices = %q, want none", r.Notices)
	}
}

// A file under Src outside node_modules ships with the notice files in its
// folder and each folder above it up to Src, at their paths under Src; only
// a font must have one, since a font licence such as the OFL travels with
// every copy.
func TestNoticesOfFilesUnderSrc(t *testing.T) {
	t.Parallel()
	const fontCSS = "@font-face { font-family: Mark; src: url(\"../fonts/Mark.woff2\"); }\n"
	const font = "wOF2 fixture font bytes"
	t.Run("FontWithItsNotice", func(t *testing.T) {
		t.Parallel()
		c := newFixture(t, files{
			"src/app.css":             fontCSS,
			"fonts/Mark.woff2":        font,
			"fonts/LICENSE-monaspace": "monaspace licence\n",
			"other/LICENSE":           "covers no bundled file\n",
		})
		r := mustBuild(t, c)
		tree := readTree(t, c.Out)
		if got := string(tree["licenses/fonts/LICENSE-monaspace"]); got != "monaspace licence\n" {
			t.Errorf("licenses/fonts/LICENSE-monaspace = %q, want the font's notice", got)
		}
		if _, ok := tree["licenses/other/LICENSE"]; ok {
			t.Error("the build copied other/LICENSE, which no bundled file lies under")
		}
		if got, want := string(tree["licenses/index.txt"]), "./fonts/LICENSE-monaspace\n@cplieger/fixture-a 1.2.3\n"; got != want {
			t.Errorf("licenses/index.txt = %q, want %q", got, want)
		}
		if _, ok := readBundle(t, c.Out).Files["licenses/fonts/LICENSE-monaspace"]; !ok {
			t.Errorf("%s does not list licenses/fonts/LICENSE-monaspace", httpserver.BundlePath)
		}
		if want := []string{"@cplieger/fixture-a"}; !slices.Equal(r.Notices, want) {
			t.Errorf("Result.Notices = %q, want %q", r.Notices, want)
		}
	})
	t.Run("FontCoveredFromAParentFolder", func(t *testing.T) {
		t.Parallel()
		c := newFixture(t, files{
			"src/app.css":                  "@font-face { font-family: Mark; src: url(\"../vendor/mark/fonts/Mark.woff2\"); }\n",
			"vendor/mark/fonts/Mark.woff2": font,
			"vendor/COPYING":               "vendor copying\n",
		})
		mustBuild(t, c)
		if got := string(readFile(t, c.Out, "licenses/vendor/COPYING")); got != "vendor copying\n" {
			t.Errorf("licenses/vendor/COPYING = %q, want the vendor folder's notice", got)
		}
	})
	t.Run("FontWithNone", func(t *testing.T) {
		t.Parallel()
		c := newFixture(t, files{"src/app.css": fontCSS, "fonts/Mark.woff2": font})
		buildRefused(t, c, "fonts/Mark.woff2", "has no LICENSE")
	})
	t.Run("EmptyFontWithNone", func(t *testing.T) {
		t.Parallel()
		c := newFixture(t, files{"src/app.css": fontCSS, "fonts/Mark.woff2": ""})
		buildRefused(t, c, "fonts/Mark.woff2", "has no LICENSE")
	})
	t.Run("FontWithANoticeOffItsPath", func(t *testing.T) {
		t.Parallel()
		c := newFixture(t, files{"src/app.css": fontCSS, "fonts/Mark.woff2": font, "src/LICENSE": "covers src only\n"})
		buildRefused(t, c, "fonts/Mark.woff2", "has no LICENSE")
	})
	t.Run("ScriptAndSrcRoot", func(t *testing.T) {
		t.Parallel()
		c := newFixture(t, files{
			"src/app.ts":         "import { mark } from \"./vendor/mark.js\";\nmark();\n",
			"src/vendor/mark.js": "export function mark() { console.log(\"mark\"); }\n",
			"src/vendor/NOTICE":  "mark notice\n",
			"LICENSE":            "app licence\n",
		})
		mustBuild(t, c)
		tree := readTree(t, c.Out)
		for name, body := range map[string]string{"licenses/src/vendor/NOTICE": "mark notice\n", "licenses/LICENSE": "app licence\n"} {
			if got := string(tree[name]); got != body {
				t.Errorf("%s = %q, want %q", name, got, body)
			}
		}
		if got, want := string(tree["licenses/index.txt"]), "./LICENSE\n./src/vendor/NOTICE\n"; got != want {
			t.Errorf("licenses/index.txt = %q, want %q", got, want)
		}
	})
	t.Run("ScriptWithNone", func(t *testing.T) {
		t.Parallel()
		c := newFixture(t, files{
			"src/app.ts":         "import { mark } from \"./vendor/mark.js\";\nmark();\n",
			"src/vendor/mark.js": "export function mark() { console.log(\"mark\"); }\n",
		})
		mustBuild(t, c)
		for name := range readTree(t, c.Out) {
			if strings.HasPrefix(name, "licenses/") {
				t.Errorf("the build wrote %s with no notice under Src and no package bundled", name)
			}
		}
	})
	t.Run("IconFolder", func(t *testing.T) {
		t.Parallel()
		tree := files{"brand/icon.svg": fixtureMark, "brand/LICENSE": "brand licence\n", "icons/NOTICE": "icons notice\n"}
		names := committedPNGs(t, tree, anyPNGs)
		c := newFixture(t, tree)
		c.Icon, c.IconPNGs = "brand/icon.svg", names
		mustBuild(t, c)
		for name, want := range map[string]string{"licenses/brand/LICENSE": "brand licence\n", "licenses/icons/NOTICE": "icons notice\n"} {
			if got := string(readFile(t, c.Out, name)); got != want {
				t.Errorf("%s = %q, want the notice beside the icon's files", name, got)
			}
		}
	})
	t.Run("FolderNamedLikeAPackageVersion", func(t *testing.T) {
		t.Parallel()
		const dir = "@cplieger/fixture-a@1.2.3/"
		c := newFixture(t, files{
			"src/app.ts":       "import { greet } from \"@cplieger/fixture-a\";\nimport { mark } from \"../" + dir + "mark.js\";\ngreet(mark());\n",
			dir + "mark.js":    "export function mark() { return \"mark\"; }\n",
			dir + "LICENSE.md": "not fixture-a's licence\n",
		})
		buildRefused(t, c, "licenses/@cplieger/fixture-a@1.2.3/LICENSE.md")
	})
}

// cplieger/ci configs/collect-licenses.sh copies no .go file: a LICENSE.go
// is code, and under licenses/ it would make the next build refuse Out.
func TestNoticesLeaveOutGoFiles(t *testing.T) {
	t.Parallel()
	const pkg = "node_modules/@cplieger/fixture-a/"
	t.Run("BesideALicence", func(t *testing.T) {
		t.Parallel()
		c := newFixture(t, files{pkg + "LICENSE.go": "package license\n"})
		mustBuild(t, c)
		mustBuild(t, c)
		tree := readTree(t, c.Out)
		if _, ok := tree["licenses/@cplieger/fixture-a@1.2.3/LICENSE.go"]; ok {
			t.Error("licenses/ holds the package's LICENSE.go")
		}
		if _, ok := tree["licenses/@cplieger/fixture-a@1.2.3/LICENSE.md"]; !ok {
			t.Errorf("licenses/ lacks the package's LICENSE.md: %q", slices.Sorted(maps.Keys(tree)))
		}
	})
	t.Run("Alone", func(t *testing.T) {
		t.Parallel()
		c := newFixture(t, files{pkg + "LICENSE.go": "package license\n"})
		if err := os.Remove(filepath.Join(c.Src, pkg+"LICENSE.md")); err != nil {
			t.Fatal(err)
		}
		buildRefused(t, c, "@cplieger/fixture-a", "ships no LICENSE")
	})
}

// A package whose only bundled file is an image the manifest names, its
// code never imported, ships that file and so its notice, as a package
// does.
func TestNoticesOfAnImageOnlyPackage(t *testing.T) {
	t.Parallel()
	const pkg = "node_modules/@cplieger/fixture-img/"
	build := func(t *testing.T, licence bool) webbundle.Config {
		t.Helper()
		tree := files{
			"manifest.json":      `{"name": "Fixture App", "shortcuts": [{"name": "Library", "url": "/library", "icons": [{"src": "` + pkg + `mark.png", "sizes": "96x96"}]}]}`,
			pkg + "package.json": `{"name": "@cplieger/fixture-img", "version": "2.0.0"}`,
			pkg + "mark.png":     solidPNG(t, 96, 0x10),
		}
		if licence {
			tree[pkg+"LICENSE"] = "fixture-img licence\n"
		}
		names := iconSet(t, tree)
		c := newFixture(t, tree)
		c.Icon, c.IconPNGs, c.Manifest = "icon.svg", names, "manifest.json"
		return c
	}
	t.Run("WithItsLicence", func(t *testing.T) {
		t.Parallel()
		c := build(t, true)
		r := mustBuild(t, c)
		tree := readTree(t, c.Out)
		if got := string(tree["licenses/@cplieger/fixture-img@2.0.0/LICENSE"]); got != "fixture-img licence\n" {
			t.Errorf("licenses/@cplieger/fixture-img@2.0.0/LICENSE = %q; licenses/ holds %q", got, slices.Sorted(maps.Keys(tree)))
		}
		for name := range tree {
			if strings.HasPrefix(name, "licenses/node_modules/") {
				t.Errorf("the package's notice is at %s, as a file under Src", name)
			}
		}
		if got, want := string(tree["licenses/index.txt"]), "@cplieger/fixture-a 1.2.3\n@cplieger/fixture-img 2.0.0\n"; got != want {
			t.Errorf("licenses/index.txt = %q, want %q", got, want)
		}
		if want := []string{"@cplieger/fixture-a", "@cplieger/fixture-img"}; !slices.Equal(r.Notices, want) {
			t.Errorf("Result.Notices = %q, want %q", r.Notices, want)
		}
	})
	t.Run("WithNone", func(t *testing.T) {
		t.Parallel()
		buildRefused(t, build(t, false), "@cplieger/fixture-img", "ships no LICENSE")
	})
}
