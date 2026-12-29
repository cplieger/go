package httpwire_test

import (
	"cmp"
	"encoding/json"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
)

func envelopeEqual(a, b httpwire.Envelope) bool {
	if (a.Upstream == nil) != (b.Upstream == nil) || a.Upstream != nil && *a.Upstream != *b.Upstream {
		return false
	}
	return a.Code == b.Code && a.Message == b.Message && a.Remediation == b.Remediation &&
		a.Reason == b.Reason && a.RequestID == b.RequestID && a.RetryAfterMS == b.RetryAfterMS &&
		slices.EqualFunc(a.Fields, b.Fields, fieldEqual) && sameDetail(a.Detail, b.Detail)
}

// sameDetail reports whether a and b are both absent or one JSON value.
func sameDetail(a, b json.RawMessage) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y)
}

// jsonSame reports whether a is the JSON value want spells; a want that is
// no JSON fails the test.
func jsonSame(t *testing.T, a, want []byte) bool {
	t.Helper()
	var x, y any
	if err := json.Unmarshal(a, &x); err != nil {
		return false
	}
	if err := json.Unmarshal(want, &y); err != nil {
		t.Fatalf("a want that is no JSON: %s", want)
	}
	return reflect.DeepEqual(x, y)
}

// fieldEqual compares two envelope fields by value, their ranges included.
func fieldEqual(a, b httpwire.EnvelopeField) bool {
	if (a.Range == nil) != (b.Range == nil) || a.Range != nil && !rangeEqual(*a.Range, *b.Range) {
		return false
	}
	return a.Path == b.Path && a.Code == b.Code && a.Message == b.Message
}

func rangeEqual(a, b httpwire.EnvelopeRange) bool {
	same := func(x, y *int64) bool { return x == nil && y == nil || x != nil && y != nil && *x == *y }
	return a.Of == b.Of && same(a.Min, b.Min) && same(a.Max, b.Max)
}

// newCatalog is NewCatalog(sets...), failing t on a refusal.
func newCatalog(t testing.TB, sets ...map[errcode.Code]httpwire.Spec) *httpwire.Catalog {
	t.Helper()
	c, err := httpwire.NewCatalog(sets...)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// builtins is the catalog of only httpwire's and httpserver's codes, for a
// table built outside a test; a catalog never changes, so one is shared.
var builtins = mustCatalog()

// mustCatalog is NewCatalog(sets...), panicking on a refusal, for a table
// built where no test is in scope.
func mustCatalog(sets ...map[errcode.Code]httpwire.Spec) *httpwire.Catalog {
	c, err := httpwire.NewCatalog(sets...)
	if err != nil {
		panic(err)
	}
	return c
}

// builtinSpec is a built-in code's entry with remediation words and detail
// type, for an app giving that code its own.
func builtinSpec(code errcode.Code, words string, detail reflect.Type) httpwire.Spec {
	s, _ := builtins.Lookup(code)
	return httpwire.Spec{Status: s.Status, Remediation: words, NoEffect: s.NoEffect, PreLookup: builtins.PreLookup(code), Detail: detail}
}

// described sets tb.Areas to one entry per area its own and its mounted
// adapter rows are in that no adapter describes, keeping each description
// tb gives, for a test whose subject is not the area rules (TestAreas).
func described(tb *httpwire.Table) *httpwire.Table {
	if tb == nil {
		return nil
	}
	rows := slices.Clone(tb.Endpoints)
	byAdapter := map[string]bool{}
	for _, u := range tb.Adapters {
		if u.Adapter == nil {
			continue
		}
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
