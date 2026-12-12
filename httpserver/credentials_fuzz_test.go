package httpserver

import (
	"net/http"
	"net/url"
	"testing"
)

// Every configured name the standard query parser finds, the scanner finds.
func FuzzQueryCredentialNames(f *testing.F) {
	f.Add("token=x", "token")
	f.Add("a=1&%74oken=%zz", "token")
	f.Add("to+ken=1", "to ken")
	f.Add("a=1&b=2", "b")
	f.Fuzz(func(t *testing.T, raw, name string) {
		q, _ := url.ParseQuery(raw)
		if _, ok := q[name]; ok && !queryCarriesCredential(raw, []string{name}) {
			t.Errorf("url.ParseQuery(%q) finds %q, the scanner does not", raw, name)
		}
	})
}

// Every configured name the standard cookie parser finds, the scanner finds.
func FuzzCookieCredentialNames(f *testing.F) {
	f.Add("session=x", "", "session")
	f.Add("a=1; session=\"v\"", "csrf=2", "csrf")
	f.Add(" session = x ", "", "session")
	f.Fuzz(func(t *testing.T, first, second, name string) {
		r := &http.Request{Header: http.Header{"Cookie": {first, second}}}
		if len(r.CookiesNamed(name)) > 0 && !cookieCarriesCredential(r.Header, []string{name}) {
			t.Errorf("CookiesNamed(%q) finds it in %q, %q; the scanner does not", name, first, second)
		}
	})
}
