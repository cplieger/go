package httpclient_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/cplieger/go/httpclient/v2"
)

// The names are those of RFC 6761, 6762 and 8375 and of ICANN's .internal, the addresses those
// of RFC 1918, 3927, 4193, 4291 and 6598.
func TestHomeProxyFunc(t *testing.T) {
	const plain, tls = "http://plain.example:3128", "http://tls.example:3128"
	for name, c := range map[string]struct {
		direct bool
		hosts  []string
	}{
		"at home": {true, []string{
			"192.168.1.20:8989", "10.0.0.4", "172.16.0.1", "172.31.255.254", "169.254.3.4", "127.0.0.1", "100.64.0.1", "100.127.255.254",
			"[fd00::4]:8989", "[fe80::1%25eth0]", "[::1]", "[::ffff:192.168.1.20]", "[::ffff:100.64.0.1]",
			"sonarr:8989", "SONARR", "localhost", "nas.local", "Nas.LAN:80", "nas.lan.", "a.b.home.arpa", "host.docker.internal", "app.localhost",
			"nas.home", "nas.localdomain", "fritz.box", "NAS.fritz.box:8989", "0.0.0.0:8989", "[::]:8989", "media.rack\u3002lan",
		}},
		"by NO_PROXY": {true, []string{"media.example.com", "a.media.example.com"}},
		"the internet": {false, []string{
			"api.example.com", "nas.example.com:8443", "8.8.8.8", "172.32.0.1", "172.15.0.1", "100.128.0.1", "100.63.255.255", "[2001:4860:4860::8888]", "[::ffff:8.8.8.8]",
			"local.example.com", "home.arpa.example.com", "nas.vlan", "mylocal.com",
			"notfritz.box", "home.example.com", "example\u3002com", "example%E3%80%82com", "b\u00fccher.example.com",
		}},
	} {
		fn, err := httpclient.HomeProxyFunc(plain, tls, "media.example.com")
		if err != nil {
			t.Fatal(err)
		}
		for _, host := range c.hosts {
			for _, scheme := range []string{"http", "https"} {
				req, err := http.NewRequest(http.MethodGet, scheme+"://"+host+"/x", http.NoBody)
				if err != nil {
					t.Fatal(err)
				}
				want := map[string]string{"http": plain, "https": tls}[scheme]
				if c.direct {
					want = ""
				}
				if got, err := fn(req); err != nil || urlString(got) != want {
					t.Errorf("%s: %s goes by %q (%v), want %q", name, req.URL, urlString(got), err, want)
				}
			}
		}
	}
}

// Without a proxy everything is direct, and a setting is refused as by ProxyFunc.
func TestHomeProxyFunc_settings(t *testing.T) {
	fn, err := httpclient.HomeProxyFunc("", "", "")
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodGet, "https://api.example.com/", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := fn(req); got != nil || err != nil {
		t.Errorf("without a proxy: %v, %v, want none", got, err)
	}
	fn, err = httpclient.HomeProxyFunc("", "proxy.example:3128", "")
	refused, ok := errors.AsType[*httpclient.ProxyError](err)
	if fn != nil || !ok || refused.Input != httpclient.ProxyHTTPS {
		t.Errorf("a proxy without a scheme: %v, want the refusal of HTTPS_PROXY", err)
	}
}
