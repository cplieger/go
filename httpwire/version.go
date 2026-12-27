package httpwire

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"
	"strings"

	"github.com/cplieger/go/httpwire/internal/field"
)

// VersionPath is VersionRow's path under the table's Prefix.
const VersionPath = "/version"

// maxVersionPart bounds each number of an APIVersion.
const maxVersionPart = 999_999

// APIVersion is the version of a table's API, which every answer carries as
// Wire-Version. Major grows when a program built for the version before can
// no longer rely on the API, Minor when something is added
// (docs/concepts/wire-version.md); 1.0 is the first.
type APIVersion struct{ Major, Minor int }

// String is v as Wire-Version carries it, such as "3.4".
func (v APIVersion) String() string {
	return strconv.Itoa(v.Major) + "." + strconv.Itoa(v.Minor)
}

// Serves reports whether a program built for version built can rely on a
// server of version v: the same Major, and no lower Minor.
func (v APIVersion) Serves(built APIVersion) bool {
	return v.Major == built.Major && v.Minor >= built.Minor
}

func (v APIVersion) valid() bool {
	return v.Major >= 1 && v.Major <= maxVersionPart && v.Minor >= 0 && v.Minor <= maxVersionPart
}

// ParseAPIVersion reads a version in the one spelling String gives it.
func ParseAPIVersion(s string) (v APIVersion, ok bool) {
	major, minor, _ := strings.Cut(s, ".")
	v.Major, _ = strconv.Atoi(major)
	v.Minor, _ = strconv.Atoi(minor)
	if !v.valid() || v.String() != s {
		return APIVersion{}, false
	}
	return v, true
}

// DocumentDigest is the first 16 lowercase hex characters of the SHA-256 of
// a committed document's bytes, by which WithReference's page names the
// document it was rendered from.
func DocumentDigest(doc []byte) string {
	sum := sha256.Sum256(doc)
	return hex.EncodeToString(sum[:8])
}

// VersionAnswer answers VersionRow.
type VersionAnswer struct {
	// API is the API's version, as Wire-Version carries it.
	API string `json:"api"`
	// App is the app's own version, where the app gives it out
	// (WithAppVersion).
	App string `json:"app,omitempty"`
}

func versionBinding(v VersionAnswer) Binding {
	b := Bind(VersionRow, func(context.Context, NoParts) (VersionAnswer, error) { return v, nil })
	b.version = true
	return b
}

// builtFor answers the version h's Wire-Version lines say the request was
// built for: named is false for none, and ok for a line that is no version
// or names another than the first.
func builtFor(h http.Header) (v APIVersion, named, ok bool) {
	for i, s := range field.Values(h, headerWireVersion) {
		got, valid := ParseAPIVersion(s)
		if !valid || i > 0 && got != v {
			return APIVersion{}, true, false
		}
		v, named = got, true
	}
	return v, named, true
}

// wireCheck refuses a write built for a version this API does not serve.
// A Keyed write must name one; whether it fits is judged after its key's
// lookup (keyed), so a kept answer outlives an update. Another write naming
// none passes.
func (a *API) wireCheck(keyed bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		built, named, ok := builtFor(r.Header)
		switch {
		case !ok:
			a.table.Catalog.WriteError(w, r, &Error{Code: CodeWireMismatch, Message: "Wire-Version must name one version, such as " + a.version.String()})
		case keyed && !named:
			a.table.Catalog.WriteError(w, r, &Error{Code: CodeWireMismatch, Message: "a keyed write must name the version of this API it was built for in Wire-Version"})
		case named && !keyed && !a.version.Serves(built):
			a.misfit(w, r, built)
		default:
			next.ServeHTTP(w, r)
		}
	})
}

func (a *API) misfit(w http.ResponseWriter, r *http.Request, built APIVersion) {
	a.table.Catalog.WriteError(w, r, &Error{
		Code:    CodeWireMismatch,
		Message: "the request was built for version " + built.String() + " of this API, and this server has " + a.version.String() + "; this request did nothing",
	})
}
