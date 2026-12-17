// Package field is the one rule package httpwire and package httpwiretest
// apply to a header map. A key names the field http.CanonicalHeaderKey
// gives, as a peer reads a field line in any ASCII case: net/http's parser
// canonicalizes the names it reads, but a middleware or a handler can set a
// key in another case. A key holding a byte no field name may names none
// and stays as it is. A trailer is a key under http.TrailerPrefix exactly,
// as net/http sends one, and names the field its suffix names.
//
// httpwire canonicalizes a map where it takes it over, the request after
// admission and an answer before each batch of its own writes and at its
// final status, so every later read and write is a plain one under the
// canonical key.
package field

import (
	"net/http"
	"net/textproto"
	"slices"
	"strings"
)

// key is k's canonical key: a trailer key keeps its prefix and
// canonicalizes the name after it.
func key(k string) string {
	if name, ok := strings.CutPrefix(k, http.TrailerPrefix); ok {
		if c := http.CanonicalHeaderKey(name); c != name {
			return http.TrailerPrefix + c
		}
		return k
	}
	return http.CanonicalHeaderKey(k)
}

// Canonicalize merges, in place, every key of h that names a field under
// another spelling into the field's canonical key: the canonical key's
// values first, then the other spellings' in key order. A key holding no
// value leaves the canonical key present. A map with no such key costs one
// walk and no allocation.
func Canonicalize(h http.Header) {
	var aliases []string
	for k := range h {
		if key(k) != k {
			aliases = append(aliases, k)
		}
	}
	slices.Sort(aliases)
	for _, k := range aliases {
		c := key(k)
		h[c] = append(slices.Clip(h[c]), h[k]...)
		delete(h, k)
	}
}

// Values is every value of the field name in h under any key naming it, in
// the order Canonicalize would merge them, leaving h as it is. The answer
// may share h's slice: a caller only reads it.
func Values(h http.Header, name string) []string {
	c := http.CanonicalHeaderKey(name)
	var aliases []string
	for k := range h {
		if k != c && http.CanonicalHeaderKey(k) == c {
			aliases = append(aliases, k)
		}
	}
	if len(aliases) == 0 {
		return h[c]
	}
	slices.Sort(aliases)
	out := slices.Clone(h[c])
	for _, k := range aliases {
		out = append(out, h[k]...)
	}
	return out
}

// Given reports whether h holds a value of the field name that is not
// empty, under any key naming it.
func Given(h http.Header, name string) bool {
	return slices.ContainsFunc(Values(h, name), func(v string) bool { return v != "" })
}

// Delete deletes every key of h naming the field name as a header, so a
// value set after it is the field's one.
func Delete(h http.Header, name string) {
	c := http.CanonicalHeaderKey(name)
	for k := range h {
		if http.CanonicalHeaderKey(k) == c {
			delete(h, k)
		}
	}
}

// framing are the fields no trailer carries, since they frame the answer
// (RFC 9110 section 6.5.1): net/http's client refuses an answer that
// declares one of them a trailer, Trailer itself included.
var framing = []string{"Content-Length", "Transfer-Encoding", "Trailer"}

// Untrail removes from h, a canonical map, every trailer naming one of
// names or a framing field: its trailer key, and its name in the Trailer
// declaration, which it splits on commas and trims with
// textproto.TrimString, as net/http's server reads one. The header keys
// stay.
func Untrail(h http.Header, names ...string) {
	drop := func(name string) bool {
		name = http.CanonicalHeaderKey(name)
		named := func(n string) bool { return http.CanonicalHeaderKey(n) == name }
		return slices.ContainsFunc(names, named) || slices.Contains(framing, name)
	}
	for k := range h {
		if name, ok := strings.CutPrefix(k, http.TrailerPrefix); ok && drop(name) {
			delete(h, k)
		}
	}
	vs, ok := h["Trailer"]
	if !ok {
		return
	}
	var kept []string
	for _, v := range vs {
		for name := range strings.SplitSeq(v, ",") {
			if name = textproto.TrimString(name); name != "" && !drop(name) {
				kept = append(kept, name)
			}
		}
	}
	h["Trailer"] = kept
}
