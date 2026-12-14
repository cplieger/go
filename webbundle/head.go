package webbundle

import (
	"fmt"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

const (
	metaElement = "meta"
	nameAttr    = "name"
	contentAttr = "content"
	mediaAttr   = "media"
	charsetAttr = "charset"
)

const (
	relIcon      = "icon"
	relTouchIcon = "apple-touch-icon"
	relManifest  = "manifest"
)

const (
	metaViewport       = "viewport"
	metaThemeColor     = "theme-color"
	metaStatusBarStyle = "apple-mobile-web-app-status-bar-style"
)

// viewportContent covers the window: viewport-fit=cover lets the page draw
// under a notch, which ui's frame pads with the safe-area insets.
const viewportContent = "width=device-width, initial-scale=1, viewport-fit=cover"

// headBlock is the elements every shell's head gains, in docs/icons.md's
// order.
func headBlock(theme *ThemeColor, icons *iconSet) []html.Token {
	meta := func(attrs ...html.Attribute) html.Token {
		return html.Token{Type: html.StartTagToken, DataAtom: atom.Meta, Data: metaElement, Attr: attrs}
	}
	link := func(attrs ...html.Attribute) html.Token {
		return html.Token{Type: html.StartTagToken, DataAtom: atom.Link, Data: linkElement, Attr: attrs}
	}
	sizes := func(px int) html.Attribute { return html.Attribute{Key: "sizes", Val: fmt.Sprintf("%[1]dx%[1]d", px)} }
	return []html.Token{
		meta(html.Attribute{Key: nameAttr, Val: metaViewport}, html.Attribute{Key: contentAttr, Val: viewportContent}),
		meta(html.Attribute{Key: nameAttr, Val: metaThemeColor}, html.Attribute{Key: mediaAttr, Val: "(prefers-color-scheme: light)"}, html.Attribute{Key: contentAttr, Val: theme.Light.Shell}),
		meta(html.Attribute{Key: nameAttr, Val: metaThemeColor}, html.Attribute{Key: mediaAttr, Val: "(prefers-color-scheme: dark)"}, html.Attribute{Key: contentAttr, Val: theme.Dark.Shell}),
		meta(html.Attribute{Key: nameAttr, Val: metaStatusBarStyle}, html.Attribute{Key: contentAttr, Val: "default"}),
		link(html.Attribute{Key: relAttr, Val: relIcon}, html.Attribute{Key: hrefAttr, Val: icons.tabSVG}, html.Attribute{Key: typeAttr, Val: "image/svg+xml"}),
		link(html.Attribute{Key: relAttr, Val: relIcon}, html.Attribute{Key: hrefAttr, Val: icons.tabPNG}, sizes(tabIcon), html.Attribute{Key: typeAttr, Val: "image/png"}),
		link(html.Attribute{Key: relAttr, Val: relTouchIcon}, html.Attribute{Key: hrefAttr, Val: icons.touch}, sizes(touchIcon)),
		link(html.Attribute{Key: relAttr, Val: relManifest}, html.Attribute{Key: hrefAttr, Val: icons.manifest}),
	}
}

// insertHead puts block's elements right after head's first <meta charset>
// child, else first in head. ui's prepaint script, a blocking script in the
// head, rewrites the theme-color metas and sees only the elements parsed
// before it; <meta charset> stays first so it remains inside the 1,024
// bytes the parser's prescan reads
// (https://html.spec.whatwg.org/multipage/parsing.html#prescan-a-byte-stream-to-determine-its-encoding).
func insertHead(head *html.Node, block []html.Token) {
	before := head.FirstChild
	for c := range head.ChildNodes() {
		if c.Type == html.ElementNode && c.Data == metaElement && hasAttr(c, charsetAttr) {
			before = c.NextSibling
			break
		}
	}
	for _, tok := range block {
		el := &html.Node{Type: html.ElementNode, DataAtom: tok.DataAtom, Data: tok.Data, Attr: tok.Attr}
		head.InsertBefore(&html.Node{Type: html.TextNode, Data: "\n"}, before)
		head.InsertBefore(el, before)
	}
}

func hasAttr(n *html.Node, key string) bool {
	_, ok := attrOf(n, key)
	return ok
}

// refusedRels are the link relations a shell may not carry, by the field
// Build writes the link from. apple-touch-icon-precomposed is among them:
// iOS takes it over the apple-touch-icon Build writes.
var refusedRels = map[string]string{
	relIcon:                       brandField,
	relTouchIcon:                  brandField,
	relTouchIcon + "-precomposed": brandField,
	relManifest:                   "Config.Manifest",
}

// refusedMetaNames are the meta names a shell may not carry, by the field
// Build writes the meta from, or "" for a fixed value.
var refusedMetaNames = map[string]string{
	metaViewport:       "",
	metaThemeColor:     "Config.ThemeColor",
	metaStatusBarStyle: "",
}

const brandField = "Config.Brand"
