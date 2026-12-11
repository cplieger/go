package httpserver

import "path"

// CanonicalRequestPath returns the path http.ServeMux will route p as, which
// is path.Clean with a non-root trailing slash put back (net/http's
// cleanPath), and reports whether p already is it. Pass r.URL.EscapedPath() to
// match the mux exactly; the decoded r.URL.Path also flags an encoded dot
// segment. It does not see the route table's trailing-slash redirect, and
// net/http never cleans a CONNECT path. An empty p returns "/" and false, and
// an unrooted p is never canonical. docs/requests-and-responses.md has the
// rest.
func CanonicalRequestPath(p string) (clean string, canonical bool) {
	if p == "" {
		return "/", false
	}
	rooted := p
	if rooted[0] != '/' {
		rooted = "/" + rooted
	}
	clean = path.Clean(rooted)
	// path.Clean drops a trailing slash (except at the root) and net/http puts
	// it back. That is load-bearing rather than cosmetic: ServeMux matches a
	// subtree pattern on the trailing-slash form, so folding it away here would
	// report a path the mux routes as one it rewrites, and a caller refusing on
	// that verdict would answer its own routes with a refusal.
	if rooted[len(rooted)-1] == '/' && clean != "/" {
		clean += "/"
	}
	return clean, clean == p
}
