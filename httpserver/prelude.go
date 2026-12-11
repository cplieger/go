package httpserver

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/cplieger/go/jsonx"
)

// ErrTrailingData is returned by DecodeJSONInto when anything but JSON
// whitespace follows the first value, a second value and garbage alike.
// Callers that map decode errors to a status treat it like any other
// malformed-body error (400).
var ErrTrailingData = errors.New("httpserver: unexpected data after JSON value")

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
// branch.
func MethodNotAllowed(w http.ResponseWriter, r *http.Request, allowed ...string) {
	SetAllow(w, allowed...)
	WriteError(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
}

// RequireMethod reports whether the request method equals method. On a
// mismatch it writes the 405 via MethodNotAllowed, naming method alone, and
// returns false. A route that permits several methods refuses the rest with
// MethodNotAllowed instead, so its Allow header names the whole set.
func RequireMethod(w http.ResponseWriter, r *http.Request, method string) bool {
	if r.Method != method {
		MethodNotAllowed(w, r, method)
		return false
	}
	return true
}

// DecodeJSONInto caps the body at maxBytes (LimitBody) and decodes exactly one
// JSON value into v with [jsonx.Unmarshal], writing nothing to w. Its error is
// the *http.MaxBytesError past the cap, io.EOF for an empty or blank body,
// ErrTrailingData for anything after the value, or jsonx.Unmarshal's own, among
// them [jsonx.ErrInvalidUTF8] (invalid UTF-8, a lone surrogate, a noncharacter),
// [jsonx.ErrDuplicateKey], [jsonx.ErrLimit] and [jsonx.ErrMalformed]. A success
// replaces *v rather than merging into it, and a number decoded into an
// interface is a json.Number; an error leaves *v untouched.
func DecodeJSONInto(w http.ResponseWriter, r *http.Request, v any, maxBytes int64) error {
	LimitBody(w, r, maxBytes)
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	if len(bytes.Trim(data, " \t\r\n")) == 0 {
		return io.EOF
	}
	// len(data) as jsonx's byte bound leaves the transport cap the only one.
	lim := jsonx.Limits{MaxBytes: len(data), RefuseNoncharacters: true}
	if err := jsonx.Unmarshal(data, v, lim); err != nil {
		if errors.Is(err, jsonx.ErrTrailingData) {
			return ErrTrailingData
		}
		return err
	}
	return nil
}

// DecodeBody is DecodeJSONInto at MaxJSONBody with a coded 400: on any
// failure, an oversized body and an empty one included, it writes a 400 error
// response (code "bad_request") carrying errMsg and returns false; on success
// it returns true.
func DecodeBody(w http.ResponseWriter, r *http.Request, v any, errMsg string) bool {
	if err := DecodeJSONInto(w, r, v, MaxJSONBody); err != nil {
		WriteError(w, r, http.StatusBadRequest, "bad_request", errMsg)
		return false
	}
	return true
}
