package wiregen_test

import (
	"cmp"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/client"
	"github.com/cplieger/go/wiregen/v3/testdata/table"
)

// rowsCatalog is httpwire's catalog with the codes the row tests list and
// the fixture guard's, which Derive holds to the catalog.
func rowsCatalog(t testing.TB) *httpwire.Catalog {
	t.Helper()
	c, err := httpwire.NewCatalog(map[errcode.Code]httpwire.Spec{
		"gone":           {Status: http.StatusGone, Remediation: "Read the list again."},
		"removed":        {Status: http.StatusNotFound, Remediation: "The item was removed; read the list again.", NoEffect: true},
		"item_unknown":   {Status: http.StatusNotFound, Remediation: "Read the item list again."},
		"job_capacity":   {Status: http.StatusTooManyRequests, Remediation: "Wait for a running job to end.", NoEffect: true, RetryAfter: time.Second},
		"2fa_required":   {Status: http.StatusForbidden, Remediation: "Enter the code your authenticator shows."},
		"auth_required":  {Status: http.StatusUnauthorized, Remediation: "Sign in, then retry.", NoEffect: true, PreLookup: true},
		"auth_forbidden": {Status: http.StatusForbidden, Remediation: "Use a key with the scope this needs.", NoEffect: true, PreLookup: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// newEndpointRegistry is a registry over a derived table of rows at the
// root (withRows) with the client fixtures' Item registered.
func newEndpointRegistry(t testing.TB, rows ...httpwire.Endpoint) *testRegistry {
	t.Helper()
	r := withRows(t, newTestRegistry(), rows...)
	r.Types = []wiregen.Type{wiregen.TypeRef[client.Item]()}
	return r
}

// withRows gives r the table of rows at the root, derived with the fixture
// guard's codes, with the fixture's document info, the fixture schemes the
// rows name and the recording transport. A row with no Access is Public,
// and one with no Summary or Description takes a placeholder, which Derive
// requires.
func withRows(t testing.TB, r *testRegistry, rows ...httpwire.Endpoint) *testRegistry {
	t.Helper()
	d, err := httpwire.Derive(rowsTable(t, rows...), table.GuardCodes)
	if err != nil {
		t.Fatalf("Derive: %v", err)
	}
	tr := tableRegistry(t, d)
	r.Table, r.OpenAPI = tr.Table, tr.OpenAPI
	// The caller's options come last, so they win.
	r.opts = append(tr.opts, r.opts...)
	return r
}

// rowsTable is the table withRows derives.
func rowsTable(t testing.TB, rows ...httpwire.Endpoint) *httpwire.Table {
	t.Helper()
	named := map[string]bool{}
	for i := range rows {
		ep := &rows[i]
		if ep.Access.Class == 0 {
			ep.Access.Class = httpwire.Public
		}
		if ep.Summary == "" {
			ep.Summary = "A row"
		}
		if ep.Description == "" {
			ep.Description = "A row under test."
		}
		for _, s := range ep.Access.Schemes {
			named[s] = true
		}
	}
	schemes := slices.DeleteFunc(table.Table().Schemes, func(s httpwire.Scheme) bool { return !named[s.Name] })
	return described(&httpwire.Table{Catalog: rowsCatalog(t), Schemes: schemes, Endpoints: rows})
}

// described sets tb.Areas to one entry per area its rows and mounted
// adapter rows are in, keeping a description tb gives and leaving out an
// area an adapter describes, so a test's edited rows pass Derive's area
// rules.
func described(tb *httpwire.Table) *httpwire.Table {
	rows := slices.Clone(tb.Endpoints)
	byAdapter := map[string]bool{}
	for _, u := range tb.Adapters {
		for _, ep := range u.Adapter.Endpoints {
			if slices.Contains(u.Mount, ep.Name) {
				rows = append(rows, ep)
			}
		}
		for _, a := range u.Adapter.Areas {
			byAdapter[a.Name] = true
		}
	}
	given := map[string]string{}
	for _, a := range tb.Areas {
		given[a.Name] = a.Description
	}
	var areas []httpwire.Area
	for _, ep := range rows {
		name, _, _ := strings.Cut(ep.Name, ".")
		if !areaName.MatchString(name) || byAdapter[name] || slices.ContainsFunc(areas, func(a httpwire.Area) bool { return a.Name == name }) {
			continue
		}
		areas = append(areas, httpwire.Area{Name: name, Description: cmp.Or(given[name], "The "+name+" rows.")})
	}
	tb.Areas = areas
	return tb
}

var areaName = regexp.MustCompile(`^[a-z](?:[a-z0-9]|_[a-z0-9])*$`)

// get is a JSON GET row named name at path.
func get(name, path string) httpwire.Endpoint {
	return httpwire.Endpoint{Name: name, Method: http.MethodGet, Path: path}
}

// typ is T's reflect.Type, as a row names its types.
func typ[T any]() reflect.Type { return reflect.TypeFor[T]() }
