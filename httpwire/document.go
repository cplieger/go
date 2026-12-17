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

// DocumentEndpoint is the row serving the API's own OpenAPI document: a
// Public Raw GET named name at DocumentPath under the table's Prefix,
// answering application/json. Bind it with DocumentBinding.
func DocumentEndpoint(name string) Endpoint {
	return Endpoint{
		Name: name, Method: http.MethodGet, Path: DocumentPath,
		Summary:     "Read the API document",
		Description: "Answers the OpenAPI document this API checks its requests and answers against.",
		Kind:        Raw, ContentTypes: []string{mediaJSON}, Access: Access{Class: Public},
	}
}

// DocumentBinding binds the row named name, a DocumentEndpoint, to a
// handler New builds: it answers exactly the bytes WithSchema was given.
func DocumentBinding(name string) Binding {
	return Binding{name: name, kind: bindRaw, document: true}
}

// documentProblem answers why a DocumentBinding cannot serve ep, "" when
// it can.
func documentProblem(ep *Endpoint) string {
	if ep.Kind == Raw && ep.Method == http.MethodGet && !ep.Conditional && ep.Status == http.StatusOK && len(ep.Successes) == 0 &&
		len(ep.ContentTypes) == 1 && mediaOf(ep.ContentTypes[0]) == mediaJSON {
		return ""
	}
	return fmt.Sprintf("row %q is bound with DocumentBinding, which serves only a Raw GET row answering %s at 200 alone, not Conditional, as DocumentEndpoint writes it", ep.Name, mediaJSON)
}

// documentHandler answers doc, copied so the caller's slice may change
// after New returns.
func documentHandler(doc []byte) http.Handler {
	doc = bytes.Clone(doc)
	size := strconv.Itoa(len(doc))
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		h := w.Header()
		own(h, "Content-Type", "Content-Length", "X-Content-Type-Options")
		h.Set("Content-Type", mediaJSON)
		h.Set("Content-Length", size)
		h.Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(doc)
	})
}
