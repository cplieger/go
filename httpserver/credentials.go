package httpserver

import (
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/cplieger/go/core/textsafe"
)

// CredentialNames is what a gate counts as a credential besides an
// Authorization header. Names compare exactly, case included.
type CredentialNames struct {
	Cookies     []string // the cookie names this app sets; CrossOrigin's credential cookies
	QueryParams []string // every query parameter name any route takes as a credential
	EveryWrite  bool     // a browser attaches another credential to this app's writes by itself
}

// carriesCredential reports whether r has an Authorization header, one of the
// app's cookies or one of its credential query parameters.
func carriesCredential(r *http.Request, n CredentialNames) bool {
	if _, ok := r.Header["Authorization"]; ok {
		return true
	}
	return cookieCarriesCredential(r.Header, n.Cookies) || queryCarriesCredential(r.URL.RawQuery, n.QueryParams)
}

// keyAlone reports whether r's one credential is a key in Authorization: Bearer.
func keyAlone(r *http.Request, n CredentialNames) bool {
	fields := r.Header["Authorization"]
	if len(fields) != 1 {
		return false
	}
	scheme, key, _ := strings.Cut(fields[0], " ")
	return strings.EqualFold(scheme, "Bearer") && strings.TrimSpace(key) != "" &&
		!cookieCarriesCredential(r.Header, n.Cookies) && !queryCarriesCredential(r.URL.RawQuery, n.QueryParams)
}

// queryCarriesCredential scans the raw query's field names, never a value.
// It does not use url.ParseQuery, which skips a field whose value does not
// decode; a name that does not decode counts as a credential, since it cannot
// be proved not to be one.
func queryCarriesCredential(raw string, names []string) bool {
	for field := range strings.FieldsFuncSeq(raw, func(r rune) bool { return r == '&' || r == ';' }) {
		name, _, _ := strings.Cut(field, "=")
		decoded, err := url.QueryUnescape(name)
		if err != nil || slices.Contains(names, decoded) {
			return true
		}
	}
	return false
}

// cookieCarriesCredential scans every Cookie field's names, never a value,
// with no pair limit. It does not use the standard cookie parser, which drops
// a cookie whose value does not parse and every cookie past 3000 pairs; a part
// with no "=" or a name that is not a token counts as a credential.
func cookieCarriesCredential(h http.Header, names []string) bool {
	for _, field := range h["Cookie"] {
		for part := range strings.SplitSeq(field, ";") {
			part = strings.Trim(part, " \t")
			if part == "" {
				continue
			}
			name, _, ok := strings.Cut(part, "=")
			name = strings.Trim(name, " \t")
			if !ok || !textsafe.IsToken(name) || slices.Contains(names, name) {
				return true
			}
		}
	}
	return false
}
