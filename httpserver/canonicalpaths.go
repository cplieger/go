package httpserver

import (
	"net/http"
	"strings"

	"github.com/cplieger/go/errcode"
)

const (
	codeNonCanonicalPath errcode.Code = "non_canonical_path"

	msgNonCanonicalPath = "request path is not canonical"
)

// CanonicalPaths answers 400 non_canonical_path, a fixed message through errs
// (nil: WriteError) recorded as the request's refusal, to every request but an
// authority-form CONNECT whose escaped path CanonicalRequestPath reports
// non-canonical or holds a segment that percent-decodes to ".", ".." or a
// string holding "/" or "\". So a path wildcard's value is one segment, or for
// {rest...} one per real "/"; "%252F" decodes once to "%2F" and passes. Mount
// it below the Host check and above anything matching on the path; the gates
// run it themselves. The 400 replaces ServeMux's cleaning redirect on an SPA.
func CanonicalPaths(errs ErrorResponder) Middleware {
	if errs == nil {
		errs = WriteError
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !refusedNonCanonical(w, r, errs) {
				next.ServeHTTP(w, r)
			}
		})
	}
}

// refusedNonCanonical writes CanonicalPaths' refusal of r through errs and
// reports whether it did. Only an authority-form CONNECT (HTTP/2's with no
// :path too) has no path to judge; an origin-form one is judged, because
// ServeMux routes a CONNECT's path uncleaned (net/http server.go, findHandler).
func refusedNonCanonical(w http.ResponseWriter, r *http.Request, errs ErrorResponder) bool {
	if r.Method == http.MethodConnect && r.URL.Path == "" || canonicalPath(r.URL.EscapedPath()) {
		return false
	}
	setRefusal(r.Context(), codeNonCanonicalPath)
	errs(w, r, http.StatusBadRequest, codeNonCanonicalPath, msgNonCanonicalPath)
	return true
}

// encodedDots are the segments holding an escape that decode to "." or "..",
// compared without case.
var encodedDots = [...]string{"%2e", "%2e%2e", ".%2e", "%2e."}

// canonicalPath reports whether ServeMux routes escaped as written, with no
// cleaning redirect, and no segment of it decodes to a dot segment, which the
// mux matches as a literal segment and RFC 3986 section 5.2.4 removes, or to a
// string holding a separator, which the mux hands a wildcard as one value.
func canonicalPath(escaped string) bool {
	if _, ok := CanonicalRequestPath(escaped); !ok {
		return false
	}
	for seg := range strings.SplitSeq(escaped, "/") {
		if escapesSeparator(seg) {
			return false
		}
		for _, d := range encodedDots {
			if equalASCIIFold(seg, d) {
				return false
			}
		}
	}
	return true
}

// escapesSeparator reports whether seg holds "%2F" or "%5C" in either case.
// url.URL.EscapedPath escapes a raw "\" to "%5C", and a "%25" escape is no
// "%", so "%252F" holds neither.
func escapesSeparator(seg string) bool {
	for i := 0; i+2 < len(seg); i++ {
		if seg[i] != '%' {
			continue
		}
		if e := seg[i+1 : i+3]; equalASCIIFold(e, "2f") || equalASCIIFold(e, "5c") {
			return true
		}
	}
	return false
}
