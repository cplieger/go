package envx

import (
	"errors"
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

// TestProxyReadsTheKeys pins the keys and their order, as httpproxy's
// FromEnvironment reads them: uppercase first, then lowercase, empty as
// unset.
func TestProxyReadsTheKeys(t *testing.T) {
	for name, tc := range map[string]struct {
		env  map[string]string
		want proxyArgs
	}{
		"none set":            {env: map[string]string{}, want: proxyArgs{}},
		"uppercase":           {env: map[string]string{"HTTP_PROXY": "http://a:1", "HTTPS_PROXY": "http://b:2", "NO_PROXY": "c"}, want: proxyArgs{"http://a:1", "http://b:2", "c"}},
		"lowercase fallback":  {env: map[string]string{"http_proxy": "http://a:1", "https_proxy": "http://b:2", "no_proxy": "c"}, want: proxyArgs{"http://a:1", "http://b:2", "c"}},
		"uppercase wins":      {env: map[string]string{"HTTPS_PROXY": "http://up:1", "https_proxy": "http://low:2"}, want: proxyArgs{https: "http://up:1"}},
		"empty uppercase":     {env: map[string]string{"HTTPS_PROXY": "", "https_proxy": "http://low:2"}, want: proxyArgs{https: "http://low:2"}},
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

// TestProxyRefusalNamesKeysNotValues checks the refusal: it names the keys
// that supplied a value, wraps build's error, and never shows a value, even
// when build's error text holds one.
func TestProxyRefusalNamesKeysNotValues(t *testing.T) {
	const secret = "http://user:hunter2@proxy:3128"
	env := map[string]string{"https_proxy": secret, "NO_PROXY": "internal"}
	src := Source{Lookup: mapLookup(env)}
	sentinel := errors.New("https proxy: path not allowed")
	var got proxyArgs

	t.Run("build's own reason", func(t *testing.T) {
		_, err := src.Proxy(recordProxy(&got, sentinel))
		if !errors.Is(err, sentinel) {
			t.Errorf("Proxy = %v, want it to wrap build's error", err)
		}
		want := "environment variable https_proxy, NO_PROXY: https proxy: path not allowed"
		if err == nil || err.Error() != want {
			t.Errorf("Proxy error = %q, want %q", err, want)
		}
	})
	t.Run("a reason that echoes a value", func(t *testing.T) {
		leaky := errors.New("bad proxy " + secret)
		_, err := src.Proxy(recordProxy(&got, leaky))
		if err == nil || strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "internal") {
			t.Errorf("Proxy error = %q, want no value in it", err)
		}
		if !errors.Is(err, leaky) {
			t.Errorf("Proxy = %v, want it still to wrap build's error", err)
		}
		if !strings.HasPrefix(err.Error(), "environment variable https_proxy, NO_PROXY: ") {
			t.Errorf("Proxy error = %q, want it to name the keys", err)
		}
	})
	t.Run("no key set", func(t *testing.T) {
		_, err := Source{Lookup: mapLookup(map[string]string{})}.Proxy(recordProxy(&got, sentinel))
		if err == nil || err.Error() != "outbound proxy settings: https proxy: path not allowed" {
			t.Errorf("Proxy error = %q", err)
		}
	})
}
