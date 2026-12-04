package wiregen_test

import (
	"net/http"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3/testdata/table"
)

// httpwire takes no HEAD row: its Derive lists the row methods without HEAD
// (derive.go isRowMethod), and a GET row answers HEAD with no body, so a
// HEAD descriptor keeps its GET route (client-contract "Safe rows"). wiregen
// refuses the row the same way, a DocumentOnly one too, and names the GET.
func TestHeadRowRefused(t *testing.T) {
	head := httpwire.Endpoint{Name: "covers.probe", Method: http.MethodHead, Path: "/covers/{id}/probe", Kind: httpwire.Raw, ContentTypes: []string{"image/png"}}
	t.Run("Derive refuses it", func(t *testing.T) {
		tbl := table.Table()
		tbl.Endpoints = append(tbl.Endpoints, head)
		if _, err := httpwire.Derive(tbl, table.GuardCodes); err == nil {
			t.Fatal("Derive accepted a HEAD row")
		}
	})
	for _, documentOnly := range []bool{false, true} {
		name := "in the client"
		if documentOnly {
			name = "document only"
		}
		t.Run(name, func(t *testing.T) {
			r := newEndpointRegistry(t, httpwire.Endpoint{Name: "probe", Method: http.MethodHead, Path: "/api/probe", Kind: httpwire.Raw, ContentTypes: []string{"image/png"}})
			if documentOnly {
				r.DocumentOnly = []string{"probe"}
			}
			requireGenerateError(t, r, "endpoint probe", "HEAD", "GET row")
		})
	}
}
