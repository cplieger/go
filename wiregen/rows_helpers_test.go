package wiregen_test

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/client"
	"github.com/cplieger/go/wiregen/v3/testdata/table"
)

// rowsCatalog is httpwire's catalog with the codes the row tests list.
func rowsCatalog(t testing.TB) *httpwire.Catalog {
	t.Helper()
	c := httpwire.NewCatalog()
	for code, spec := range map[httpserver.ErrorCode]httpserver.CodeSpec{
		"gone":         {Status: http.StatusGone, Remediation: "Read the list again."},
		"removed":      {Status: http.StatusNotFound, Remediation: "The item was removed; read the list again.", NoEffect: true},
		"item_unknown": {Status: http.StatusNotFound, Remediation: "Read the item list again."},
		"job_capacity": {Status: http.StatusTooManyRequests, Remediation: "Wait for a running job to end.", NoEffect: true},
		"2fa_required": {Status: http.StatusUnauthorized, Remediation: "Enter the code your authenticator shows."},
	} {
		if err := c.Add(code, spec); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

// newEndpointRegistry is a registry over an underived table of rows at the
// root (withRows) with the client fixtures' Item registered.
func newEndpointRegistry(t testing.TB, rows ...httpwire.Endpoint) *testRegistry {
	t.Helper()
	r := withRows(t, newTestRegistry(), rows...)
	r.Types = []wiregen.Type{wiregen.TypeRef[client.Item]()}
	return r
}

// withRows gives r an underived table of rows at the root, so wiregen's own
// row checks run on whatever a row holds, with the fixture's document info
// and schemes and the recording transport. A row with no Access is Public
// and one with no Errors lists internal_error, as Derive would leave them.
func withRows(t testing.TB, r *testRegistry, rows ...httpwire.Endpoint) *testRegistry {
	t.Helper()
	for i := range rows {
		if rows[i].Access.Class == 0 {
			rows[i].Access.Class = httpwire.Public
		}
		if rows[i].Errors == nil {
			rows[i].Errors = []httpserver.ErrorCode{"internal_error"}
		}
	}
	tr := tableRegistry(t, &httpwire.Table{Catalog: rowsCatalog(t), Schemes: table.Table().Schemes, Endpoints: rows})
	r.Table, r.OpenAPI = tr.Table, tr.OpenAPI
	// The caller's options come last, so they win.
	r.opts = append(tr.opts, r.opts...)
	return r
}

// get is a JSON GET row named name at path.
func get(name, path string) httpwire.Endpoint {
	return httpwire.Endpoint{Name: name, Method: http.MethodGet, Path: path}
}

// typ is T's reflect.Type, as a row names its types.
func typ[T any]() reflect.Type { return reflect.TypeFor[T]() }
