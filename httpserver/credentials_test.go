package httpserver

import (
	"net/http"
	"strings"
	"testing"
)

func TestQueryCarriesCredential(t *testing.T) {
	names := []string{"token", "apikey"}
	cases := []struct {
		name, raw string
		want      bool
	}{
		{"a configured name with a malformed value", "token=%zz", true},
		{"a configured name after a semicolon", "a=1;token=x", true},
		{"a configured name after an ampersand", "a=1&apikey=x", true},
		{"a percent-encoded configured name", "%74oken=x", true},
		{"a configured name with no value or equals sign", "token", true},
		{"a malformed name", "%zz=1", true},
		{"a malformed name with no equals sign", "a=1&%zz", true},
		{"an unconfigured name with any value", "page=%zz&q=x;y=2", false},
		{"a name differing only in case", "Token=x&APIKEY=y", false},
		{"a plus decodes to a space, so the name differs", "to+ken=x", false},
		{"empty fields only", "&&;;", false},
		{"an empty query", "", false},
		{"the configured name as a value", "q=token", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := queryCarriesCredential(c.raw, names); got != c.want {
				t.Errorf("queryCarriesCredential(%q) = %t, want %t", c.raw, got, c.want)
			}
		})
	}
}

func TestQueryCarriesCredentialWithNoConfiguredName(t *testing.T) {
	if !queryCarriesCredential("%zz=1", nil) {
		t.Error("a malformed name counts as credential-free with no configured name, want credential-bearing")
	}
	if queryCarriesCredential("token=x", nil) {
		t.Error("an unconfigured name counts as a credential")
	}
}

func TestCookieCarriesCredential(t *testing.T) {
	names := []string{"session", "csrf"}
	many := strings.Repeat("other=1; ", 3000)
	cases := []struct {
		name   string
		fields []string
		want   bool
	}{
		{"a configured name with an unbalanced quote", []string{`session="abc`}, true},
		{"a configured name after 3000 other pairs", []string{many + "session=x"}, true},
		{"a configured name in a second Cookie field", []string{"a=1", "csrf=x"}, true},
		{"a configured name with whitespace around it", []string{"a=1;\t session \t=x"}, true},
		{"a part with no equals sign", []string{"a=1; justavalue"}, true},
		{"a part with an empty name", []string{"a=1; =x"}, true},
		{"a part whose name is not a token", []string{"a=1; se(ss)ion=x"}, true},
		{"an unconfigured token name with any value", []string{`theme="dark; lang=%zz`}, false},
		{"a name differing only in case", []string{"Session=x; CSRF=y"}, false},
		{"empty parts only", []string{" ; ;\t;"}, false},
		{"an empty field", []string{""}, false},
		{"no Cookie field", nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := http.Header{}
			for _, f := range c.fields {
				h.Add("Cookie", f)
			}
			if got := cookieCarriesCredential(h, names); got != c.want {
				t.Errorf("cookieCarriesCredential(%q) = %t, want %t", c.fields, got, c.want)
			}
		})
	}
}

func TestCarriesCredential(t *testing.T) {
	names := CredentialNames{Cookies: []string{"session"}, QueryParams: []string{"token"}}
	cases := []struct {
		name, target, header, value string
		want                        bool
	}{
		{"an Authorization header", "/", "Authorization", "Bearer x", true},
		{"an empty Authorization header", "/", "Authorization", "", true},
		{"a configured cookie", "/", "Cookie", "session=x", true},
		{"a configured query parameter", "/?token=x", "", "", true},
		{"another service's cookie", "/?page=2", "Cookie", "other=x", false},
		{"nothing", "/", "", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, err := http.NewRequest(http.MethodGet, "http://app.test"+c.target, http.NoBody)
			if err != nil {
				t.Fatal(err)
			}
			if c.header != "" {
				r.Header[c.header] = []string{c.value}
			}
			if got := carriesCredential(r, names); got != c.want {
				t.Errorf("carriesCredential = %t, want %t", got, c.want)
			}
		})
	}
}
