package httpwire

import (
	"maps"
	"net/http"
	"net/textproto"
	"slices"
	"strings"
)

// A header map's key names the field http.CanonicalHeaderKey gives, as
// net/http reads a field in any ASCII case: net/http canonicalizes the
// names it parses, but a middleware or a handler can set a map key in
// another case, and a peer reads each such line as the field. A key
// holding a byte no field name may, which CanonicalHeaderKey returns
// unchanged, names none. httpwire reads a field under every key naming it
// and sets one under its canonical key alone.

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

// fieldSent reports whether h has a key naming the field name, one
// holding no value included.
func fieldSent(h http.Header, name string) bool {
	canon := http.CanonicalHeaderKey(name)
	for k := range h {
		if http.CanonicalHeaderKey(k) == canon {
			return true
		}
	}
	return false
}

// setField sets the field name to v alone, under its canonical key, after
// clearFields cleared it.
func setField(h http.Header, name, v string) {
	clearFields(h, []string{http.CanonicalHeaderKey(name)})
	h.Set(name, v)
}

// clearJSONHeaders readies h for httpserver.JSONHeaders, so each field it
// sets goes out once: it clears Content-Type, and every spelling of
// X-Content-Type-Options but the canonical key, whose value JSONHeaders
// keeps, else sets to nosniff.
func clearJSONHeaders(h http.Header) {
	const nosniff = "X-Content-Type-Options"
	kept, ok := h[nosniff]
	clearFields(h, []string{headerContentType, nosniff})
	if ok {
		h[nosniff] = kept
	}
}

// deleteField deletes every key of h naming the field name as a header.
func deleteField(h http.Header, name string) {
	canon := http.CanonicalHeaderKey(name)
	for k := range h {
		if http.CanonicalHeaderKey(k) == canon {
			delete(h, k)
		}
	}
}

// clearFields removes every key of h naming one of fields, canonical
// keys, as a header or as a trailer, and their names from each Trailer
// declaration.
func clearFields(h http.Header, fields []string) {
	for _, name := range fields {
		deleteField(h, name)
	}
	withdrawTrailers(h, fields)
}

// withdrawTrailers removes every key of h naming one of fields, canonical
// keys, as a trailer, and their names from each Trailer declaration,
// keeping the header keys. A trailer is a key under http.TrailerPrefix
// exactly, as net/http sends one.
func withdrawTrailers(h http.Header, fields []string) {
	named := func(k string) bool { return slices.Contains(fields, http.CanonicalHeaderKey(k)) }
	for k, v := range h {
		if name, trailer := strings.CutPrefix(k, http.TrailerPrefix); trailer && named(name) {
			delete(h, k)
		} else if http.CanonicalHeaderKey(k) == "Trailer" {
			h[k] = declaredTrailers(v, named)
		}
	}
}

// declaredTrailers splits and trims a Trailer field's names as net/http's
// server does, ASCII space alone, so a name malformed by any other space
// stays malformed, and keeps those drop does not report.
func declaredTrailers(vs []string, drop func(string) bool) []string {
	var out []string
	for _, v := range vs {
		for name := range strings.SplitSeq(v, ",") {
			if name = textproto.TrimString(name); name != "" && !drop(name) {
				out = append(out, name)
			}
		}
	}
	return out
}
