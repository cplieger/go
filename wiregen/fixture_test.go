package wiregen_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// TestFixtureOneRowPerKind holds the product fixture, whose document and
// client are the table golden, to one row per kind and access class pair,
// with every kind and class present, so the golden stays small enough to
// read whole. A test needing another row adds it to its own table.
func TestFixtureOneRowPerKind(t *testing.T) {
	type pair struct {
		kind  httpwire.Kind
		class httpwire.Class
	}
	want := map[string]pair{
		"users.register": {httpwire.JSON, httpwire.Public},
		"notes.get":      {httpwire.JSON, httpwire.Session},
		"jobs.start":     {httpwire.JSON, httpwire.Scoped},
		"covers.get":     {httpwire.Raw, httpwire.Public},
		"files.get":      {httpwire.Raw, httpwire.Key},
		"auth.sso":       {httpwire.Redirect, httpwire.Public},
		"events.stream":  {httpwire.Stream, httpwire.Session},
	}
	rows := slices.DeleteFunc(derivedTable(t).Endpoints, func(ep httpwire.Endpoint) bool { return strings.HasPrefix(ep.Name, "lists.") }) // Derive's own
	seen := map[pair]string{}
	for _, ep := range rows {
		got := pair{ep.Kind, ep.Access.Class}
		if w, ok := want[ep.Name]; !ok {
			t.Errorf("row %s is not in the fixture's list", ep.Name)
		} else if got != w {
			t.Errorf("row %s is kind %d class %d, want kind %d class %d", ep.Name, got.kind, got.class, w.kind, w.class)
		}
		if other, ok := seen[got]; ok {
			t.Errorf("rows %s and %s share kind %d class %d", other, ep.Name, got.kind, got.class)
		}
		seen[got] = ep.Name
	}
	if len(rows) != len(want) {
		t.Errorf("the fixture holds %d rows, want %d", len(rows), len(want))
	}
}
