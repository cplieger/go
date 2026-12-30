package httpwire

import (
	"embed"
	"net/http"
	"slices"
)

// Concept is one of httpwire's shared concepts as every document and
// reference carries it.
type Concept struct {
	// ID is lowercase words joined by single '-', at most 32 bytes: the
	// reference's anchor is concept + ID camel-cased.
	ID string
	// Title is one plain ASCII line of at most 80 bytes: the concept's
	// heading in the reference.
	Title string
	// Description is wiregen's Markdown subset.
	Description string
}

//go:embed docs/concepts/*.md
var conceptFiles embed.FS

// concepts is httpwire's concept order, which every document keeps; when
// says whether a table's rows do what the concept describes.
var concepts = []struct {
	when  func(*Table) bool
	id    string
	title string
}{
	{id: "envelope", title: "The error envelope"},
	{id: "wire-version", title: "The wire version"},
	{id: "request-id", title: "Request ids"},
	{id: "accounts", title: "Accounts", when: func(t *Table) bool {
		return anyRow(t, func(ep *Endpoint) bool { return ep.Access.Class == Session }) ||
			slices.ContainsFunc(t.Schemes, func(s Scheme) bool { return s.Kind == SchemeAPIKeyCookie })
	}},
	{id: "bodies", title: "Request bodies", when: func(t *Table) bool {
		return anyRow(t, func(ep *Endpoint) bool { return ep.Request != nil || len(ep.RequestTypes) > 0 })
	}},
	{id: "paging", title: "Pages", when: func(t *Table) bool { return anyRow(t, func(ep *Endpoint) bool { return ep.List }) }},
	{id: "searching", title: "Searching, sorting and counting a list", when: func(t *Table) bool { return anyRow(t, inOneForm) }},
	{id: "idempotency", title: "Idempotency keys", when: func(t *Table) bool { return anyRow(t, func(ep *Endpoint) bool { return ep.Keyed }) }},
	{id: "if-match", title: "Tags and If-Match", when: func(t *Table) bool { return anyRow(t, func(ep *Endpoint) bool { return ep.IfMatch }) }},
	{id: "resend", title: "Sending a write again", when: func(t *Table) bool {
		return anyRow(t, func(ep *Endpoint) bool { return ep.Method != http.MethodGet && ep.Method != http.MethodHead })
	}},
	{id: "conditional", title: "Conditional reads", when: func(t *Table) bool {
		return anyRow(t, func(ep *Endpoint) bool { return ep.Conditional })
	}},
	{id: "streams", title: "Streams and live lists", when: func(t *Table) bool {
		return anyRow(t, func(ep *Endpoint) bool { return ep.Kind == Stream || len(ep.Changes) > 0 })
	}},
	{id: "transport", title: "Caching, waits and HTTP versions"},
}

// Concepts answers httpwire's concepts that describe what t's rows do, in
// httpwire's order, each a fresh value; nil for a table Derive did not
// return.
func Concepts(t *Table) []Concept {
	if !t.Derived() {
		return nil
	}
	var out []Concept
	for _, c := range concepts {
		if c.when != nil && !c.when(t) {
			continue
		}
		body, err := conceptFiles.ReadFile("docs/concepts/" + c.id + ".md")
		if err != nil {
			panic("httpwire: concept " + c.id + " has no file: " + err.Error())
		}
		out = append(out, Concept{ID: c.id, Title: c.title, Description: string(body)})
	}
	return out
}

func anyRow(t *Table, pred func(*Endpoint) bool) bool {
	for i := range t.Endpoints {
		if pred(&t.Endpoints[i]) {
			return true
		}
	}
	return false
}
