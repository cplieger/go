package wiregen_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// renameRow gives the row named from the name to.
func renameRow(from, to string) func(*httpwire.Table) {
	return func(tbl *httpwire.Table) {
		tbl.Endpoints[slices.IndexFunc(tbl.Endpoints, func(e httpwire.Endpoint) bool { return e.Name == from })].Name = to
	}
}

// The rows of the live lists reach the document and the client like any row: a
// page takes their paths from the client.
func TestTheRowsOfTheLiveLists(t *testing.T) {
	d := derivedTable(t)
	doc := tableDoc(t, d)
	if got := operationOf(doc, rowNamed(t, d, "notes.get"))["x-changes"]; jsonOf(t, got) != `["notes"]` {
		t.Errorf("notes.get's x-changes = %v, want its list", got)
	}
	live := operationOf(doc, rowNamed(t, d, "lists.live"))
	if got := jsonOf(t, live["responses"]); !strings.Contains(got, `"lists":{"$ref":"#/components/schemas/ListsWord"}`) {
		t.Errorf("lists.live answers %s, want the lists event with its word", got)
	}
	client := mustGen(t, tableRegistry(t, d).clientFile)
	for _, want := range []string{"/api/lists/live", "/api/lists/now", "listsNow("} {
		if !strings.Contains(client, want) {
			t.Errorf("the client holds no %s", want)
		}
	}
	for _, gone := range []string{"KINDS", "LOGGED_SOURCES", "FEED_VERSION", "CHANGES"} {
		if strings.Contains(client, "export const "+gone) {
			t.Errorf("the client still exports %s", gone)
		}
	}
}
