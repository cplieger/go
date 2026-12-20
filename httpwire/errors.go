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
	// Answer, when set, builds the answer from the matched error and the
	// time of the answer; its Code must be the entry's, and for a refusal
	// the binder issued, such as RequirePerson's, the code the binder
	// issued must be, and the row then sends the binder's copy. Nil
	// answers the code with the
	// sentinel's own text as its message for an Err entry, and with no
	// message but the fields of an errcode.FieldErrors the matched value is
	// or wraps for a Type entry.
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
	// Code's Spec.Detail names. It is written with every string, member
	// names included, cleaned to one line of at most 512 bytes; one over 100
	// members per object or items per array, depth 8 (the detail is 1) or
	// 4 KiB as RFC 8785 encodes it answers a failure, logged (WriteError).
	Detail any
	// Reason is optional machine detail: the code grammar, at most 64 bytes.
	Reason string
	// remediation replaces the catalog's line where the binder completes
	// it for one row.
	remediation string
	// Fields names the refused parts of the request, each a fact the writer
	// holds to errcode's rules and words itself: a field errcode.Field.Valid
	// refuses, or whose code is neither one of FieldCodes nor a code of the
	// row's union, answers a failure, logged (WriteError). At most 100 are
	// written.
	Fields []errcode.Field
	// RetryAfter is the wait before a retry, written as Retry-After and
	// retry_after_ms; with none, or a negative one, which is logged, the
	// answer carries its code's default wait (Spec.RetryAfter). An
	// internal_error answer carries no wait and never reads it.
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
