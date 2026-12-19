// Package field is the one rule package httpwire and package httpwiretest
// apply to a header map. A key names the field http.CanonicalHeaderKey
// gives, as a peer reads a field line in any ASCII case: net/http's parser
// canonicalizes the names it reads, but a middleware or a handler can set a
// key in another case. A key holding a byte no field name may, such as one
// under http.TrailerPrefix, names none and stays as it is.
//
// httpwire canonicalizes a request's map once it has admitted it, and an
// answer's where it takes the answer over, at its final status and again
// before each batch of its own writes: a read or write under the canonical
// key right after one of those passes sees and replaces every spelling set
// before it, as a peer would read them.
package field

import (
	"net/http"
	"slices"
)

// Canonicalize merges, in place, every key of h that names a field under
// another spelling into the field's canonical key: the canonical key's
// values first, then the other spellings' in key order. A key holding no
// value leaves the canonical key present. A map with no such key costs one
// walk and no allocation.
func Canonicalize(h http.Header) {
	var aliases []string
	for k := range h {
		if http.CanonicalHeaderKey(k) != k {
			aliases = append(aliases, k)
		}
	}
	slices.Sort(aliases)
	for _, k := range aliases {
		c := http.CanonicalHeaderKey(k)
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
