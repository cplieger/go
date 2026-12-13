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

// CanonicalPaths refuses, for every request but an authority-form CONNECT, one
// whose escaped path is not the one CanonicalRequestPath returns or holds a
// segment that percent-decodes to "." or "..": 400 non_canonical_path with a
// fixed message through errs (nil: WriteError), recorded as the request's
// refusal. Mount it directly below the Host check and above anything that
// matches on the path; the gates run it themselves. A non-canonical path on an
// SPA or static mount gets the 400 too, where ServeMux would have redirected
// to the cleaned path.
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
// mux matches as a literal segment and RFC 3986 section 5.2.4 removes.
func canonicalPath(escaped string) bool {
	if _, ok := CanonicalRequestPath(escaped); !ok {
		return false
	}
	for seg := range strings.SplitSeq(escaped, "/") {
		for _, d := range encodedDots {
			if strings.EqualFold(seg, d) {
				return false
			}
		}
	}
	return true
}
