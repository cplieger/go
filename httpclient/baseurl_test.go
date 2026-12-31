package httpclient_test

import (
	"cmp"
	"errors"
	"net/netip"
	"net/url"
	"strings"
	"testing"

	"github.com/cplieger/go/httpclient/v2"
	"golang.org/x/net/idna"
)

func TestParseBaseURL(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"https://nas.example":                  "https://nas.example",
		"https://nas.example/":                 "https://nas.example",
		"HTTPS://NAS.Example:443/":             "https://nas.example",
		"http://nas.example:80":                "http://nas.example",
		"http://nas.example:443":               "http://nas.example:443",
		"http://my_sonarr:8989":                "http://my_sonarr:8989",
		"http://192.0.2.10:8989/sonarr/":       "http://192.0.2.10:8989/sonarr",
		"http://[2001:DB8:0::1]:8989/a/b":      "http://[2001:db8::1]:8989/a/b",
		"http://[fe80::1%25eth0]:8989":         "http://[fe80::1%25eth0]:8989",
		"https://nas.example/a%20b":            "https://nas.example/a%20b",
		"https://nas.example/npm/%40scope":     "https://nas.example/npm/%40scope",
		"https://nas.example/a%7Bb%7D/":        "https://nas.example/a%7Bb%7D",
		"https://xn--bcher-kva.example/Sonarr": "https://xn--bcher-kva.example/Sonarr",
		"https://B\u00fccher.example:443":      "https://xn--bcher-kva.example",
		"http://s\u00f6narr:8989":              "http://xn--snarr-jua:8989",
		"http://Sonarr.:8989":                  "http://sonarr.:8989",
		"http://sonarr.:80/a":                  "http://sonarr./a",
		"http://sonarr.media.svc.example.":     "http://sonarr.media.svc.example.",
		"http://nas\u3002:8989":                "http://nas.:8989",
		"http://sonarr:":                       "http://sonarr",
		"http://sonarr:/a":                     "http://sonarr/a",
		"http://sonarr:08989":                  "http://sonarr:8989",
		"https://nas.example:0443":             "https://nas.example",
		"http://nas/tv shows/sonarr":           "http://nas/tv%20shows/sonarr",
		"http://nas/a//sonarr//":               "http://nas/a/sonarr",
		"http://nas//":                         "http://nas",
		"http://nas/a{b}/%40c{":                "http://nas/a%7Bb%7D/%40c%7B",
		"http://nas/s\u00e9ries":               "http://nas/s%C3%A9ries",
	} {
		got, err := httpclient.ParseBaseURL(in, httpclient.AllowPlaintext(true))
		if err != nil || got.String() != want {
			t.Errorf("ParseBaseURL(%q) = %v, %v; want %s", in, got, err, want)
			continue
		}
		if joined := got.JoinPath("api", "v3").String(); joined != want+"/api/v3" {
			t.Errorf("a path joined to %q = %s, want %s/api/v3", in, joined, want)
		}
		if again, err := httpclient.ParseBaseURL(got.String(), httpclient.AllowPlaintext(true)); err != nil || *again != *got {
			t.Errorf("ParseBaseURL of its own answer %s = %v, %v", got, again, err)
		}
	}
}

func TestParseBaseURLNamesTheFault(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]httpclient.BaseURLReason{
		"":                                  httpclient.BaseURLMalformed,
		"secret.example":                    httpclient.BaseURLMalformed,
		"secret.example/sonarr":             httpclient.BaseURLMalformed,
		"192.0.2.10:8989":                   httpclient.BaseURLMalformed,
		" https://secret.example":           httpclient.BaseURLMalformed,
		"https://secret.example\n":          httpclient.BaseURLMalformed,
		"https://s\tecret.example":          httpclient.BaseURLMalformed,
		"https:secret.example":              httpclient.BaseURLMalformed,
		"https:///secret":                   httpclient.BaseURLMalformed,
		"https://":                          httpclient.BaseURLMalformed,
		"https://secret.example:x":          httpclient.BaseURLMalformed,
		`https:\\secret.example`:            httpclient.BaseURLMalformed,
		"secret:8989":                       httpclient.BaseURLScheme,
		"ftp://secret.example":              httpclient.BaseURLScheme,
		"unix:///secret.sock":               httpclient.BaseURLScheme,
		"http://secret.example":             httpclient.BaseURLPlaintext,
		"https://bob:secret@nas.example":    httpclient.BaseURLUserInfo,
		"https://@secret.example":           httpclient.BaseURLUserInfo,
		"https://bob:12/secret@nas.example": httpclient.BaseURLUserInfo,
		"https://bob:p/secret@nas.example":  httpclient.BaseURLUserInfo,
		"https://bob:1#secret@nas.example":  httpclient.BaseURLUserInfo,
		"http://bob:12/secret/@nas/":        httpclient.BaseURLUserInfo,
		"https://nas.example/@secret":       httpclient.BaseURLUserInfo,
		"https://secret..":                  httpclient.BaseURLHost,
		"https://.":                         httpclient.BaseURLHost,
		"https://192.0.2.10.":               httpclient.BaseURLHost,
		"https://secret\u2488.example":      httpclient.BaseURLHost,
		"https://secret.example/a ":         httpclient.BaseURLMalformed,
		"https://sec ret.example":           httpclient.BaseURLMalformed,
		"https://secret.example:898O":       httpclient.BaseURLMalformed,
		"https://secret.example/a\x7f":      httpclient.BaseURLMalformed,
		"https://secret.example/a\xff":      httpclient.BaseURLMalformed,
		"https://secret..x":                 httpclient.BaseURLHost,
		"https://secret.1":                  httpclient.BaseURLHost,
		"https://:443":                      httpclient.BaseURLHost,
		"https://secret.example:0":          httpclient.BaseURLPort,
		"https://secret.example:00":         httpclient.BaseURLPort,
		"https://secret.example:65536":      httpclient.BaseURLPort,
		"https://secret.example?":           httpclient.BaseURLQuery,
		"https://secret.example/?apikey=1":  httpclient.BaseURLQuery,
		"https://secret.example/#":          httpclient.BaseURLQuery,
		"https://secret.example/a/..":       httpclient.BaseURLPath,
		"https://secret.example/./a":        httpclient.BaseURLPath,
		"https://secret.example/%2e%2e/a":   httpclient.BaseURLPath,
		"https://secret.example/a%2Fb":      httpclient.BaseURLPath,
		"https://secret.example/a%2Fb{":     httpclient.BaseURLPath,
		"https://secret.example/a//..//b":   httpclient.BaseURLPath,
		"https://secret.example/a%5Cb":      httpclient.BaseURLPath,
		`https://secret.example/a\b`:        httpclient.BaseURLPath,
	} {
		got, err := httpclient.ParseBaseURL(in)
		refused, ok := errors.AsType[*httpclient.BaseURLError](err)
		if !ok || got != nil || refused.Reason != want {
			t.Errorf("ParseBaseURL(%q) = %v, %v; want the reason %s", in, got, err, want)
			continue
		}
		if text := err.Error(); strings.Contains(text, "secret") || strings.HasSuffix(text, ": ") {
			t.Errorf("ParseBaseURL(%q) says %q, want what to change without the address", in, text)
		}
		if advice := refused.Advice(); advice == "" || strings.Contains(advice, "httpclient") || !strings.HasSuffix(err.Error(), ": "+advice) {
			t.Errorf("ParseBaseURL(%q) advises %q, want the end of its text alone", in, advice)
		}
	}
}

func TestAllowPlaintextLastWins(t *testing.T) {
	t.Parallel()
	for _, opts := range [][]httpclient.BaseURLOption{nil, {nil}, {httpclient.AllowPlaintext(true), httpclient.AllowPlaintext(false)}} {
		if got, err := httpclient.ParseBaseURL("http://nas.example", opts...); err == nil {
			t.Errorf("with %d options that leave http out: %v, want it refused", len(opts), got)
		}
	}
}

func portOf(u *url.URL) string {
	return cmp.Or(strings.TrimLeft(u.Port(), "0"), map[string]string{"http": "80", "https": "443"}[u.Scheme])
}

// oneSlash is path with one slash for several and none at its end.
func oneSlash(path string) string {
	for strings.Contains(path, "//") {
		path = strings.ReplaceAll(path, "//", "/")
	}
	return strings.TrimSuffix(path, "/")
}

// FuzzParseBaseURL holds that an address it takes is one a request can be made
// of, in one form, at the place the setting names.
func FuzzParseBaseURL(f *testing.F) {
	for _, s := range []string{"https://nas.example/a", "http://[::1]:80/", "https://a/%41", "https://a:1/@b/c@d", "https://A.b:0443//", "https://a/b%2Fc{", "https://a/%40b{", "http://[::FFFF:1.2.3.4]", "http://a.:08080/b c//d", "http://\u00f6:/%41{"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		base, err := httpclient.ParseBaseURL(raw, httpclient.AllowPlaintext(true))
		if err != nil {
			if _, ok := errors.AsType[*httpclient.BaseURLError](err); !ok || base != nil {
				t.Fatalf("ParseBaseURL(%q) = %v, %v", raw, base, err)
			}
			return
		}
		if base.User != nil || base.Hostname() == "" || base.RawQuery != "" || base.ForceQuery || base.Fragment != "" || strings.HasSuffix(base.Path, "/") {
			t.Fatalf("ParseBaseURL(%q) = %#v", raw, base)
		}
		if again, err := httpclient.ParseBaseURL(base.String(), httpclient.AllowPlaintext(true)); err != nil || *again != *base {
			t.Fatalf("ParseBaseURL(%q) = %s, and of that %v, %v", raw, base, again, err)
		}
		// It leads where Go would send the setting as it is written.
		sent, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("ParseBaseURL(%q) = %s, which net/url does not parse: %v", raw, base, err)
		}
		if addr, err := netip.ParseAddr(sent.Hostname()); err == nil {
			if got, _ := netip.ParseAddr(base.Hostname()); got != addr {
				t.Fatalf("ParseBaseURL(%q) leads to %s", raw, base)
			}
		} else if host, err := idna.Lookup.ToASCII(sent.Hostname()); !strings.EqualFold(sent.Hostname(), base.Hostname()) && (err != nil || host != base.Hostname()) {
			t.Fatalf("ParseBaseURL(%q) leads to %s", raw, base)
		}
		if oneSlash(sent.Path) != base.Path || sent.Scheme != base.Scheme || portOf(sent) != portOf(base) {
			t.Fatalf("ParseBaseURL(%q) = %s, another path, scheme or port", raw, base)
		}
	})
}
