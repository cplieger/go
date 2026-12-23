package httpclient_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/cplieger/go/httpclient/v2"
	"github.com/cplieger/go/proxyrule"
)

// FuzzProxyFunc_fixed_refusal_or_kept_url pins both outcomes for any value: a
// refusal renders one of the fixed Input and Reason pairs, and an accepted
// value comes back from the proxy function as url.Parse reads it, userinfo
// included.
func FuzzProxyFunc_fixed_refusal_or_kept_url(f *testing.F) {
	for _, seed := range []string{
		"", "http://u:p@proxy.example:3128", "https://proxy.example/", "proxy.example:3128",
		"socks5://proxy.example", "http://:3128", "http://proxy.example:0", "http://proxy.example/p",
		"http://proxy.example?q", "http://proxy.example#", "http://[::1]:3128", "HTTP://Proxy.Example",
		"socks5h://u:p@proxy.example:1080", "socks4://proxy.example", "http://-proxy.example",
		"http://proxy.2130706433", "http://[fe80::1%25eth0]:3128", "http://us%3Aer:p@proxy.example", "socks5://:p@proxy.example",
	} {
		f.Add(seed)
	}
	fixed := map[string]bool{}
	for _, in := range []httpclient.ProxyInput{httpclient.ProxyHTTP, httpclient.ProxyHTTPS} {
		for r := proxyrule.NoScheme; !strings.HasPrefix(r.String(), "Reason("); r++ {
			fixed[(&httpclient.ProxyError{Input: in, Reason: r}).Error()] = true
		}
	}
	req, err := http.NewRequest(http.MethodGet, "https://api.example/", http.NoBody)
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, value string) {
		fn, err := httpclient.ProxyFunc("", value, "")
		if err != nil {
			if !fixed[err.Error()] {
				t.Fatalf("refusal renders %q, not a fixed text", err.Error())
			}
			return
		}
		got, err := fn(req)
		if err != nil {
			t.Fatalf("proxy func: %v", err)
		}
		if value == "" {
			if got != nil {
				t.Fatalf("empty value proxies to %v", got)
			}
			return
		}
		want, err := url.Parse(value)
		if err != nil {
			t.Fatalf("accepted %q that url.Parse refuses: %v", value, err)
		}
		if got == nil || got.String() != want.String() {
			t.Fatalf("proxy = %v, want %v", got, want)
		}
	})
}
