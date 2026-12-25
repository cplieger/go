package link

import (
	"net/url"
	"testing"
)

func TestWeb(t *testing.T) {
	base, err := url.Parse("https://site.example/a/b?c")
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		raw  string
		base *url.URL
		want string
	}{
		{"https://nyaa.example/view/1?q=a%20b#x", nil, "https://nyaa.example/view/1?q=a%20b#x"},
		{" HTTP://Nyaa.example:81/ \n", nil, "http://Nyaa.example:81/"},
		{"ht\ntps://nyaa.example/\tx", nil, "https://nyaa.example/x"},
		{`https:\\nyaa.example\x?p=\y`, nil, `https://nyaa.example/x?p=\y`},
		{"https://nyaa.example/view/../download/./1", nil, "https://nyaa.example/download/1"},
		{"https://nyaa.example/view/.%2e/%2E/1", nil, "https://nyaa.example/1"},
		{"https://nyaa.example/a%2Eb/..%2e?x=%2e%2e", nil, "https://nyaa.example/a%2Eb/..%2e?x=%2e%2e"},
		{"/view/1", base, "https://site.example/view/1"},
		{"../1", base, "https://site.example/1"},
		{"//other.example/1", base, "https://other.example/1"},
		{`\\other.example\1`, base, "https://other.example/1"},
		{"/view/1", nil, ""},
		{"nyaa.example/view/1", nil, ""},
		{"javascript:alert(1)", base, ""},
		{"java\nscript:alert(1)", base, ""},
		{"\x01javascript:alert(1)", base, ""},
		{"JavaScript://site.example/%0aalert(1)", base, ""},
		{"data:text/html,x", base, ""},
		{"file:///etc/passwd", base, ""},
		{"https:nyaa.example", nil, ""},
		{"https:///x", nil, ""},
		{"https://user:pass@nyaa.example/", nil, ""},
		{"https://good.example@evil.example/", nil, ""},
		{"https://[::1", nil, ""},
		{"", nil, ""},
	} {
		got := ""
		u, err := Web(tt.raw, tt.base)
		if err == nil {
			got = u.String()
		}
		if got != tt.want {
			t.Errorf("Web(%q) = %q, %v; want %q", tt.raw, got, err, tt.want)
		}
	}
}

func TestHosts(t *testing.T) {
	for _, tt := range []struct {
		host, domain string
		same, within bool
	}{
		{"Example.org", "example.ORG", true, true},
		{"www.example.org", "example.org", false, true},
		{"notexample.org", "example.org", false, false},
		{"example.org.evil.org", "example.org", false, false},
		{"example.org", "", false, false},
		{"", "", true, false},
		{"\u212aelvin.org", "kelvin.org", false, false},
	} {
		if got := SameHost(tt.host, tt.domain); got != tt.same {
			t.Errorf("SameHost(%q, %q) = %v", tt.host, tt.domain, got)
		}
		if got := Within(tt.host, tt.domain); got != tt.within {
			t.Errorf("Within(%q, %q) = %v", tt.host, tt.domain, got)
		}
	}
}
