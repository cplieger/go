package wiregen_test

import (
	"net/textproto"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sse/v2/feedwire"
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
		d := derivedTable(t, renameRow("events.stream", "changes.watch"))
		feed := operationOf(tableDoc(t, d), rowNamed(t, d, "changes.watch"))["x-feed"]
		if want := jsonOf(t, map[string]any{"version": feedwire.Version}); jsonOf(t, feed) != want {
			t.Errorf("changes.watch's x-feed = %v, want %s", feed, want)
		}
	})
	t.Run("no x-feed on an unmarked events.stream", func(t *testing.T) {
		if raw := mustGen(t, tableRegistry(t, derivedTable(t, unmarkFeed)).openapiFile); strings.Contains(raw, "x-feed") {
			t.Error("a table with no Feed row writes x-feed")
		}
	})
	// Derive refuses each of these; a table edited after Derive reaches
	// Generate with it.
	for _, header := range []string{"Account-Expect", "Authorization", "Cookie", "Content-Type", "idempotency-key", "Wire-Version"} {
		t.Run("a ClientHeader httpwire owns: "+header, func(t *testing.T) {
			r := tableRegistry(t, derivedTable(t))
			r.Table.ClientHeader = header
			_, err := r.openapiFile(t.Context())
			want := `the Table's ClientHeader "` + header + `"`
			if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), textproto.CanonicalMIMEHeaderKey(header)) {
				t.Errorf("Generate = %v, want a refusal naming %s", err, want)
			}
		})
	}
	t.Run("a ClientHeader httpwire does not own", func(t *testing.T) {
		r := tableRegistry(t, derivedTable(t))
		r.Table.ClientHeader = "Fixture-Floor"
		if _, err := r.openapiFile(t.Context()); err != nil {
			t.Errorf("Generate = %v, want the document", err)
		}
	})
}
