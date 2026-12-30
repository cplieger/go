// Package wirelink hands package httpwiretest what an httpwire API was built
// with, which httpwire keeps off its exported API. Package httpwire sets the
// functions when it loads; they pass httpwire's own types as any, since this
// package cannot import httpwire.
package wirelink

import (
	"net/http"
	"reflect"

	"github.com/cplieger/go/core/errcode"
)

// Built is what New was given: the guard (httpwire.Guard, nil when none),
// the wire version and the document.
type Built struct {
	Guard   any
	Version string
	Schema  []byte
}

// Ran is the context key under which a request carries an *atomic.Int32 that
// counts how often a row's handler was entered for it.
type Ran struct{}

var (
	// Inspect answers what an *httpwire.API was built with.
	Inspect func(api any) Built
	// OwnerProblems answers every refusal Derive makes of an *httpwire.Owner
	// on its own, the catalog check aside.
	OwnerProblems func(owner any) []error
	// Stub answers an httpwire.Binding New accepts for any *httpwire.Endpoint
	// of its table, whose handler answers internal_error.
	Stub func(ep any) any
	// PageProblem answers the page rule a List row's success body breaks
	// for r's limit, or "" when it keeps them or does not decode as a page.
	PageProblem func(r *http.Request, body []byte) string
	// Script makes h answer the named rows of an *httpwire.API in place of
	// their bindings, for httpwiretest's own tests.
	Script func(api any, h http.Handler, rows ...string)
	// Answer answers each way body breaks the type t it answers as, each
	// path under at: one strict JSON value, decoded strictly into t, held to t's
	// bound methods, with members t lacks admitted.
	Answer func(t reflect.Type, body []byte, at string) []string
	// Unfilled answers the type of an httpwire.Offers that body, an answer
	// of type t, leaves out though it has to hold it, asked saying whether
	// the request asked for a list's; "" for none.
	Unfilled func(t reflect.Type, body []byte, asked bool) string
	// Admitted answers the principal an httpwire.Admission admits, and ok
	// false for a refusal.
	Admitted func(adm any) (principal any, ok bool)
	// SchemeOf answers the name of the scheme an httpwire.Admission admits by.
	SchemeOf func(adm any) string
	// End runs what an httpwire.Admission has to run at the end of its call,
	// for one that no binder gets.
	End func(adm any)
	// BinderOnly reports whether only httpwire's binder answers code, so
	// no guard declares or answers it.
	BinderOnly func(code errcode.Code) bool
	// Findings hands each finding of an *httpwire.Findings to each: its code,
	// its field and the value it closes in one text, and what it rests on. It
	// answers the rule's mistake, "" for none.
	Findings func(findings any, each func(of string, restsOn []string)) (mistake string)
	// Heard is what Admit hears of an *httpwire.Endpoint: the row's name, and
	// whether it is held.
	Heard func(ep any) (row string, holds bool)
	// NullOf answers the T of an httpwire.Null[T], nil for any other type.
	NullOf func(t reflect.Type) reflect.Type
)

// BrokenRule is the message of an invalid_body that a rule of the app answers,
// by which httpwiretest tells it from one of the types.
const BrokenRule = "the request breaks a rule of this app"
