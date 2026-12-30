package httpserver

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"testing"
	"time"
)

// TestNewAuthoritiesOriginGrammar pins the accepted origin grammar entry by
// entry: each admitted entry's stored origin, and each refused one by position.
func TestNewAuthoritiesOriginGrammar(t *testing.T) {
	cases := []struct {
		entry, alias string // the stored origin, or "" for a refusal; alias "" tests the entry as a public URL only
		want         string
	}{
		{entry: "https://name:443", want: "https://name"},
		{entry: "https://NAME", want: "https://name"},
		{entry: "HTTPS://name", want: "https://name"},
		{entry: "https://name/", want: "https://name"},
		{entry: "https://name:8443", want: "https://name:8443"},
		{entry: "https://[2001:DB8::0001]", want: "https://[2001:db8::1]"},
		{entry: "https://[2001:db8::1]:8443", want: "https://[2001:db8::1]:8443"},
		{entry: "https://127.0.0.1", want: "https://127.0.0.1"},
		{entry: "https://xn--bcher-kva.example", want: "https://xn--bcher-kva.example"},
		{entry: "http://name"},
		{entry: "https:name"},
		{entry: "https://user@name"},
		{entry: "https://good@evil"},
		{entry: "https://name#frag"},
		{entry: "https://name#"},
		{entry: "https://bücher.example"},
		{entry: "https://name."},
		{entry: "https://"},
		{entry: "https://:8443"},
		{entry: "https://[fe80::1%25eth0]"},
		{entry: "https://[::ffff:192.0.2.1]"},
		{entry: "https://[192.0.2.1]"},
		{entry: "https://2001:db8::1"},
		{entry: "https://name:http"},
		{entry: "https://name:"},
		{entry: "https://name:0"},
		{entry: "https://name:08443"},
		{entry: "https://name:65536"},
		{entry: "https://127.1"},
		{entry: "https://0177.0.0.1"},
		{entry: "https://0x7f.1"},
		{entry: "https://name.123"},
		{entry: "https://name.0x"},
		{entry: "https://name.0xfF"},
		{entry: "https://-name.example"},
		{entry: "https://name-.example"},
		{entry: "https://na_me.example"},
		{entry: "https://a..example"},
	}
	for _, tc := range cases {
		for _, alias := range []bool{false, true} {
			var a *Authorities
			var r AuthorityRefusals
			if alias {
				a, r = NewAuthorities(nil, []string{"", tc.entry})
			} else {
				a, r = NewAuthorities([]string{"", tc.entry}, nil)
			}
			refused := slices.Concat(r.PublicURLs, r.Aliases)
			if tc.want == "" {
				if !slices.Equal(refused, []int{1}) || len(a.originList()) != 0 {
					t.Errorf("alias=%v %q: refused %v, origins %v; want position 1 refused", alias, tc.entry, refused, a.originList())
				}
				continue
			}
			if len(refused) != 0 || !slices.Equal(a.originList(), []string{tc.want}) {
				t.Errorf("alias=%v %q: refused %v, origins %v; want [%s]", alias, tc.entry, refused, a.originList(), tc.want)
			}
		}
	}
}

// An alias is an origin alone, while a public URL's path and query are
// ignored; neither may carry a fragment.
func TestNewAuthoritiesPathRules(t *testing.T) {
	for _, entry := range []string{"https://name/path", "https://name?q=1", "https://name/?", "https://name/path?q=1"} {
		a, r := NewAuthorities([]string{entry}, []string{entry})
		if len(r.PublicURLs) != 0 || !slices.Equal(r.Aliases, []int{0}) {
			t.Errorf("%q: refusals %+v, want the alias refused and the public URL admitted", entry, r)
		}
		if !slices.Equal(a.originList(), []string{"https://name"}) {
			t.Errorf("%q: origins %v, want [https://name]", entry, a.originList())
		}
	}
}

// A refused entry lands in the list it came from, at its own position.
func TestNewAuthoritiesRefusalsKeepTheirList(t *testing.T) {
	_, r := NewAuthorities([]string{"http://a", "https://ok"}, []string{"http://b", " ", "https://c/x"})
	if !slices.Equal(r.PublicURLs, []int{0}) || !slices.Equal(r.Aliases, []int{0, 2}) {
		t.Errorf("refusals %+v, want PublicURLs [0], Aliases [0 2]", r)
	}
}

func TestNewAuthoritiesSince(t *testing.T) {
	before := time.Now().UTC().Truncate(time.Second)
	_, r := NewAuthorities(nil, nil)
	if r.Since.Location() != time.UTC || r.Since.Nanosecond() != 0 || r.Since.Before(before) || r.Since.After(time.Now()) {
		t.Errorf("Since = %v, want now in UTC truncated to the second", r.Since)
	}
}

// With no entry the list admits only IP literals and localhost, by itself.
func TestNewAuthoritiesHostPolicy(t *testing.T) {
	empty, _ := NewAuthorities(nil, nil)
	listed, _ := NewAuthorities([]string{"https://app.example:8443/x"}, []string{"https://Alias.Example"})
	cases := []struct {
		host        string
		empty, list bool
	}{
		{"192.0.2.7", true, true},
		{"192.0.2.7:8443", true, true},
		{"[2001:db8::1]", true, true},
		{"localhost", true, true},
		{"localhost:8443", true, true},
		{"app.example", false, true},
		{"app.example:9999", false, true},
		{"alias.example", false, true},
		{"rebind.example", false, false},
		{"2001:db8::1", false, false},
	}
	for _, tc := range cases {
		r := httptest.NewRequest(http.MethodGet, "http://placeholder/", http.NoBody)
		r.Host = tc.host
		r.RemoteAddr = "203.0.113.9:5000"
		if got := empty.hostPolicy().Allows(r); got != tc.empty {
			t.Errorf("empty list, Host %q: Allows = %v, want %v", tc.host, got, tc.empty)
		}
		if got := listed.hostPolicy().Allows(r); got != tc.list {
			t.Errorf("listed, Host %q: Allows = %v, want %v", tc.host, got, tc.list)
		}
	}
}

// The SAN inputs are what the entries name, never the by-itself admissions.
func TestAuthoritiesSANInputs(t *testing.T) {
	a, _ := NewAuthorities(
		[]string{"https://app.example", "https://app.example:8443", "https://192.0.2.7"},
		[]string{"https://[2001:db8::1]", "https://alias.example", "https://192.0.2.7:8443"},
	)
	names, ips := a.sanInputs()
	if !slices.Equal(names, []string{"app.example", "alias.example"}) {
		t.Errorf("names = %v, want [app.example alias.example]", names)
	}
	want := []netip.Addr{netip.MustParseAddr("192.0.2.7"), netip.MustParseAddr("2001:db8::1")}
	if !slices.Equal(ips, want) {
		t.Errorf("ips = %v, want %v", ips, want)
	}
	if !slices.Equal(a.originList(), []string{
		"https://app.example", "https://app.example:8443", "https://192.0.2.7",
		"https://[2001:db8::1]", "https://alias.example", "https://192.0.2.7:8443",
	}) {
		t.Errorf("origins = %v", a.originList())
	}
}

// match answers the entry a Host matched, with its port when the entry has
// one, preferring the entry on the Host's own port.
func TestAuthoritiesMatch(t *testing.T) {
	a, _ := NewAuthorities([]string{"https://app.example", "https://app.example:8443"}, []string{"https://[2001:db8::1]:9443"})
	cases := []struct {
		host, want string
		ok         bool
	}{
		{"app.example", "app.example", true},
		{"APP.example.:443", "app.example", true},
		{"app.example:8443", "app.example:8443", true},
		{"app.example:9000", "app.example", true},
		{"[2001:db8::1]", "[2001:db8::1]:9443", true},
		{"192.0.2.7:8080", "192.0.2.7", true},
		{"[::ffff:192.0.2.7]", "192.0.2.7", true},
		{"[2001:DB8::2]:80", "[2001:db8::2]", true},
		{"localhost:8080", "localhost", true},
		{"rebind.example", "", false},
		{"2001:db8::1", "", false},
		{"", "", false},
		{"app.example:garbage", "", false},
	}
	for _, tc := range cases {
		if got, ok := a.match(tc.host); got != tc.want || ok != tc.ok {
			t.Errorf("match(%q) = %q, %v; want %q, %v", tc.host, got, ok, tc.want, tc.ok)
		}
	}
}

func TestAuthoritiesAdmits(t *testing.T) {
	a, _ := NewAuthorities([]string{"https://app.example"}, nil)
	for host, want := range map[string]bool{
		"app.example:8443": true,
		"192.0.2.7":        true,
		"localhost":        true,
		"old.example":      false,
		"[fe80::1%eth0]":   false,
		"":                 false,
	} {
		r := httptest.NewRequest(http.MethodPut, "/", http.NoBody)
		r.Host = host
		if got := a.Admits(r); got != want {
			t.Errorf("Host %q: Admits = %v, want %v", host, got, want)
		}
	}
	// Behind a proxy that names itself in Host, the page's own address is in Origin alone.
	for name, tc := range map[string]struct {
		header map[string]string
		want   bool
	}{
		"a page that stays":                   {map[string]string{"Cookie": "s=1", "Origin": "https://app.example"}, true},
		"a page that is taken away":           {map[string]string{"Cookie": "s=1", "Origin": "https://old.example"}, false},
		"the same, proven by the browser":     {map[string]string{"Cookie": "s=1", "Origin": "https://old.example", "Sec-Fetch-Site": "same-origin"}, true},
		"a program with a key and any Origin": {map[string]string{"Authorization": "Bearer k", "Origin": "https://old.example"}, true},
	} {
		r := httptest.NewRequest(http.MethodPut, "/", http.NoBody)
		r.Host = "192.0.2.7"
		for k, v := range tc.header {
			r.Header.Set(k, v)
		}
		if got := a.Admits(r); got != tc.want {
			t.Errorf("%s: Admits = %v, want %v", name, got, tc.want)
		}
	}
}
