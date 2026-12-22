package httpwire

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"strconv"
	"unicode/utf8"
)

const mediaHTML = "text/html"

// WithReference hands New the committed reference page wiregen rendered
// from the WithSchema document. New requires it exactly when the table
// mounts ReferenceRow, and refuses a page that is not UTF-8, lacks that
// document's wire version marker in its first 4 KiB, or does not hold
// exactly one bare <style> element, whose bytes the row's
// Content-Security-Policy admits by hash.
func WithReference(page []byte) Option {
	return func(o *options) { o.reference, o.referenceSet = page, true }
}

func referenceProblem(ep *Endpoint) string {
	if ep.Kind == Raw && ep.Method == http.MethodGet && ep.Path == ReferencePath && !ep.Conditional && ep.Status == http.StatusOK && len(ep.Successes) == 0 &&
		len(ep.ContentTypes) == 1 && mediaOf(ep.ContentTypes[0]) == mediaHTML {
		return ""
	}
	return fmt.Sprintf("row %q serves the API reference, which only a Raw GET row at %s answering %s at 200 alone, not Conditional, serves, as DescriptionAdapter writes it", ep.Name, ReferencePath, mediaHTML)
}

// pageStyle answers the bytes between the page's one <style> and its
// </style>, matched ASCII case-insensitively. A byte search suffices since
// wiregen escapes every app string, so the template's are the only <style
// bytes on the page.
func pageStyle(page []byte) ([]byte, bool) {
	lower := bytes.Clone(page)
	for i, b := range lower {
		if 'A' <= b && b <= 'Z' {
			lower[i] = b + 'a' - 'A'
		}
	}
	open := bytes.Index(lower, []byte("<style>"))
	end := bytes.Index(lower, []byte("</style>"))
	if open < 0 || end < open || bytes.Count(lower, []byte("<style")) != 1 || bytes.Count(lower, []byte("</style")) != 1 {
		return nil, false
	}
	return page[open+len("<style>") : end], true
}

// pageVersion answers the wire version the page's meta tag names within
// its first 4 KiB, where wiregen writes it.
func pageVersion(page []byte) (string, bool) {
	const tag = `<meta name="wire-version" content="`
	_, rest, ok := bytes.Cut(page[:min(len(page), 4096)], []byte(tag))
	if !ok || len(rest) < 18 || string(rest[16:18]) != `">` {
		return "", false
	}
	for _, b := range rest[:16] {
		if (b < '0' || b > '9') && (b < 'a' || b > 'f') {
			return "", false
		}
	}
	return string(rest[:16]), true
}

// reference refuses a mounted reference row with no page, a page with no
// such row, and a page that is not valid UTF-8, names no wire version in
// its first 4 KiB, names another than WithSchema's document's, or holds
// other than one bare <style> and </style> pair, matched without case.
func (c *newChecker) reference(bound map[string]*Binding) {
	row := ""
	for i := range c.t.Endpoints {
		if b := bound[c.t.Endpoints[i].Name]; b != nil && b.reference {
			row = c.t.Endpoints[i].Name
			break
		}
	}
	switch {
	case row != "" && !c.o.referenceSet:
		c.fail("New needs WithReference: the committed reference page row %q serves", row)
		return
	case row == "" && c.o.referenceSet:
		c.fail("WithReference is set, but the table mounts no %s", ReferenceRow)
		return
	case row == "":
		return
	}
	page := c.o.reference
	v, ok := pageVersion(page)
	if !ok || !utf8.Valid(page) {
		c.fail("the WithReference page is not one wiregen wrote: regenerate it")
		return
	}
	if want := WireVersion(c.o.schema); c.o.schemaSet && v != want {
		c.fail("the WithReference page was rendered from another document (wire version %s; WithSchema's is %s): regenerate both", v, want)
	}
	if _, ok := pageStyle(page); !ok {
		c.fail("the WithReference page is not one wiregen wrote: it must hold exactly one <style> element; regenerate it")
	}
}

// referenceHandler answers page, copied so the caller's slice may change
// after New returns, under a policy admitting only its stylesheet, which
// replaces any policy set before it, such as the gate's SecurityHeaders'.
func referenceHandler(page []byte) http.Handler {
	page = bytes.Clone(page)
	style, _ := pageStyle(page)
	sum := sha256.Sum256(style)
	policy := "default-src 'none'; style-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) +
		"'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
	size := strconv.Itoa(len(page))
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		put(w.Header(), fieldValue{headerContentType, mediaHTML + "; charset=utf-8"}, fieldValue{headerContentLength, size},
			fieldValue{"Content-Security-Policy", policy}, fieldValue{headerContentTypeOptions, nosniff})
		_, _ = w.Write(page)
	})
}
