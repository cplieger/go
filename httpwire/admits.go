package httpwire

import (
	"net/http"
	"strings"

	"github.com/cplieger/go/httpwire/internal/field"
)

// AdmittedBy is the name of the adapter whose own handler decides who may
// call ep (AdapterUse.Admits), or "" for a row the table's Guard decides.
func (t *Table) AdmittedBy(ep *Endpoint) string {
	if ep.Adapter == "" {
		return ""
	}
	for i := range t.Adapters {
		if u := &t.Adapters[i]; u.Admits && u.Adapter != nil && u.Adapter.Name == ep.Adapter {
			return ep.Adapter
		}
	}
	return ""
}

// admitted refuses, on a row its adapter admits, each part for which the
// binder would have to read the request or know who calls.
func (c *tableChecker) admitted(ep *Endpoint, at string) {
	if c.t.AdmittedBy(ep) == "" {
		return
	}
	for _, p := range []struct {
		set  bool
		name string
	}{
		{ep.Kind == Raw, "Kind Raw"},
		{ep.Kind == Stream, "Kind Stream"},
		{ep.Keyed, "Keyed"},
		{ep.Held, "Held"},
		{ep.IfMatch, "IfMatch"},
		{ep.List, "List"},
		{ep.Conditional, "Conditional"},
		{len(ep.Changes) > 0, "Changes"},
		{len(ep.PersonActions) > 0, "PersonActions"},
		{len(ep.RequestTypes) > 0, "RequestTypes"},
		{len(ep.Owners) > 0, "Owners"},
	} {
		if p.set {
			c.fail("%s: %s is set, which the binder acts on, and it hands this row's requests to the adapter's own handler unread", at, p.name)
		}
	}
}

// handOver gives ep's handler the request as it reached the API: whole and
// with no principal, since that handler decides who may call. Its answer is
// held as a producer's is.
func (a *API) handOver(ep *Endpoint, b *Binding) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		aw := rowWriter(w)
		aw.route(a, r, ep)
		defer a.recoverRow(aw)
		a.runOwn(aw, r, b)
	})
}

// ExpectAccount says that r is answered for the session with this account
// hint, or with "" for an API key, and refuses with account_mismatch a
// request built for another account: its Account-Expect names one, or a
// session's write names none. Every later answer to r carries the hint as
// its Account-Hint, a refusal and a 500 included, so a handler gives it only
// for a credential r carried and the handler verified. A handler bound with
// BindHandler calls it before it acts on a session or a key; the binder
// does it on every other row. It panics on a hint that is neither "" nor
// 128 bits of base64url.
func ExpectAccount(r *http.Request, hint string) *Error {
	if hint != "" && !isAccountHint(hint) {
		panic("httpwire: ExpectAccount needs a 128-bit base64url hint, or \"\" for an API key")
	}
	hintOf(r).resolve(hint)
	if !expectsAccount(r.Header, hint, hint != "" && isWrite(r.Method)) {
		return accountMismatch()
	}
	return nil
}

// expectsAccount reports whether h's Account-Expect passes for the session
// with this account hint, "" for no session: it names that hint alone, or
// is absent where none is required.
func expectsAccount(h http.Header, hint string, required bool) bool {
	vs := field.Values(h, headerAccountExpect)
	if len(vs) == 0 {
		return !required
	}
	got, ok := parseSFString(strings.Trim(vs[0], " \t"))
	return ok && len(vs) == 1 && hint != "" && got == hint
}

func accountMismatch() *Error {
	return &Error{Code: CodeAccountMismatch, Message: "the request was built for another account than the one signed in"}
}
