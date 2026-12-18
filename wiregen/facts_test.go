package wiregen_test

import (
	"slices"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sse/v3/feedwire"
)

// The expected values here come from httpwire's Feed mark and its owned
// request headers (headers.go, the list Derive and CheckHeaders refuse),
// never from wiregen's output.

// renameRow gives the row named from the name to.
func renameRow(from, to string) func(*httpwire.Table) {
	return func(tbl *httpwire.Table) {
		tbl.Endpoints[slices.IndexFunc(tbl.Endpoints, func(e httpwire.Endpoint) bool { return e.Name == from })].Name = to
	}
}

// unmarkFeed clears every row's Feed mark.
func unmarkFeed(tbl *httpwire.Table) {
	for i := range tbl.Endpoints {
		tbl.Endpoints[i].Feed = false
	}
}

func TestReadsHTTPWireFacts(t *testing.T) {
	t.Run("x-feed on a Feed row of another name", func(t *testing.T) {
		d := derivedTable(t, renameRow("events.stream", "changes.stream"))
		feed := operationOf(tableDoc(t, d), rowNamed(t, d, "changes.stream"))["x-feed"]
		if want := jsonOf(t, map[string]any{"version": feedwire.Version}); jsonOf(t, feed) != want {
			t.Errorf("changes.stream's x-feed = %v, want %s", feed, want)
		}
	})
	t.Run("no x-feed on an unmarked events.stream", func(t *testing.T) {
		for path, item := range obj(tableDoc(t, derivedTable(t, unmarkFeed))["paths"]) {
			for method, op := range obj(item) {
				if _, has := obj(op)["x-feed"]; has {
					t.Errorf("%s %s writes x-feed on a table with no Feed row", method, path)
				}
			}
		}
	})
	t.Run("a ClientHeader httpwire does not own", func(t *testing.T) {
		r := tableRegistry(t, derivedTable(t))
		r.Table.ClientHeader = "Fixture-Floor"
		if _, err := r.openapiFile(t.Context()); err != nil {
			t.Errorf("Generate = %v, want the document", err)
		}
	})
}
