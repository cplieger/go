package httpwire

import (
	"bytes"
	"fmt"
	"net/http"
	"reflect"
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
	VersionRow    = "document.version"
)

// DescriptionAdapter answers a fresh copy of the adapter named "document",
// whose rows httpwire binds, each Public: DocumentRow, the OpenAPI
// document WithSchema gives, at DocumentPath under the table's Prefix;
// ReferenceRow, the page WithReference gives, at ReferencePath;
// APICatalogRow, the RFC 9727 catalog linking each of the two the table
// mounts, at APICatalogPath; and VersionRow, the table's Version as JSON, at
// VersionPath, which the client floor never refuses. Every answer of the table also links the
// document and the reference, each when mounted.
func DescriptionAdapter() Adapter {
	const name = "document"
	public := Access{Class: Public}
	return Adapter{
		Name:  name,
		Areas: []Area{{Name: name, Description: "The API's own description: its version, its OpenAPI document, its reference page and its API catalog."}},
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
			{
				Name: VersionRow, Method: http.MethodGet, Path: VersionPath, Adapter: name,
				Summary:     "Read the API version",
				Description: "Answers the API's version, which every other answer carries as `Wire-Version`. A program asks here before its first write, and stops when it does not fit: it fits when the first numbers are the same and the server's second number is not lower.",
				Kind:        JSON, Response: reflect.TypeFor[VersionAnswer](), Access: public,
			},
		},
		Bindings: []Binding{
			ownRow(DocumentRow, func(b *Binding) { b.document = true }),
			ownRow(ReferenceRow, func(b *Binding) { b.reference = true }),
			ownRow(APICatalogRow, func(b *Binding) { b.catalog = true }),
			versionBinding(VersionAnswer{}),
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

func versionProblem(ep *Endpoint) string {
	if ep.Kind == JSON && ep.Method == http.MethodGet && ep.Path == VersionPath && ep.Status == http.StatusOK && len(ep.Successes) == 0 && !ep.Held {
		return ""
	}
	return fmt.Sprintf("row %q serves the API version, which only a JSON GET row at %s answering 200 alone, not Held, serves, as DescriptionAdapter writes it", ep.Name, VersionPath)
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
