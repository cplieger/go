package wiregen_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"regexp"
	"testing"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/sse/v3/feedwire"
	"github.com/cplieger/go/wiregen/v3/testdata/table"
	"github.com/cplieger/go/wiregen/v3/testdata/wireversion/base"
	"github.com/cplieger/go/wiregen/v3/testdata/wireversion/bounded"
	"github.com/cplieger/go/wiregen/v3/testdata/wireversion/commented"
	"github.com/cplieger/go/wiregen/v3/testdata/wireversion/optional"
	"github.com/cplieger/go/wiregen/v3/testdata/wireversion/retyped"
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
		Name: "docs.read", Method: http.MethodGet, Path: "/docs", Summary: "Read the doc", Description: "Reads the doc.",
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

var wireVersionConst = regexp.MustCompile(`export const WIRE_VERSION = "([0-9a-f]{16})";`)

// clientWireVersion is the WIRE_VERSION r's client holds.
func clientWireVersion(t *testing.T, r *testRegistry) string {
	t.Helper()
	m := wireVersionConst.FindStringSubmatch(mustGen(t, r.clientFile))
	if m == nil {
		t.Fatal("the client holds no WIRE_VERSION of 16 lowercase hex")
	}
	return m[1]
}

// TestWireVersionMovesWithTheDocument: the version is a hash of the
// document's bytes, so every edit to them moves it, the text a person reads
// included; a Go doc comment, which the document does not carry, does not.
func TestWireVersionMovesWithTheDocument(t *testing.T) {
	const remediation = "Create the doc first."
	baseVersion := clientWireVersion(t, tableRegistry(t, docTable(t, reflect.TypeFor[base.Doc](), remediation, nil)))
	for _, c := range []struct {
		reg   func(t *testing.T) *testRegistry
		name  string
		stays bool
	}{
		{name: "a field changes type", reg: func(t *testing.T) *testRegistry {
			return tableRegistry(t, docTable(t, reflect.TypeFor[retyped.Doc](), remediation, nil))
		}},
		{name: "a field gains a bound", reg: func(t *testing.T) *testRegistry {
			return tableRegistry(t, docTable(t, reflect.TypeFor[bounded.Doc](), remediation, nil))
		}},
		{name: "a field becomes optional", reg: func(t *testing.T) *testRegistry {
			return tableRegistry(t, docTable(t, reflect.TypeFor[optional.Doc](), remediation, nil))
		}},
		{name: "only doc comments change", stays: true, reg: func(t *testing.T) *testRegistry {
			return tableRegistry(t, docTable(t, reflect.TypeFor[commented.Doc](), remediation, nil))
		}},
		{name: "the row's Summary changes", reg: func(t *testing.T) *testRegistry {
			return tableRegistry(t, docTable(t, reflect.TypeFor[base.Doc](), remediation, func(e *httpwire.Endpoint) { e.Summary = "Fetch the doc" }))
		}},
		{name: "the row's Description changes", reg: func(t *testing.T) *testRegistry {
			return tableRegistry(t, docTable(t, reflect.TypeFor[base.Doc](), remediation, func(e *httpwire.Endpoint) { e.Description = "Answers the doc." }))
		}},
		{name: "a remediation line changes", reg: func(t *testing.T) *testRegistry {
			return tableRegistry(t, docTable(t, reflect.TypeFor[base.Doc](), "Write the doc, then read it.", nil))
		}},
		{name: "OpenAPI.Version changes", reg: func(t *testing.T) *testRegistry {
			r := tableRegistry(t, docTable(t, reflect.TypeFor[base.Doc](), remediation, nil))
			r.OpenAPI.Version = "2.0.0"
			return r
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			v := clientWireVersion(t, c.reg(t))
			if stayed := v == baseVersion; stayed != c.stays {
				t.Errorf("version %s against %s: stayed = %v, want %v", v, baseVersion, stayed, c.stays)
			}
		})
	}
}

func TestFeedExtension(t *testing.T) {
	d := derivedTable(t)
	doc := tableDoc(t, d)
	for _, ep := range tableRows(d) {
		t.Run(ep.Name, func(t *testing.T) {
			feed, has := operationOf(doc, &ep)["x-feed"]
			switch {
			case ep.Feed && jsonOf(t, feed) != jsonOf(t, map[string]any{"version": feedwire.Version}):
				t.Errorf("x-feed = %v, want {version: %d}", feed, feedwire.Version)
			case !ep.Feed && has:
				t.Errorf("a row without the Feed mark has x-feed %v", feed)
			}
		})
	}
	t.Run("the version moves with x-feed alone", func(t *testing.T) {
		raw := mustGen(t, tableRegistry(t, d).openapiFile)
		m := decodeDoc(t, raw)
		feed := obj(operationOf(m, rowNamed(t, d, "events.stream"))["x-feed"])
		if feed == nil {
			t.Fatal("events.stream has no x-feed")
		}
		feed["version"] = feedwire.Version + 1
		rewritten, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		if httpwire.WireVersion(rewritten) == httpwire.WireVersion([]byte(raw)) {
			t.Error("rewriting x-feed.version alone left the wire version unchanged")
		}
	})
}
