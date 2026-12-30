package httpwire

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/httpwire/jsonshape"
)

// CatalogCodes answers every code c holds, sorted.
func CatalogCodes(c *Catalog) []errcode.Code {
	return slices.Sorted(maps.Keys(c.specs))
}

// Revisions are the replay revisions, for a test of an update.
var Revisions = &revisions

// HandlerLibraryCodes are the library codes a handler's refusal keeps.
var HandlerLibraryCodes = handlerLibraryCodes

// ServerPreLookup is httpwire's PreLookup classification of httpserver's
// codes.
var ServerPreLookup = serverPreLookup

// SetFlags sets code's NoEffect and PreLookup in c, unchecked.
func SetFlags(c *Catalog, code errcode.Code, noEffect, preLookup bool) {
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

// CheckBodyAs answers the refusals the binder's typed stage finds in body
// for a request of type t.
func CheckBodyAs(t reflect.Type, body []byte) []errcode.Field {
	_, refused := decodeAs(t, body, jsonshape.SideRead)
	return refused
}

// StrictFaultAs answers the refusal the binder's wire stage finds in body for
// a request of type t, or none.
func StrictFaultAs(t reflect.Type, body []byte) []errcode.Field {
	if f := strictJSON(body, t, jsonshape.SideRead); f != nil {
		return []errcode.Field{*f}
	}
	return nil
}

// CheckAnswerAs answers the refusals the answer check finds in body, held
// to the form encoding/json writes for type t.
func CheckAnswerAs(t reflect.Type, body []byte) []errcode.Field { return answerRefusals(t, body) }

// RequestTypeProblems answers every reason Derive refuses t as a request
// part's type.
func RequestTypeProblems(t reflect.Type) []string { return refusalProblems(t, newVisits()) }

// AnswerTypeProblems answers every reason Derive refuses t as an answer
// type.
func AnswerTypeProblems(t reflect.Type) []string { return answerProblems(t, newVisits()) }

// DecodeBodyAs answers the value the binder's typed stage decodes from body
// for a request of type t, or its refusals.
func DecodeBodyAs(t reflect.Type, body []byte) (any, []errcode.Field) {
	v, refused := decodeAs(t, body, jsonshape.SideRead)
	return v, refused
}

// SetKeyedCaps sets a's caps on Keyed requests in flight, per credential
// and overall, before a serves.
func SetKeyedCaps(a *API, perCred, all int) { a.idem.perCred, a.idem.all = perCred, all }

// SealerOf answers the sealer a's cursors and handles are sealed under.
func SealerOf(a *API) *sealed.Sealer { return a.sealer }

// ForgottenOffers reports whether body, an answer, always has an Offers that
// OffersOf never filled.
func ForgottenOffers(body any) bool { return forgotten(reflect.ValueOf(body)) != nil }

// TypeNames answers how one line names two types that differ.
func TypeNames(got, want reflect.Type) (g, w string) { return typeNames(got, want) }
