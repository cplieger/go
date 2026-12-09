package envx

import (
	"errors"
	"net/url"
	"strings"
	"testing"
)

type proxyArgs struct{ http, https, no string }

// recordProxy is a build that records its arguments and answers err.
func recordProxy(got *proxyArgs, err error) func(string, string, string) (int, error) {
	return func(h, hs, n string) (int, error) {
		*got = proxyArgs{h, hs, n}
		if err != nil {
			return 0, err
		}
		return 1, nil
	}
}

// TestProxyReadsTheKeys pins the keys and their order, as x/net's
// httpproxy.FromEnvironment reads them from v0.58.0: lowercase first, then
// uppercase, empty as unset.
func TestProxyReadsTheKeys(t *testing.T) {
	for name, tc := range map[string]struct {
		env  map[string]string
		want proxyArgs
	}{
		"none set":            {env: map[string]string{}, want: proxyArgs{}},
		"uppercase alone":     {env: map[string]string{"HTTP_PROXY": "http://a:1", "HTTPS_PROXY": "http://b:2", "NO_PROXY": "c"}, want: proxyArgs{"http://a:1", "http://b:2", "c"}},
		"lowercase alone":     {env: map[string]string{"http_proxy": "http://a:1", "https_proxy": "http://b:2", "no_proxy": "c"}, want: proxyArgs{"http://a:1", "http://b:2", "c"}},
		"lowercase wins":      {env: map[string]string{"HTTPS_PROXY": "http://up:1", "https_proxy": "http://low:2"}, want: proxyArgs{https: "http://low:2"}},
		"empty lowercase":     {env: map[string]string{"https_proxy": "", "HTTPS_PROXY": "http://up:2"}, want: proxyArgs{https: "http://up:2"}},
		"empty both is unset": {env: map[string]string{"NO_PROXY": "", "no_proxy": ""}, want: proxyArgs{}},
	} {
		t.Run(name, func(t *testing.T) {
			var got proxyArgs
			v, err := Source{Lookup: mapLookup(tc.env)}.Proxy(recordProxy(&got, nil))
			if err != nil || v != 1 {
				t.Fatalf("Proxy = %d, %v; want build's 1, nil", v, err)
			}
			if got != tc.want {
				t.Errorf("build got %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestProxyRefusalShowsNoValue checks the refusal for each key: it names
// the keys that supplied a value and wraps a clean error from build, and
// when build's error carries a value in any form url.Parse and httpproxy
// write it (raw, %q-quoted, its userinfo, its password), no rendering of
// the refusal or of anything it wraps shows it.
func TestProxyRefusalShowsNoValue(t *testing.T) {
	const password = `hun"ter2`
	const value = `http://bob:hun%22ter2@proxy:3128`
	for _, key := range []string{"HTTP_PROXY", "https_proxy", "NO_PROXY"} {
		src := Source{Lookup: mapLookup(map[string]string{key: value})}
		var got proxyArgs
		t.Run(key+" clean reason", func(t *testing.T) {
			clean := errors.New("proxy: path not allowed")
			_, err := src.Proxy(recordProxy(&got, clean))
			if want := "environment variable " + key + ": proxy: path not allowed"; err == nil || err.Error() != want {
				t.Errorf("Proxy error = %q, want %q", err, want)
			}
			if !errors.Is(err, clean) {
				t.Errorf("Proxy = %v, want it to wrap a clean build error", err)
			}
		})
		parseErr := &url.Error{Op: "parse", URL: value + "\n", Err: errors.New("net/url: invalid control character in URL")}
		for name, leaky := range map[string]error{
			"url.Parse's quoted error": parseErr,
			"the raw value":            errors.New("bad proxy " + value),
			"the userinfo":             errors.New("bad userinfo bob:" + password),
			"the password alone":       errors.New("rejected password " + password),
		} {
			t.Run(key+" "+name, func(t *testing.T) {
				_, err := src.Proxy(recordProxy(&got, leaky))
				if err == nil {
					t.Fatal("Proxy = nil, want the refusal")
				}
				for e := err; e != nil; e = errors.Unwrap(e) {
					if s := e.Error(); strings.Contains(s, "ter2") {
						t.Errorf("a rendering shows the password: %q", s)
					}
				}
				if !strings.HasPrefix(err.Error(), "environment variable "+key+": ") || !strings.Contains(err.Error(), "[redacted]") {
					t.Errorf("Proxy error = %q, want the key and a redacted reason", err)
				}
			})
		}
	}
	t.Run("a value with a trailing newline", func(t *testing.T) {
		// url.Parse's error quotes the value, so the raw value with its
		// newline is not a substring of it.
		v := "http://bob:hunter2@proxy:3128\n"
		src := Source{Lookup: mapLookup(map[string]string{"HTTPS_PROXY": v})}
		_, err := src.Proxy(func(_, hs, _ string) (int, error) {
			_, err := url.Parse(hs)
			return 0, err
		})
		if err == nil || strings.Contains(err.Error(), "hunter2") || errors.Unwrap(err) != nil {
			t.Errorf("Proxy error = %q, unwrap %v; want no password and nothing wrapped", err, errors.Unwrap(err))
		}
	})
	t.Run("no key set", func(t *testing.T) {
		var got proxyArgs
		_, err := Source{Lookup: mapLookup(map[string]string{})}.Proxy(recordProxy(&got, errors.New("proxy: refused")))
		if err == nil || err.Error() != "outbound proxy settings: proxy: refused" {
			t.Errorf("Proxy error = %q", err)
		}
	})
}
