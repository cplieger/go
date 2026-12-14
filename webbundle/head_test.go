package webbundle_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/webbundle"
	"golang.org/x/net/html"
)

// headTags returns the start tags of the element children of the head
// html.Parse builds from shell, in order.
func headTags(t testing.TB, shell string) []string {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(shell))
	if err != nil {
		t.Fatal(err)
	}
	var tags []string
	for n := range doc.Descendants() {
		if n.Type != html.ElementNode || n.Data != "head" {
			continue
		}
		for c := range n.ChildNodes() {
			if c.Type == html.ElementNode {
				tags = append(tags, html.Token{Type: html.StartTagToken, Data: c.Data, Attr: c.Attr}.String())
			}
		}
		break
	}
	return tags
}

// wantHeadBlock is the head block of docs/icons.md for the fixture's
// colours and the files b lists.
func wantHeadBlock(t testing.TB, b httpserver.Bundle) []string {
	t.Helper()
	one := func(stem, ext string) string {
		got := listed(b, stemmed(stem, ext))
		if len(got) != 1 {
			t.Fatalf("listed %q for %s%s, want one", got, stem, ext)
		}
		return "/" + got[0]
	}
	return []string{
		`<meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover">`,
		`<meta name="theme-color" media="(prefers-color-scheme: light)" content="` + fixtureLightShell + `">`,
		`<meta name="theme-color" media="(prefers-color-scheme: dark)" content="` + fixtureDarkShell + `">`,
		`<meta name="apple-mobile-web-app-status-bar-style" content="default">`,
		`<link rel="icon" href="` + one("icon-any", ".svg") + `" type="image/svg+xml">`,
		`<link rel="icon" href="` + one("icon-any-32", ".png") + `" sizes="32x32" type="image/png">`,
		`<link rel="apple-touch-icon" href="` + one("icon-any-180", ".png") + `" sizes="180x180">`,
		`<link rel="manifest" href="` + one("manifest", ".webmanifest") + `">`,
	}
}

// TestBuildWritesTheHeadBlock pins the head block's elements, values and
// place: right after <meta charset>, else first in the head, and so before
// a blocking prepaint script, which sees only the elements parsed before it.
func TestBuildWritesTheHeadBlock(t *testing.T) {
	t.Parallel()
	const charset = `<meta charset="utf-8">`
	const login = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<title>Sign in</title>
<link rel="stylesheet" href="/app.css">
</head>
<body>
<script type="module" src="/login.js"></script>
</body>
</html>
`
	const headless = `<!doctype html>
<html lang="en">
<body>
<script src="/prepaint.js"></script>
<link rel="stylesheet" href="/app.css">
<script type="module" src="/app.js"></script>
</body>
</html>
`
	own := func(b httpserver.Bundle, tags ...string) []string {
		paths := map[string]string{
			"prepaint": `<script src="/` + entryPath(t, b, "prepaint", webbundle.Classic) + `">`,
			"app.css":  `<link rel="stylesheet" href="/` + entryPath(t, b, "app", webbundle.Style) + `">`,
			"title":    "<title>",
		}
		out := make([]string, len(tags))
		for i, tag := range tags {
			out[i] = paths[tag]
		}
		return out
	}
	t.Run("EveryShellAfterTheCharset", func(t *testing.T) {
		t.Parallel()
		c := newFixture(t, files{"login.html": login, "src/login.ts": "console.log(\"sign in\");\n"})
		c.Shells = []string{"index.html", "login.html"}
		c.Entries = append(c.Entries, webbundle.Entry{Name: "login", Path: "src/login.ts", Kind: webbundle.Module})
		c.Pages = append(c.Pages, webbundle.Page{Name: "login", Pattern: "/login", Shell: "login.html"})
		writePageFiles(t, c)
		mustBuild(t, c)
		b := readBundle(t, c.Out)
		block := wantHeadBlock(t, b)
		for shell, rest := range map[string][]string{
			"index.html": own(b, "title", "prepaint", "app.css"),
			"login.html": own(b, "title", "app.css"),
		} {
			want := slices.Concat([]string{charset}, block, rest)
			if got := headTags(t, string(readFile(t, c.Out, shell))); !slices.Equal(got, want) {
				t.Errorf("%s head elements\n%q\nwant\n%q", shell, got, want)
			}
		}
	})
	t.Run("FirstWithNoCharset", func(t *testing.T) {
		t.Parallel()
		c := newFixture(t, files{"index.html": strings.Replace(fixtureShell, charset+"\n", "", 1)})
		mustBuild(t, c)
		b := readBundle(t, c.Out)
		want := slices.Concat(wantHeadBlock(t, b), own(b, "title", "prepaint", "app.css"))
		if got := headTags(t, string(readFile(t, c.Out, "index.html"))); !slices.Equal(got, want) {
			t.Errorf("head elements\n%q\nwant\n%q", got, want)
		}
	})
	t.Run("FirstInTheParsedHeadWithNoHeadInSource", func(t *testing.T) {
		t.Parallel()
		c := newFixture(t, files{"index.html": headless})
		mustBuild(t, c)
		b := readBundle(t, c.Out)
		if got, want := headTags(t, string(readFile(t, c.Out, "index.html"))), wantHeadBlock(t, b); !slices.Equal(got, want) {
			t.Errorf("head elements\n%q\nwant\n%q", got, want)
		}
	})
}

// Build writes every head-block element itself, so a shell carrying one, in
// any case and anywhere in the document, is refused before Out is cleared,
// naming the element and what Build writes it from.
func TestBuildRefusesShellCarryingTheHeadBlock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, element, key, val, from string }{
		{"Icon", "link", "rel", "icon", "Config.Brand"},
		{"IconUpperCase", "link", "rel", "Icon", "Config.Brand"},
		{"ShortcutIcon", "link", "rel", "shortcut icon", "Config.Brand"},
		{"AppleTouchIcon", "link", "rel", "apple-touch-icon", "Config.Brand"},
		{"AppleTouchIconPrecomposed", "link", "rel", "apple-touch-icon-precomposed", "Config.Brand"},
		{"Manifest", "link", "rel", "manifest", "Config.Manifest"},
		{"ManifestUpperCase", "link", "rel", "MANIFEST", "Config.Manifest"},
		{"Viewport", "meta", "name", "viewport", ""},
		{"ViewportMixedCase", "meta", "name", "Viewport", ""},
		{"ThemeColor", "meta", "name", "theme-color", "Config.ThemeColor"},
		{"ThemeColorUpperCase", "meta", "name", "THEME-COLOR", "Config.ThemeColor"},
		{"StatusBarStyle", "meta", "name", "apple-mobile-web-app-status-bar-style", ""},
		{"StatusBarStyleUpperCase", "meta", "name", "APPLE-MOBILE-WEB-APP-STATUS-BAR-STYLE", ""},
	} {
		from := ""
		if tc.from != "" {
			from = " from " + tc.from
		}
		want := fmt.Sprintf("webbundle: shell index.html carries <%s %s=%q>; Build writes it%s", tc.element, tc.key, tc.val, from)
		for _, at := range []string{"</head>", "</body>"} {
			t.Run(tc.name+strings.Trim(at, "</>"), func(t *testing.T) {
				t.Parallel()
				el := fmt.Sprintf(`<%s %s="%s" content="x" href="/mine">`, tc.element, tc.key, tc.val)
				c := newFixture(t, files{"index.html": strings.Replace(fixtureShell, at, el+"\n"+at, 1)})
				_, err := webbundle.Build(c)
				if err == nil || err.Error() != want {
					t.Errorf("Build error = %v, want %s", err, want)
				}
				outMissing(t, c.Out)
			})
		}
	}
}

// A meta that names none of the head block's is the app's, and builds.
func TestBuildKeepsTheShellsOwnMetas(t *testing.T) {
	t.Parallel()
	const own = `<meta name="description" content="A fixture app">`
	c := newFixture(t, files{"index.html": strings.Replace(fixtureShell, "</head>", own+"\n</head>", 1)})
	mustBuild(t, c)
	if got := parsedElements(t, string(readFile(t, c.Out, "index.html")), "meta", "name", "description"); got != 1 {
		t.Errorf("the built shell holds %d description metas, want the shell's one", got)
	}
}
