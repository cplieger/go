package wiregen_test

import (
	"net/http"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3/testdata/table"
)

// httpwire takes no HEAD row: its Derive lists the row methods without HEAD
// (derive.go isRowMethod), and a GET row answers HEAD with no body, so a
// HEAD descriptor keeps its GET route and Generate, which takes only a
// derived table, never sees a HEAD row.
func TestHeadRowRefused(t *testing.T) {
	tbl := table.Table()
	tbl.Endpoints = append(tbl.Endpoints, httpwire.Endpoint{Name: "covers.probe", Method: http.MethodHead, Path: "/covers/{id}/probe", Kind: httpwire.Raw, ContentTypes: []string{"image/png"}})
	if _, err := httpwire.Derive(tbl, table.GuardCodes); err == nil {
		t.Fatal("Derive accepted a HEAD row")
	}
}
