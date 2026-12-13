package httpwire_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
)

const referenceStyle = "body{font:16px/1.5 system-ui}h1{margin:0}"

// referencePage is a page as wiregen writes one: its wire version in a meta
// tag, one inline stylesheet, no script.
func referencePage(version, style string) []byte {
	return []byte("<!doctype html>\n<html lang=\"en\">\n<head>\n<meta charset=\"utf-8\">\n" +
		"<meta name=\"wire-version\" content=\"" + version + "\">\n<title>fixture</title>\n" +
		"<style>" + style + "</style>\n</head>\n<body><h1>fixture</h1></body>\n</html>\n")
}

// referenceTable is documentTable with the reference row.
func referenceTable(prefix string) *httpwire.Table {
	tb := documentTable(prefix)
	tb.Endpoints = append(tb.Endpoints, httpwire.ReferenceEndpoint("meta.reference"))
	return tb
}

func referenceBindings() []httpwire.Binding {
	return append(documentBindings(), httpwire.ReferenceBinding("meta.reference"))
}

func referenceNew(tb *httpwire.Table, bs []httpwire.Binding, doc, page []byte) (*httpwire.API, error) {
	opts := []httpwire.Option{httpwire.WithSchema(doc)}
	if page != nil {
		opts = append(opts, httpwire.WithReference(page))
	}
	return httpwire.New(described(tb), bs, opts...)
}

// stylePolicy is the policy the row must send for a page whose stylesheet
// is style.
func stylePolicy(style string) string {
	sum := sha256.Sum256([]byte(style))
	return "default-src 'none'; style-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) +
		"'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
}

// servedStyle is the bytes between the served body's <style> and </style>.
func servedStyle(t *testing.T, body string) string {
	t.Helper()
	_, rest, ok := strings.Cut(body, "<style>")
	style, _, ok2 := strings.Cut(rest, "</style>")
	if !ok || !ok2 {
		t.Fatalf("served body holds no <style> element: %q", body)
	}
	return style
}

// The reference row answers exactly WithReference's bytes at ReferencePath
// under the Prefix, as HTML under a policy admitting only its stylesheet.
func TestReferenceRow(t *testing.T) {
	doc := documentDoc("/api")
	page := referencePage(httpwire.WireVersion(doc), referenceStyle)
	want := bytes.Clone(page)
	api, err := referenceNew(referenceTable("/api"), referenceBindings(), doc, page)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	page[0] = ' ' // the caller's slice changing after New
	target := "/api" + httpwire.ReferencePath
	rec := serve(api, http.MethodGet, target, "")
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), want) {
		t.Fatalf("GET %s = %d %q, want 200 and WithReference's bytes", target, rec.Code, rec.Body)
	}
	policy := stylePolicy(servedStyle(t, rec.Body.String()))
	for name, v := range map[string]string{
		"Content-Type":            "text/html; charset=utf-8",
		"Content-Length":          strconv.Itoa(len(want)),
		"Content-Security-Policy": policy,
		"X-Content-Type-Options":  "nosniff",
		"Cache-Control":           "no-store",
	} {
		if got := rec.Header().Values(name); len(got) != 1 || got[0] != v {
			t.Errorf("GET %s: %s %q, want exactly %q", target, name, got, v)
		}
	}
	if policy != stylePolicy(referenceStyle) {
		t.Errorf("policy %q hashes another stylesheet than the page's", policy)
	}

	head := serve(api, http.MethodHead, target, "")
	if head.Code != http.StatusOK || head.Body.Len() != 0 {
		t.Errorf("HEAD %s = %d with %d body bytes, want 200 and none", target, head.Code, head.Body.Len())
	}
	for _, name := range []string{"Content-Type", "Content-Length", "Content-Security-Policy", "X-Content-Type-Options"} {
		if got, w := head.Header().Get(name), rec.Header().Get(name); got != w {
			t.Errorf("HEAD %s: %s %q, want GET's %q", target, name, got, w)
		}
	}

	wrapped := httpserver.SecurityHeaders(httpserver.WithCSP("script-src 'self'"))(api)
	if got := serve(wrapped, http.MethodGet, target, "").Header().Values("Content-Security-Policy"); len(got) != 1 || got[0] != policy {
		t.Errorf("GET %s inside SecurityHeaders: policy %q, want exactly the row's %q", target, got, policy)
	}
	if got := serve(wrapped, http.MethodGet, "/api/healthz", "").Header().Get("Content-Security-Policy"); got != "script-src 'self'" {
		t.Errorf("GET /api/healthz inside SecurityHeaders: policy %q, want the app's", got)
	}
}

// The policy hashes each page's own stylesheet, whatever its case of tag.
func TestReferenceStyleHash(t *testing.T) {
	doc := documentDoc("")
	for _, style := range []string{"p{color:red}", "", "a{b:c}\n/* x */"} {
		page := referencePage(httpwire.WireVersion(doc), style)
		api, err := referenceNew(referenceTable(""), referenceBindings(), doc, page)
		if err != nil {
			t.Fatalf("New with stylesheet %q: %v", style, err)
		}
		if got := serve(api, http.MethodGet, httpwire.ReferencePath, "").Header().Get("Content-Security-Policy"); got != stylePolicy(style) {
			t.Errorf("stylesheet %q: policy %q, want %q", style, got, stylePolicy(style))
		}
	}
	page := bytes.Replace(referencePage(httpwire.WireVersion(doc), "p{}"), []byte("<style>"), []byte("<STYLE>"), 1)
	page = bytes.Replace(page, []byte("</style>"), []byte("</Style>"), 1)
	api, err := referenceNew(referenceTable(""), referenceBindings(), doc, page)
	if err != nil {
		t.Fatalf("New with <STYLE>: %v", err)
	}
	if got := serve(api, http.MethodGet, httpwire.ReferencePath, "").Header().Get("Content-Security-Policy"); got != stylePolicy("p{}") {
		t.Errorf("<STYLE>: policy %q, want %q", got, stylePolicy("p{}"))
	}
}

// New refuses every reference row, option and page it cannot serve.
func TestReferenceRefusals(t *testing.T) {
	doc := documentDoc("")
	good := referencePage(httpwire.WireVersion(doc), referenceStyle)
	const notWiregen = "the WithReference page is not one wiregen wrote: regenerate it"
	const oneStyle = "the WithReference page is not one wiregen wrote: it must hold exactly one <style> element; regenerate it"
	shape := `row "meta.reference" is bound with ReferenceBinding, which serves only a Raw GET row answering text/html at 200 alone, not Conditional, as ReferenceEndpoint writes it`
	other := httpwire.WireVersion([]byte("another document"))
	for name, tc := range map[string]struct {
		edit func(*httpwire.Endpoint)
		bs   []httpwire.Binding
		page []byte
		want string
	}{
		"no option":     {want: `New needs WithReference: the committed reference page row "meta.reference" serves`},
		"no row":        {bs: documentBindings(), page: good, want: "WithReference is set, but no row is bound with ReferenceBinding"},
		"a JSON row":    {edit: func(ep *httpwire.Endpoint) { ep.Kind, ep.ContentTypes = httpwire.JSON, nil }, page: good, want: shape},
		"a text row":    {edit: func(ep *httpwire.Endpoint) { ep.ContentTypes = []string{"text/plain"} }, page: good, want: shape},
		"a POST row":    {edit: func(ep *httpwire.Endpoint) { ep.Method = http.MethodPost }, page: good, want: shape},
		"a Conditional": {edit: func(ep *httpwire.Endpoint) { ep.Conditional = true }, page: good, want: shape},
		"a 203 row":     {edit: func(ep *httpwire.Endpoint) { ep.Status = http.StatusNonAuthoritativeInfo }, page: good, want: shape},
		"two media":     {edit: func(ep *httpwire.Endpoint) { ep.ContentTypes = append(ep.ContentTypes, "text/plain") }, page: good, want: shape},
		"invalid UTF-8": {page: append(bytes.Clone(good), 0xff), want: notWiregen},
		"no meta tag":   {page: bytes.Replace(good, []byte(`name="wire-version"`), []byte(`name="version"`), 1), want: notWiregen},
		"a short version": {
			page: referencePage(httpwire.WireVersion(doc)[:15], referenceStyle), want: notWiregen,
		},
		"an upper-case version": {
			page: referencePage(strings.ToUpper(httpwire.WireVersion(doc)), referenceStyle), want: notWiregen,
		},
		"the meta tag past 4 KiB": {
			page: append([]byte("<!doctype html>\n<!--"+strings.Repeat("x", 4096)+"-->\n"), good[len("<!doctype html>\n"):]...), want: notWiregen,
		},
		"another wire version": {
			page: referencePage(other, referenceStyle),
			want: "the WithReference page was rendered from another document (wire version " + other + "; WithSchema's is " + httpwire.WireVersion(doc) + "): regenerate both",
		},
		"no style element": {page: bytes.Replace(good, []byte("<style>"+referenceStyle+"</style>"), nil, 1), want: oneStyle},
		"two style elements": {
			page: bytes.Replace(good, []byte("</head>"), []byte("<style>p{}</style></head>"), 1), want: oneStyle,
		},
		"a <STYLE> beside a <style>": {
			page: bytes.Replace(good, []byte("</head>"), []byte("<STYLE>p{}</STYLE></head>"), 1), want: oneStyle,
		},
		"a style element with attributes": {
			page: bytes.Replace(good, []byte("<style>"), []byte(`<style media="all">`), 1), want: oneStyle,
		},
		"an unclosed style element": {page: bytes.Replace(good, []byte("</style>"), nil, 1), want: oneStyle},
	} {
		t.Run(name, func(t *testing.T) {
			tb := referenceTable("")
			if tc.edit != nil {
				tc.edit(&tb.Endpoints[2])
			}
			bs := tc.bs
			if bs == nil {
				bs = referenceBindings()
			}
			_, err := referenceNew(tb, bs, doc, tc.page)
			if err == nil || !strings.Contains(err.Error(), "httpwire: "+tc.want) {
				t.Fatalf("New = %v, want %q", err, tc.want)
			}
		})
	}
	bs := append(documentBindings()[1:], httpwire.ReferenceBinding("health.get"), httpwire.ReferenceBinding("meta.reference"))
	_, err := referenceNew(referenceTable(""), bs, doc, good)
	if err == nil || !strings.Contains(err.Error(), `row "health.get" is bound with ReferenceBinding`) {
		t.Fatalf("New with health.get bound by ReferenceBinding = %v, want a refusal", err)
	}
}

// ReferenceEndpoint writes the shape ReferenceBinding serves, Public.
func TestReferenceEndpoint(t *testing.T) {
	ep := httpwire.ReferenceEndpoint("meta.reference")
	if ep.Path != httpwire.ReferencePath || ep.Method != http.MethodGet || ep.Kind != httpwire.Raw ||
		len(ep.ContentTypes) != 1 || ep.ContentTypes[0] != "text/html" || ep.Access.Class != httpwire.Public || ep.Summary == "" {
		t.Errorf("ReferenceEndpoint = %+v", ep)
	}
	if d := httpwire.DocumentEndpoint("meta.document"); d.Path != httpwire.DocumentPath {
		t.Errorf("DocumentEndpoint's path %q, want DocumentPath %q", d.Path, httpwire.DocumentPath)
	}
}

// The document's answer carries nosniff, as the reference's does.
func TestDocumentNosniff(t *testing.T) {
	api := documentAPI(t, "", documentDoc(""))
	if got := serve(api, http.MethodGet, httpwire.DocumentPath, "").Header().Values("X-Content-Type-Options"); len(got) != 1 || got[0] != "nosniff" {
		t.Errorf("GET %s: X-Content-Type-Options %q, want exactly nosniff", httpwire.DocumentPath, got)
	}
}
