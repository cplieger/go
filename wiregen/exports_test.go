package wiregen_test

import (
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sse/v3/feedwire"
	"github.com/cplieger/go/wiregen/v3/testdata/table"
	"github.com/cplieger/go/wiregen/v3/testdata/wireversion/base"
)

// The expected values here come from the fixture table, its catalog's
// Lookup, httpwire.WireVersion and feedwire.Version, never from wiregen's
// output.

// docTable is a one-row table answering resp, its row's code carrying
// remediation.
func docTable(t *testing.T, resp reflect.Type, remediation string, edit func(*httpwire.Endpoint)) *httpwire.Table {
	t.Helper()
	c, err := httpwire.NewCatalog(map[errcode.Code]httpwire.Spec{"doc_missing": {Status: http.StatusNotFound, Remediation: remediation}})
	if err != nil {
		t.Fatal(err)
	}
	row := httpwire.Endpoint{
		Name: "docs.get", Method: http.MethodGet, Path: "/docs", Summary: "Read the doc", Description: "Reads the doc.",
		Response: resp, Access: httpwire.Access{Class: httpwire.Public}, Codes: []errcode.Code{"doc_missing"},
	}
	if edit != nil {
		edit(&row)
	}
	d, err := httpwire.Derive(described(&httpwire.Table{Catalog: c, Prefix: "/api", Endpoints: []httpwire.Endpoint{row}}), table.GuardCodes)
	if err != nil {
		t.Fatalf("Derive: %v", err)
	}
	return d
}

var wireVersionConst = regexp.MustCompile(`export const WIRE_VERSION = "([0-9.]+)";`)

// clientWireVersion is the WIRE_VERSION r's client holds.
func clientWireVersion(t *testing.T, r *testRegistry) string {
	t.Helper()
	m := wireVersionConst.FindStringSubmatch(mustGen(t, r.clientFile))
	if m == nil {
		t.Fatal("the client holds no WIRE_VERSION of 16 lowercase hex")
	}
	return m[1]
}

// The version is the table's, in the document and in the client.
func TestWireVersionIsTheTables(t *testing.T) {
	const remediation = "Create the doc first."
	of := func(edit func(*httpwire.Table)) string {
		d := *docTable(t, reflect.TypeFor[base.Doc](), remediation, nil)
		edit(&d)
		derived, err := httpwire.Derive(&d, table.GuardCodes)
		if err != nil {
			t.Fatal(err)
		}
		r := tableRegistry(t, derived)
		doc := decodeDoc(t, mustGen(t, r.openapiFile))
		v := clientWireVersion(t, r)
		if got := obj(doc["info"])["version"]; got != v {
			t.Errorf("the document's version is %v, the client's %s", got, v)
		}
		return v
	}
	if got := of(func(*httpwire.Table) {}); got != "1.0" {
		t.Errorf("a table that names no version has %s, want 1.0", got)
	}
	if got := of(func(d *httpwire.Table) { d.Version = httpwire.APIVersion{Major: 3, Minor: 4} }); got != "3.4" {
		t.Errorf("a table of version 3.4 has %s", got)
	}
}

func TestFeedExtension(t *testing.T) {
	d := derivedTable(t)
	doc := tableDoc(t, d)
	kinds := map[string]string{}
	for _, k := range d.Kinds {
		kinds[k.Name] = k.Source
	}
	logged := []string{}
	for _, s := range d.Sources {
		if s.Log {
			logged = append(logged, s.Name)
		}
	}
	slices.Sort(logged)
	want := jsonOf(t, map[string]any{"version": feedwire.Version, "kinds": kinds, "logged": logged})
	for _, ep := range tableRows(d) {
		t.Run(ep.Name, func(t *testing.T) {
			feed, has := operationOf(doc, &ep)["x-feed"]
			switch {
			case ep.Feed && jsonOf(t, feed) != want:
				t.Errorf("x-feed = %v, want %s", feed, want)
			case !ep.Feed && has:
				t.Errorf("a row without the Feed mark has x-feed %v", feed)
			}
		})
	}
}
