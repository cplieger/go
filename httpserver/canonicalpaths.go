package httpserver

import (
	"net/http"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/urlform"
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
	if urlform.IsCanonicalPath(r.URL) {
		return false
	}
	setRefusal(r.Context(), codeNonCanonicalPath)
	errs(w, r, http.StatusBadRequest, codeNonCanonicalPath, msgNonCanonicalPath)
	return true
}
