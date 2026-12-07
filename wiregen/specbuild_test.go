package wiregen_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// TestEverySpecCarriesWire: each spec a descriptor builds names its
// document's WIRE_VERSION as wire, so a transport sends and judges a write
// under the version of the client that built it.
func TestEverySpecCarriesWire(t *testing.T) {
	r := tableRegistry(t, derivedTable(t, withRowsNamed("notes.save", "notes.remove", "notes.audit", "session.ticket")))
	src := mustGen(t, r.clientFile)
	routes := strings.Count(src, "route: \"")
	if routes == 0 {
		t.Fatal("the client builds no spec")
	}
	if got := strings.Count(src, "wire: WIRE_VERSION,"); got != routes {
		t.Errorf("%d specs carry wire: WIRE_VERSION, want all %d", got, routes)
	}
	if !strings.Contains(src, "export const WIRE_VERSION = ") {
		t.Error("the client exports no WIRE_VERSION")
	}
}

// TestNotModifiedImportedWithAFunction: a client imports NotModified only
// when it writes a conditional function, whose result holds it; a table
// whose one Public conditional GET sets a credential gets a descriptor and
// no function, so the import would be unused under noUnusedLocals.
func TestNotModifiedImportedWithAFunction(t *testing.T) {
	d := derivedTable(t, func(tbl *httpwire.Table) {
		tbl.Endpoints = slices.DeleteFunc(tbl.Endpoints, func(ep httpwire.Endpoint) bool { return ep.Name == "covers.get" })
		for _, ep := range extraRows() {
			if ep.Name == "session.ticket" {
				ep.Conditional = true
				tbl.Endpoints = append(tbl.Endpoints, ep)
			}
		}
	})
	src := mustGen(t, tableRegistry(t, d).clientFile)
	if !strings.Contains(src, "ConditionalSpec<") {
		t.Fatal("the session.ticket descriptor builds no ConditionalSpec")
	}
	if strings.Contains(src, "NotModified") {
		t.Errorf("the client names NotModified with no conditional function:\n%s", src[:strings.Index(src, "\n\n")])
	}
}
