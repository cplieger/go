package httpwire

import (
	"bytes"
	"fmt"
	"net/http"
	"strconv"
)

const mediaJSON = "application/json"

// DocumentPath and ReferencePath are the description rows' paths under the
// table's Prefix.
const (
	DocumentPath  = "/openapi.json"
	ReferencePath = "/reference"
)

// The rows of DescriptionAdapter, named by guide 1.1's verbs.
const (
	DocumentRow   = "document.get"
	ReferenceRow  = "document.reference"
	APICatalogRow = "document.api_catalog"
)

// DescriptionAdapter answers a fresh copy of the adapter named "document",
// whose rows httpwire binds, each Public and Raw: DocumentRow, the OpenAPI
// document WithSchema gives, at DocumentPath under the table's Prefix;
// ReferenceRow, the page WithReference gives, at ReferencePath; and
// APICatalogRow, the RFC 9727 catalog linking each of the two the table
// mounts, at APICatalogPath. Every answer of the table also links the
// document and the reference, each when mounted.
func DescriptionAdapter() Adapter {
	const name = "document"
	public := Access{Class: Public}
	return Adapter{
		Name:  name,
		Areas: []Area{{Name: name, Description: "The API's own description: its OpenAPI document, its reference page and its API catalog."}},
		Endpoints: []Endpoint{
			{
				Name: DocumentRow, Method: http.MethodGet, Path: DocumentPath, Adapter: name,
				Summary:     "Read the API document",
				Description: "Answers this API's committed OpenAPI document.",
				Kind:        Raw, ContentTypes: []string{mediaJSON}, Access: public,
			},
			{
				Name: ReferenceRow, Method: http.MethodGet, Path: ReferencePath, Adapter: name,
				Summary:     "Read the API reference",
				Description: "Answers the reference page rendered from this API's OpenAPI document.",
				Kind:        Raw, ContentTypes: []string{mediaHTML}, Access: public,
			},
			{
				Name: APICatalogRow, Method: http.MethodGet, Path: APICatalogPath, Adapter: name,
				Summary:     "Read the API catalog",
				Description: "Answers the RFC 9727 API catalog, which links this API's document and reference.",
				Kind:        Raw, ContentTypes: []string{mediaLinkset}, Access: public,
			},
		},
		Bindings: []Binding{
			ownRow(DocumentRow, func(b *Binding) { b.document = true }),
			ownRow(ReferenceRow, func(b *Binding) { b.reference = true }),
			ownRow(APICatalogRow, func(b *Binding) { b.catalog = true }),
		},
	}
}

// ownRow binds a description row that takes no parts, which mark names and
// whose producer New sets.
func ownRow(name string, mark func(*Binding)) Binding {
	b := BindProducer(name, func(http.ResponseWriter, *http.Request, NoParts) error { return nil })
	mark(&b)
	return b
}

// documentProblem answers why the document binding cannot serve ep, ""
// when it can.
func documentProblem(ep *Endpoint) string {
	if ep.Kind == Raw && ep.Method == http.MethodGet && ep.Path == DocumentPath && !ep.Conditional && ep.Status == http.StatusOK && len(ep.Successes) == 0 &&
		len(ep.ContentTypes) == 1 && mediaOf(ep.ContentTypes[0]) == mediaJSON {
		return ""
	}
	return fmt.Sprintf("row %q serves the API document, which only a Raw GET row at %s answering %s at 200 alone, not Conditional, serves, as DescriptionAdapter writes it", ep.Name, DocumentPath, mediaJSON)
}

// documentHandler answers doc, copied so the caller's slice may change
// after New returns.
func documentHandler(doc []byte) http.Handler {
	doc = bytes.Clone(doc)
	size := strconv.Itoa(len(doc))
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		put(w.Header(), fieldValue{headerContentType, mediaJSON}, fieldValue{headerContentLength, size}, fieldValue{headerContentTypeOptions, nosniff})
		_, _ = w.Write(doc)
	})
}
