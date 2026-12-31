package urlform_test

import (
	"errors"
	"net/netip"
	"net/url"
	"strings"
	"testing"

	"github.com/cplieger/go/core/urlform"
)

// The wanted text is what the URL Standard's origin serializer gives
// (https://html.spec.whatwg.org/#ascii-serialisation-of-an-origin over
// https://url.spec.whatwg.org/#host-serializing).
func TestParseOrigin(t *testing.T) {
	for raw, want := range map[string]string{
		"https://app.example":            "https://app.example",
		"https://app.example/":           "https://app.example",
		"HTTPS://App.Example":            "https://app.example",
		"https://app.example:443":        "https://app.example",
		"https://app.example:443/":       "https://app.example",
		"http://app.example:80":          "http://app.example",
		"http://app.example:443":         "http://app.example:443",
		"https://app.example:8443":       "https://app.example:8443",
		"http://localhost:9848":          "http://localhost:9848",
		"http://my_sonarr:8989":          "http://my_sonarr:8989",
		"https://NAS-.lan":               "https://nas-.lan",
		"https://-a.example":             "https://-a.example",
		"http://a.1-:8080":               "http://a.1-:8080",
		"http://192.0.2.10:8080":         "http://192.0.2.10:8080",
		"http://[2001:DB8:0:0::1]:8080":  "http://[2001:db8::1]:8080",
		"http://[::ffff:1.2.3.4]":        "http://[::ffff:102:304]",
		"https://xn--bcher-kva.example/": "https://xn--bcher-kva.example",
	} {
		o, err := urlform.ParseOrigin(raw)
		if err != nil || o.String() != want {
			t.Errorf("ParseOrigin(%q) = %q, %v; want %q", raw, o, err, want)
			continue
		}
		if again, err := urlform.ParseOrigin(o.String()); err != nil || again != o {
			t.Errorf("ParseOrigin(%q) = %q, %v; want the same origin again", o, again, err)
		}
	}
	o, err := urlform.ParseOrigin("http://[2001:db8::1]:8080/")
	if err != nil || o.Scheme() != "http" || o.Host() != "2001:db8::1" || o.Port() != "8080" {
		t.Errorf("the parts of %q are %q, %q and %q (%v)", o, o.Scheme(), o.Host(), o.Port(), err)
	}
	if got := (urlform.Origin{}).String(); got != "" {
		t.Errorf("the zero Origin reads %q, want nothing", got)
	}
}

func TestParseOriginRefuses(t *testing.T) {
	for raw, want := range map[string]urlform.OriginReason{
		"":                               urlform.OriginMalformed,
		"/":                              urlform.OriginMalformed,
		"null":                           urlform.OriginMalformed,
		"app.example":                    urlform.OriginMalformed,
		"//app.example":                  urlform.OriginMalformed,
		"https:app.example":              urlform.OriginMalformed,
		"https:/app.example":             urlform.OriginMalformed,
		"https://":                       urlform.OriginMalformed,
		"https:///":                      urlform.OriginMalformed,
		"https://:443":                   urlform.OriginMalformed,
		"ftp://app.example":              urlform.OriginMalformed,
		"wss://app.example":              urlform.OriginMalformed,
		"https://app.example//":          urlform.OriginMalformed,
		"https://app.example/x":          urlform.OriginMalformed,
		"https://app.example/x/":         urlform.OriginMalformed,
		`https://app.example\`:           urlform.OriginMalformed,
		"https://app.example?":           urlform.OriginMalformed,
		"https://app.example/?a=b":       urlform.OriginMalformed,
		"https://app.example#":           urlform.OriginMalformed,
		"https://user@app.example":       urlform.OriginMalformed,
		"https://@app.example":           urlform.OriginMalformed,
		"https://app.example:":           urlform.OriginMalformed,
		"https://app.example:/":          urlform.OriginMalformed,
		"https://app.example:0":          urlform.OriginMalformed,
		"https://app.example:0443":       urlform.OriginMalformed,
		"https://app.example:65536":      urlform.OriginMalformed,
		"https://app.example:x":          urlform.OriginMalformed,
		"https://app.example, https://b": urlform.OriginMalformed,
		" https://app.example":           urlform.OriginMalformed,
		"https://app.example ":           urlform.OriginMalformed,
		"https://app\t.example":          urlform.OriginMalformed,
		"https://app%2eexample":          urlform.OriginMalformed,
		"https://a.1":                    urlform.OriginMalformed,
		"https://-a.1":                   urlform.OriginMalformed,
		"https://-a.b!c":                 urlform.OriginMalformed,
		"https://-a..example":            urlform.OriginEmptyLabel,
		"https://192.0.2.010":            urlform.OriginMalformed,
		"https://[192.0.2.10]":           urlform.OriginMalformed,
		"https://[fe80::1%25eth0]":       urlform.OriginMalformed,
		"https://2001:db8::1":            urlform.OriginMalformed,
		"https://app.example.":           urlform.OriginTrailingDot,
		"https://app.example./":          urlform.OriginTrailingDot,
		"https://app..example":           urlform.OriginEmptyLabel,
		"https://.app.example":           urlform.OriginEmptyLabel,
		"https://b\u00fccher.example":    urlform.OriginNonASCII,
		"https://\u212a.example":         urlform.OriginNonASCII,
		"https://b\u00fccher.example./":  urlform.OriginNonASCII,
	} {
		o, err := urlform.ParseOrigin(raw)
		var refused *urlform.OriginError
		if !errors.As(err, &refused) || refused.Reason != want || o != (urlform.Origin{}) {
			t.Errorf("ParseOrigin(%q) = %q, %v; want %q", raw, o, err, want)
			continue
		}
		if fixed := (&urlform.OriginError{Reason: want}).Error(); err.Error() != fixed {
			t.Errorf("ParseOrigin(%q) says %q, want the text of its reason alone, %q", raw, err, fixed)
		}
	}
}

func TestOriginOf(t *testing.T) {
	for raw, want := range map[string]string{
		"https://user:pw@App.example:443/a/b?c=d#e": "https://app.example",
		"http://[fe80::1%25eth0]:8080/x":            "http://[fe80::1%25eth0]:8080",
		"http://[fe80::1%25my%20net]/x":             "http://[fe80::1%25my%20net]",
		"http://my_sonarr:8989/sonarr":              "http://my_sonarr:8989",
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if o, ok := urlform.OriginOf(u); !ok || o.String() != want {
			t.Errorf("OriginOf(%q) = %q, %v; want %q", raw, o, ok, want)
		}
	}
	for _, raw := range []string{"/x", "mailto:a@b.example", "ws://app.example/", "https:app.example", "https://app.example./x", "https://b\u00fccher.example/"} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if o, ok := urlform.OriginOf(u); ok || o != (urlform.Origin{}) {
			t.Errorf("OriginOf(%q) = %q, %v; want none", raw, o, ok)
		}
	}
	for name, u := range map[string]*url.URL{
		"a name in brackets":             {Scheme: "https", Host: "[app.example]"},
		"an IPv6 address without them":   {Scheme: "https", Host: "2001:db8::1"},
		"another authority in its place": {Scheme: "https", Host: "app.example", Opaque: "//evil.example/x"},
	} {
		if o, ok := urlform.OriginOf(u); ok {
			t.Errorf("OriginOf with %s = %q, want none", name, o)
		}
	}
	if o, ok := urlform.OriginOf(nil); ok {
		t.Errorf("OriginOf(nil) = %q, want none", o)
	}
}

// FuzzParseOrigin holds that an accepted value has one spelling, that parsing
// this spelling gives the same origin, and that net/url reads the same host.
func FuzzParseOrigin(f *testing.F) {
	for _, s := range []string{
		"https://app.example/", "http://[::ffff:1.2.3.4]:80", "https://a.0x1f", "https://A_b:1", "https://u@h", "https://h:00",
		"http://[::1%25a]", "https://\u212a", "https://h%2f",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		o, err := urlform.ParseOrigin(raw)
		if err != nil {
			return
		}
		again, err := urlform.ParseOrigin(o.String())
		if err != nil || again != o || again.String() != o.String() {
			t.Fatalf("ParseOrigin(%q) = %q, which reads as %q (%v)", raw, o, again, err)
		}
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("ParseOrigin(%q) = %q, but net/url refuses it: %v", raw, o, err)
		}
		if of, ok := urlform.OriginOf(u); !ok || of != o {
			t.Fatalf("OriginOf(%q) = %q, %v; ParseOrigin says %q", raw, of, ok, o)
		}
		if _, err := netip.ParseAddr(o.Host()); err != nil && !strings.EqualFold(u.Hostname(), o.Host()) {
			t.Fatalf("ParseOrigin(%q) has the host %q, net/url reads %q", raw, o.Host(), u.Hostname())
		}
		if !strings.HasPrefix(o.String(), o.Scheme()+"://") || strings.ContainsAny(o.Host(), "/@?#%\\") {
			t.Fatalf("ParseOrigin(%q) = %q with host %q", raw, o, o.Host())
		}
	})
}
