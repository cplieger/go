package httpserver

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/cplieger/go/jsonx/v2"
)

// ErrTrailingData is returned by DecodeJSONInto when anything but JSON
// whitespace follows the first value, a second value and garbage alike.
// Callers that map decode errors to a status treat it like any other
// malformed-body error (400).
var ErrTrailingData = errors.New("httpserver: unexpected data after JSON value")

// ErrUnknownField is matched by DecodeJSONInto's error, as is
// jsonx.ErrUnknownField, for an object member that names no field of the
// struct it decodes into, at any depth, as encoding/json's
// DisallowUnknownFields judges it. A map or interface destination has no
// unknown members. The error names no member, so it is safe to log.
var ErrUnknownField = errors.New("httpserver: JSON object member names no field")

// MaxJSONBody is the default maximum JSON request-body size (1 MiB) applied by
// DecodeBody.
const MaxJSONBody int64 = 1 << 20

// LimitBody caps the request body at maxBytes by replacing r.Body with an
// http.MaxBytesReader; call it before reading the body. It writes nothing:
// detect an over-limit body by the *http.MaxBytesError a read returns, the one
// signal that always arrives, and answer it yourself. It hands MaxBytesReader
// the writer at the end of w's Unwrap chain so net/http can also close the
// connection, which a wrapper without Unwrap, RouteTimeout or a writer
// net/http did not make prevents. docs/requests-and-responses.md has the rest.
func LimitBody(w http.ResponseWriter, r *http.Request, maxBytes int64) {
	r.Body = http.MaxBytesReader(baseResponseWriter(w), r.Body, maxBytes)
}

// unwrapWalkLimit bounds the baseResponseWriter walk. Any real chain is a
// handful of wrappers deep; the bound is what makes a writer whose Unwrap
// returns itself (or a cycle of two) terminate instead of spinning. The walk
// deliberately does not compare writers to detect the cycle: == on interface
// values panics when the dynamic type is not comparable, and a middleware
// writer is free to be such a type.
const unwrapWalkLimit = 16

// baseResponseWriter returns the writer at the end of w's Unwrap chain, or the
// last one reached when a wrapper has no Unwrap or returns nil. MaxBytesReader
// signals net/http through an unexported interface only net/http's own writer
// has. The result is only that signal's target, never written through, so no
// wrapper's recording is bypassed.
func baseResponseWriter(w http.ResponseWriter) http.ResponseWriter {
	for range unwrapWalkLimit {
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return w
		}
		inner := u.Unwrap()
		if inner == nil {
			return w
		}
		w = inner
	}
	return w
}

// SetAllow sets the Allow header (RFC 9110 section 10.2.1) to allowed joined
// with ", ", each method token as written, since a method is case-sensitive.
// An empty entry is dropped and an exact duplicate collapsed; no methods sets
// the empty value, "allows no methods". HEAD is not implied by GET: pass
// http.MethodHead when the route serves it.
func SetAllow(w http.ResponseWriter, allowed ...string) {
	w.Header().Set("Allow", allowValue(allowed))
}

// allowValue renders the Allow field value for an advertised method set. The
// single-method case returns the entry unchanged (the RequireMethod path, and
// the reason a one-method Allow value is byte-identical to a hand-set header).
func allowValue(allowed []string) string {
	if len(allowed) == 1 {
		return allowed[0]
	}
	uniq := make([]string, 0, len(allowed))
	for _, m := range allowed {
		if m == "" || slices.Contains(uniq, m) {
			continue
		}
		uniq = append(uniq, m)
	}
	return strings.Join(uniq, ", ")
}

// MethodNotAllowed writes the 405 for a request whose method the route does
// not support: the Allow header set to allowed (see SetAllow) and the standard
// method_not_allowed error response. It serves a route that permits several
// methods, from a route registered to refuse one or a method switch's default
// branch. method_not_allowed carries no NoEffect: the calling handler may
// already have acted.
func MethodNotAllowed(w http.ResponseWriter, r *http.Request, allowed ...string) {
	SetAllow(w, allowed...)
	WriteError(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
}

// RequireMethod reports whether the request method equals method. On a
// mismatch it writes the 405 via MethodNotAllowed, naming method alone, and
// returns false. A route that permits several methods refuses the rest with
// MethodNotAllowed instead, so its Allow header names the whole set. Its 405
// carries no NoEffect, for MethodNotAllowed's reason.
func RequireMethod(w http.ResponseWriter, r *http.Request, method string) bool {
	if r.Method != method {
		MethodNotAllowed(w, r, method)
		return false
	}
	return true
}

// DecodeJSONInto caps the body at maxBytes (LimitBody) and decodes exactly one
// JSON value into v with [jsonx.Unmarshal], writing nothing to w. Its error is
// the *http.MaxBytesError past the cap, io.EOF for an empty or blank body or a
// top-level null into a struct, ErrUnknownField, ErrTrailingData, or one of
// jsonx.Unmarshal's, among them [jsonx.ErrInvalidUTF8], [jsonx.ErrDuplicateKey],
// [jsonx.ErrLimit] and [jsonx.ErrMalformed]; a noncharacter decodes as sent. A
// success replaces *v rather than merging into it, and a number decoded into an
// interface is a json.Number; an error leaves *v untouched.
func DecodeJSONInto(w http.ResponseWriter, r *http.Request, v any, maxBytes int64) error {
	LimitBody(w, r, maxBytes)
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	value := bytes.Trim(data, " \t\r\n")
	if len(value) == 0 || string(value) == "null" && pointsAtStruct(v) {
		return io.EOF
	}
	// len(data) as jsonx's byte bound leaves the transport cap the only one.
	lim := jsonx.Limits{MaxBytes: len(data), RefuseUnknownFields: true}
	if err := jsonx.Unmarshal(data, v, lim); err != nil {
		switch {
		case errors.Is(err, jsonx.ErrTrailingData):
			return ErrTrailingData
		case errors.Is(err, jsonx.ErrUnknownField):
			return fmt.Errorf("%w: %w", ErrUnknownField, jsonx.ErrUnknownField)
		}
		return err
	}
	return nil
}

// pointsAtStruct reports a non-nil pointer v whose pointer chain ends at a
// struct. seen stops a pointer type that points at itself.
func pointsAtStruct(v any) bool {
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return false
	}
	t := rv.Type().Elem()
	for seen := map[reflect.Type]bool{}; t.Kind() == reflect.Pointer && !seen[t]; t = t.Elem() {
		seen[t] = true
	}
	return t.Kind() == reflect.Struct
}

// DecodeBody is DecodeJSONInto at MaxJSONBody with a coded 400: on any
// failure, an oversized body, an empty one and an unknown member included, it
// writes a 400 error response (code "bad_request") carrying errMsg and returns
// false; on success it returns true. bad_request carries no NoEffect: the
// calling handler may already have acted before it decodes.
func DecodeBody(w http.ResponseWriter, r *http.Request, v any, errMsg string) bool {
	if err := DecodeJSONInto(w, r, v, MaxJSONBody); err != nil {
		WriteError(w, r, http.StatusBadRequest, "bad_request", errMsg)
		return false
	}
	return true
}
