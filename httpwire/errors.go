package httpwire

import (
	"reflect"
	"time"

	"github.com/cplieger/go/errcode"
)

// Owner is the error-code table of a package whose sentinels and error
// types a handler may return: each answers its code, or is named in Outside
// or Through with the reason it answers no code of its own.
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
// matched with errors.As, to the code it answers. Exactly one of Err and
// Type is set.
type OwnerCode struct {
	Err  error
	Type reflect.Type
	// Answer, when set, builds the answer from the matched error and the
	// time of the answer; its Code must be the entry's. Nil answers the bare
	// code.
	Answer func(err error, now time.Time) *Error
	Code   errcode.Code
}

// Error is a handler's own refusal. Its Code must be in the row's error
// union; the catalog supplies the status and the remediation.
type Error struct {
	// Upstream is what another service said; the writer cleans and caps it.
	Upstream *Upstream
	Code     errcode.Code
	Message  string
	// Detail is nil or Code's typed detail, a value of exactly the type
	// Code's Spec.Detail names. It is written with every string, member
	// names included, cleaned to one line of at most 512 bytes; one over 100
	// members per object or items per array, depth 8 (the detail is 1) or
	// 4 KiB as RFC 8785 encodes it answers internal_error.
	Detail any
	// Reason is optional machine detail: the code grammar, at most 64 bytes.
	Reason string
	// remediation replaces the catalog's line where the binder completes
	// it for one row.
	remediation string
	// Fields names the refused parts of the request; at most 100 are written.
	Fields []FieldError
	// RetryAfter is the wait before a retry, written as Retry-After; a code
	// whose Spec has a RetryAfter is written with that one instead.
	RetryAfter time.Duration
}

func (e *Error) Error() string {
	if e.Message == "" {
		return string(e.Code)
	}
	return string(e.Code) + ": " + e.Message
}

// Upstream is another service's answer when the app's call to it failed. It
// is untrusted text: no code or remediation depends on it.
//
//nolint:govet // fieldalignment: the declaration order is the wire's member order.
type Upstream struct {
	// Service names the other service in the code grammar ("sonarr").
	Service string `json:"service"`
	// Status is the service's HTTP status; 0, or a value outside 100 to 599,
	// is not written.
	Status int `json:"status,omitempty"`
	// Message is the service's own text, written as one line of at most 512
	// bytes.
	Message string `json:"message"`
}

// FieldError names one refused part of a request: Path is the JSON path
// ("items[1].key") or the query key, Code the field code.
//
//nolint:govet // fieldalignment: the declaration order is the wire's member order.
type FieldError struct {
	Path    string `json:"path"`
	Code    string `json:"code"`
	Message string `json:"message"`
	// Range is set only on a FieldCodeRange refusal.
	Range *FieldRange `json:"range,omitempty"`
}
