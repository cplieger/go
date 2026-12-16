package httpserver

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/cplieger/go/errcode"
)

const (
	codeNonCanonicalPath errcode.Code = "non_canonical_path"

	msgNonCanonicalPath = "request path is not canonical"
)

// CanonicalPaths refuses, for every request but an authority-form CONNECT,
// one whose path Go rebuilds before ServeMux routes it, CanonicalRequestPath
// reports non-canonical, or with a segment percent-decoding to ".", "..", or
// a string holding "/" or "\": 400 non_canonical_path, a fixed message through
// errs (nil: WriteError), recorded as the request's refusal. So a wildcard's
// value is one segment and {rest...} splits only at real slashes. Mount it
// below the Host check and above any path match or rewrite; the gates run it
// themselves.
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
	if r.Method == http.MethodConnect && r.URL.Path == "" {
		return false
	}
	if escaped, ok := routedAsSent(r.URL); ok && canonicalPath(escaped) {
		return false
	}
	setRefusal(r.Context(), codeNonCanonicalPath)
	errs(w, r, http.StatusBadRequest, codeNonCanonicalPath, msgNonCanonicalPath)
	return true
}

// routedAsSent returns u's escaped path, the one ServeMux routes, and reports
// whether it is the path the request spelled. An empty RawPath means the
// request spelled the path as EscapedPath does. A RawPath holding a byte a URI
// path may not hold, such as "{", "|" or a non-ASCII byte, makes EscapedPath
// re-escape the decoded Path instead, so a "%2F" beside it would reach the
// mux, and canonicalPath, as a real "/".
func routedAsSent(u *url.URL) (escaped string, ok bool) {
	escaped = u.EscapedPath()
	return escaped, u.RawPath == "" || u.RawPath == escaped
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

// escapesSeparator reports whether seg holds %2F or %5C, either case.
// EscapedPath writes a raw "\" as %5C. In "%252F" the escape is %25 and
// "2F" is literal, so it passes.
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
