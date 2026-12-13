package webbundle_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/webbundle"
	"golang.org/x/net/html"
)

// FuzzBuildRewritesTheElementsHTMLParseBuilds holds a built shell to the
// shell html.Parse reads: its HTML script, link and meta elements are the
// source's, in order and with the same attributes, each logical path
// replaced by its entry's built one, and the head block follows <meta
// charset> once. A shell CheckShell passes whose only elements naming a .js
// or .css file are the fixture's own three, and which carries no head-block
// element, must build.
func FuzzBuildRewritesTheElementsHTMLParseBuilds(f *testing.F) {
	for _, s := range []string{
		"", "<svg></p>", "<svg></br>", "<math></p>", "<svg><p>", "<math><mi>", "<svg><title>", "<svg><desc></svg>",
		"<!-->", "<!--->", "<!-- <script>go()</script> -->", "<noscript><p>x</p></noscript>", "<textarea><b></textarea>",
		"<table><tr><td>", "<table>", "<select><option>", "<template>", "</template>", "<frameset>", "<iframe></iframe>",
		"<math><annotation-xml encoding=\"text/html\">", "<svg><foreignObject><p>", "<![CDATA[ ]]>", "<font color=\"x\">",
		`<svg></p><link rel="stylesheet" href="/app.css">`, `<table><link rel="stylesheet" href="/theme.css"></table>`,
		`<math></p><script type="module" src="/app.js"></script>`, `<a><table><a>`, "<plaintext>", "<table><plaintext>",
		`<meta name="description" content="x">`, `<svg><meta name="theme-color"></svg>`, `<meta name="Viewport">`,
		`<noscript><meta name="theme-color"></noscript>`, `<table><template><meta name="description"></template><plaintext>`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, body string) {
		shell := strings.Replace(fixtureShell, "<body>", "<body>"+body, 1)
		src := htmlRefs(t, shell)
		c := newFixture(t, files{"index.html": shell})
		_, err := webbundle.Build(c)
		if err != nil {
			if httpserver.CheckShell([]byte(shell)) == nil && onlyFixtureRefs(t, src) && !slices.ContainsFunc(src, headBlockElement) && readsBack(t, shell) {
				t.Fatalf("Build refused a shell whose only references are the fixture's: %v\n%s", err, shell)
			}
			return
		}
		b := readBundle(t, c.Out)
		built := map[string]string{}
		for _, e := range b.Entries {
			ext := ".js"
			if e.Kind == httpserver.BundleKind(webbundle.Style) {
				ext = ".css"
			}
			built["/"+e.Name+ext] = "/" + e.Path
		}
		want := make([]string, len(src))
		for i, ref := range src {
			want[i] = ref.renamed(built)
		}
		refs := htmlRefs(t, string(readFile(t, c.Out, "index.html")))
		at := slices.IndexFunc(refs, func(r htmlRef) bool {
			return r.Data == "meta" && slices.ContainsFunc(r.Attr, func(a html.Attribute) bool { return a.Key == "charset" })
		}) + 1
		if at == 0 || len(refs) < at+len(fuzzHeadBlock) {
			t.Fatalf("the built shell elements %q hold no <meta charset> followed by the head block\nfrom\n%s", refs, shell)
		}
		block := make([]string, len(fuzzHeadBlock))
		for i, r := range refs[at : at+len(fuzzHeadBlock)] {
			block[i] = r.withoutHref()
		}
		if !slices.Equal(block, fuzzHeadBlock) {
			t.Fatalf("the elements after <meta charset>, hrefs aside,\n%q\nwant the head block\n%q\nfrom\n%s", block, fuzzHeadBlock, shell)
		}
		rest := slices.Concat(refs[:at], refs[at+len(fuzzHeadBlock):])
		if i := slices.IndexFunc(rest, headBlockElement); i >= 0 {
			t.Fatalf("the built shell holds %s outside the head block\nfrom\n%s", rest[i], shell)
		}
		got := make([]string, len(rest))
		for i, r := range rest {
			got[i] = r.String()
		}
		if !slices.Equal(got, want) {
			t.Fatalf("built shell elements, the head block aside,\n%q\nwant\n%q\nfrom\n%s", got, want, shell)
		}
	})
}

// fuzzHeadBlock is the head block of docs/icons.md for the fixture's
// colours, each element without its href, whose file names carry hashes.
var fuzzHeadBlock = []string{
	`<meta name="viewport" content="width=device-width, initial-scale=1, viewport-fit=cover">`,
	`<meta name="theme-color" media="(prefers-color-scheme: light)" content="` + fixtureLightShell + `">`,
	`<meta name="theme-color" media="(prefers-color-scheme: dark)" content="` + fixtureDarkShell + `">`,
	`<meta name="apple-mobile-web-app-status-bar-style" content="default">`,
	`<link rel="icon" type="image/svg+xml">`,
	`<link rel="icon" sizes="32x32" type="image/png">`,
	`<link rel="apple-touch-icon" sizes="180x180">`,
	`<link rel="manifest">`,
}

// htmlRef is an HTML script, link or meta element html.Parse builds.
type htmlRef html.Token

func (r htmlRef) String() string { return html.Token(r).String() }

func (r htmlRef) withoutHref() string {
	r.Attr = slices.DeleteFunc(slices.Clone(r.Attr), func(a html.Attribute) bool { return a.Key == "href" })
	return r.String()
}

// renamed returns r's tag with each src or href value built names replaced.
func (r htmlRef) renamed(built map[string]string) string {
	r.Attr = slices.Clone(r.Attr)
	for i, a := range r.Attr {
		if p, ok := built[a.Val]; ok && (a.Key == "src" && r.Data == "script" || a.Key == "href" && r.Data == "link") {
			r.Attr[i].Val = p
		}
	}
	return r.String()
}

func htmlRefs(t *testing.T, shell string) []htmlRef {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(shell))
	if err != nil {
		t.Fatal(err)
	}
	var refs []htmlRef
	for n := range doc.Descendants() {
		if n.Type == html.ElementNode && n.Namespace == "" && (n.Data == "script" || n.Data == "link" || n.Data == "meta") {
			refs = append(refs, htmlRef{Type: html.StartTagToken, Data: n.Data, Attr: n.Attr})
		}
	}
	return refs
}

// headBlockElement reports whether r is a link whose rel holds a relation
// Build writes or a meta whose name Build writes, compared as HTML compares
// keywords.
func headBlockElement(r htmlRef) bool {
	for _, a := range r.Attr {
		switch {
		case r.Data == "link" && a.Key == "rel":
			for rel := range strings.FieldsSeq(strings.ToLower(a.Val)) {
				if slices.Contains([]string{"icon", "apple-touch-icon", "apple-touch-icon-precomposed", "manifest"}, rel) {
					return true
				}
			}
		case r.Data == "meta" && a.Key == "name":
			if slices.Contains([]string{"viewport", "theme-color", "apple-mobile-web-app-status-bar-style"}, strings.ToLower(a.Val)) {
				return true
			}
		}
	}
	return false
}

// readsBack reports whether html.Render writes shell so that it parses to
// the same script, link and meta elements and passes CheckShell.
func readsBack(t *testing.T, shell string) bool {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(shell))
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := html.Render(&out, doc); err != nil {
		return false
	}
	return httpserver.CheckShell([]byte(out.String())) == nil &&
		slices.EqualFunc(htmlRefs(t, shell), htmlRefs(t, out.String()), func(a, b htmlRef) bool { return a.String() == b.String() })
}

// onlyFixtureRefs reports whether the elements naming a .js or .css file
// are fixtureShell's three, once each.
func onlyFixtureRefs(t *testing.T, refs []htmlRef) bool {
	t.Helper()
	var named []string
	for _, r := range refs {
		if slices.ContainsFunc(r.Attr, func(a html.Attribute) bool {
			return strings.Contains(a.Val, ".js") || strings.Contains(a.Val, ".css")
		}) {
			named = append(named, r.String())
		}
	}
	var fixture []string
	for _, r := range htmlRefs(t, fixtureShell) {
		fixture = append(fixture, r.String())
	}
	slices.Sort(named)
	slices.Sort(fixture)
	return slices.Equal(named, fixture)
}
