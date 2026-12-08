package httpwire

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"

	"github.com/cplieger/go/httpserver/v2"
)

// FieldCodes is the field-code map's codes in the order the TS half's
// SCHEMA_FIELD_CODES lists them.
var FieldCodes = []string{FieldCodeMalformed, FieldCodeRequired, FieldCodeUnknown, FieldCodeEnum, FieldCodeUnion, FieldCodeRange, FieldCodePattern}

// CatalogCodes answers every code c holds, sorted.
func CatalogCodes(c *Catalog) []httpserver.ErrorCode {
	return slices.Sorted(maps.Keys(c.specs))
}

// ServerPreLookup is httpwire's PreLookup classification of httpserver's
// codes.
var ServerPreLookup = serverPreLookup

// SetFlags sets code's NoEffect and PreLookup in c, unchecked.
func SetFlags(c *Catalog, code httpserver.ErrorCode, noEffect, preLookup bool) {
	s := c.specs[code]
	s.NoEffect, s.PreLookup = noEffect, preLookup
	c.specs[code] = s
}

// ParseIfMatch reads v as an IfMatch row's If-Match header.
func ParseIfMatch(v string) (string, bool) {
	r := httptest.NewRequest(http.MethodPut, "/", nil)
	r.Header.Set(headerIfMatch, v)
	t, e := ifMatch(r)
	return t, e == nil
}

// ParseIdempotencyKey reads v as a Keyed row's Idempotency-Key header.
func ParseIdempotencyKey(v string) (string, bool) {
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.Header.Set(headerIdempotencyKey, v)
	key, e := idempotencyKeyOf(r, &Endpoint{Keyed: true})
	return key, e == nil
}

// The package's tests build Keyed rows, which this dev tag refuses.
func init() { keyedServed = true }

// RefuseKeyed is the option for a build whose Keyed rows New refuses, as
// it does an app's.
func RefuseKeyed() Option { return func(o *options) { o.keyed = false } }

// CheckBodyAs answers the refusals the binder's typed stage finds in body
// for a request of type t.
func CheckBodyAs(t reflect.Type, body []byte) []FieldError {
	_, refused, _ := decodeAs(t, body, false)
	return refused
}

// RequestTypeProblems answers every reason Derive refuses t as a request
// part's type.
func RequestTypeProblems(t reflect.Type) []string { return refusalProblems(t, map[reflect.Type]bool{}) }
