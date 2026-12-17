package httpwiretest

import (
	"maps"
	"net/http"
	"slices"
)

// A header map's key names the field http.CanonicalHeaderKey gives, as
// the binder reads a field in any ASCII case, so the checks read a field
// under every key naming it and judge the header an answer sent.

// fieldValues is every value of the field name under every key of h
// naming it, the canonical key's first, then the others' in key order.
func fieldValues(h http.Header, name string) []string {
	canon := http.CanonicalHeaderKey(name)
	out := slices.Clone(h[canon])
	for _, k := range slices.Sorted(maps.Keys(h)) {
		if k != canon && http.CanonicalHeaderKey(k) == canon {
			out = append(out, h[k]...)
		}
	}
	return out
}

// fieldValue is the first of fieldValues, or "" for none.
func fieldValue(h http.Header, name string) string {
	if vs := fieldValues(h, name); len(vs) > 0 {
		return vs[0]
	}
	return ""
}

// fieldGiven reports whether h holds a value of the field name that is
// not empty, under any key naming it.
func fieldGiven(h http.Header, name string) bool {
	return slices.ContainsFunc(fieldValues(h, name), func(v string) bool { return v != "" })
}

// deleteField deletes every key of h naming the field name.
func deleteField(h http.Header, name string) {
	canon := http.CanonicalHeaderKey(name)
	for k := range h {
		if http.CanonicalHeaderKey(k) == canon {
			delete(h, k)
		}
	}
}

// sent is the header the answer went out with, as its status was written.
func (a answer) sent() http.Header { return a.rec.Result().Header }
