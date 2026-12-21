package httpwire

import (
	"reflect"
	"time"

	"github.com/cplieger/go/errcode"
)

// Owner is the error-code table of a package whose sentinels and error
// types a handler may return: each answers its code, or is named in Outside
// or Through with the reason it answers no code of its own. An entry's code
// describes only the call that returned the matched error, and a NoEffect
// code tells the client the request changed nothing. So a handler returns an
// owner's error unchanged only when nothing earlier in the request had an
// effect; after a write has committed, it answers its own code.
type Owner struct {
	// Sentinels holds every exported Err* variable the owner package
	// declares, by name; httpwiretest.Sentinels holds it to the source.
	Sentinels map[string]error
	// Types holds every exported error type the owner package declares, by
	// type name, each the type errors.As finds (a pointer type when its
	// Error method has a pointer receiver); httpwiretest.Sentinels holds it
	// to the source.
	Types map[string]reflect.Type
	// Outside names a sentinel that is handled inside the package, with why.
	Outside map[string]string
	// Through names a type of Types whose code depends on the sentinel it
	// wraps, with why: it is answered through those sentinels' entries.
	Through map[string]string
	Name    string
	// Codes is matched in order: the first match answers.
	Codes []OwnerCode
}

// OwnerCode maps one sentinel, matched with errors.Is, or one error type,
// matched with errors.As, to the code it answers, never a 401, which only
// the guard's Admit answers. Exactly one of Err and Type is set.
type OwnerCode struct {
	Err  error
	Type reflect.Type
	// Answer, when set, builds the answer from the handler's error as
	// returned for an Err entry, or the value errors.As found for a Type
	// entry, and the time of the answer. docs/binder.md "Answers and errors"
	// says how its code is checked, what reaches the writer and what an entry
	// with no Answer answers.
	Answer func(err error, now time.Time) *Error
	Code   errcode.Code
}

// Error is a handler's own refusal. Its Code must be in the row's error
// union; the catalog supplies the status and the remediation. No member
// carries another service's text: a handler words what it checked itself.
type Error struct {
	// Upstream names the other service behind a failure; the writer checks
	// it.
	Upstream *Upstream
	Code     errcode.Code
	Message  string
	// Detail is nil or Code's typed detail, a value of exactly the type
	// Code's Spec.Detail names, held to the writer's rules (docs/binder.md
	// "Answers and errors").
	Detail any
	// Reason is optional machine detail: the code grammar, at most 64 bytes.
	Reason string
	// remediation replaces the catalog's line where the binder completes
	// it for one row.
	remediation string
	// Fields names the refused parts of the request, each a fact the writer
	// checks and words itself (docs/binder.md "Answers and errors").
	Fields []errcode.Field
	// RetryAfter is the wait before a retry; docs/binder.md "Answers and
	// errors" says when the writer sends it and what stands in for it.
	RetryAfter time.Duration
}

func (e *Error) Error() string {
	if e.Message == "" {
		return string(e.Code)
	}
	return string(e.Code) + ": " + e.Message
}

// Upstream names the other service behind a failure of the app's call to
// it and the HTTP status it answered, never that service's text.
type Upstream struct {
	// Service names the other service in the code grammar ("sonarr").
	Service string `json:"service"`
	// Status is the service's HTTP status; 0, or a value outside 100 to 599,
	// is not written.
	Status int `json:"status,omitempty"`
}

// ActionUnresolved is action_unresolved's detail: a press refused because
// an earlier act on the same object has no settled outcome yet. A handler
// answers it with Error.RetryAfter set to the time left in the act's bound,
// or zero when it has none.
//
//nolint:govet // fieldalignment: the declaration order is the wire's member order.
type ActionUnresolved struct {
	// ActionID names the row that holds the unresolved act's state.
	ActionID string `json:"action_id"`
	// Since is when the press the row waits on was made.
	Since time.Time `json:"since"`
}
