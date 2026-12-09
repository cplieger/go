package envx

import (
	"errors"
	"net/url"
	"strings"
	"testing"
)

type proxyArgs struct {
	http, https, no string
	calls           int
}

// recordProxy is a build that records its arguments and answers err.
func recordProxy(got *proxyArgs, err error) func(string, string, string) (int, error) {
	return func(h, hs, n string) (int, error) {
		got.calls++
		got.http, got.https, got.no = h, hs, n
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
		"none set":            {env: map[string]string{}, want: proxyArgs{calls: 1}},
		"uppercase alone":     {env: map[string]string{"HTTP_PROXY": "http://a:1", "HTTPS_PROXY": "http://b:2", "NO_PROXY": "c"}, want: proxyArgs{"http://a:1", "http://b:2", "c", 1}},
		"lowercase alone":     {env: map[string]string{"http_proxy": "http://a:1", "https_proxy": "http://b:2", "no_proxy": "c"}, want: proxyArgs{"http://a:1", "http://b:2", "c", 1}},
		"lowercase wins":      {env: map[string]string{"HTTPS_PROXY": "http://up:1", "https_proxy": "http://low:2"}, want: proxyArgs{https: "http://low:2", calls: 1}},
		"empty lowercase":     {env: map[string]string{"https_proxy": "", "HTTPS_PROXY": "http://up:2"}, want: proxyArgs{https: "http://up:2", calls: 1}},
		"empty both is unset": {env: map[string]string{"NO_PROXY": "", "no_proxy": ""}, want: proxyArgs{calls: 1}},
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

// TestProxyReadsTheProcessEnvironment pins that the package-level Proxy is
// the zero Source's: it reads the process environment.
func TestProxyReadsTheProcessEnvironment(t *testing.T) {
	t.Setenv("https_proxy", "http://env:3")
	var got proxyArgs
	if _, err := Proxy(recordProxy(&got, nil)); err != nil || got.https != "http://env:3" || got.calls != 1 {
		t.Errorf("Proxy = %v, build got %+v; want https http://env:3, one call", err, got)
	}
}

// TestProxyRefusalShowsNoValue checks the refusal for each key: it names
// the keys that supplied a value, keeps a clean reason from build, wraps
// nothing, and when build's error carries a value in a spelling url.Parse
// or httpproxy writes (raw, %q-quoted, its userinfo, its password, written
// or encoded), shows "[redacted]" in its place.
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
			if errors.Unwrap(err) != nil {
				t.Errorf("Proxy = %v, want it to wrap nothing", err)
			}
		})
		parseErr := &url.Error{Op: "parse", URL: value + "\n", Err: errors.New("net/url: invalid control character in URL")}
		for name, leaky := range map[string]error{
			"url.Parse's quoted error": parseErr,
			"the raw value":            errors.New("bad proxy " + value),
			"the userinfo":             errors.New("bad userinfo bob:" + password),
			"the password alone":       errors.New("rejected password " + password),
			"the password as written":  errors.New("rejected password hun%22ter2"),
			"the userinfo as written":  errors.New("bad userinfo bob:hun%22ter2"),
		} {
			t.Run(key+" "+name, func(t *testing.T) {
				_, err := src.Proxy(recordProxy(&got, leaky))
				if err == nil {
					t.Fatal("Proxy = nil, want the refusal")
				}
				if strings.Contains(err.Error(), "ter2") || errors.Unwrap(err) != nil {
					t.Errorf("Proxy error = %q, unwrap %v; want no password and nothing wrapped", err, errors.Unwrap(err))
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
		if err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("Proxy error = %q; want no password", err)
		}
	})
	t.Run("a value with a carriage return", func(t *testing.T) {
		v := "http://bob:hunter2@proxy:3128\r"
		src := Source{Lookup: mapLookup(map[string]string{"HTTPS_PROXY": v})}
		_, err := src.Proxy(func(_, hs, _ string) (int, error) {
			return 0, errors.New("bad proxy " + strings.ReplaceAll(hs, "\r", " "))
		})
		if err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("Proxy error = %q; want no password", err)
		}
	})
	t.Run("a value url.Parse refuses", func(t *testing.T) {
		// A CR fails url.Parse, so only the forms read from the value as
		// written can hide it: its single-line spelling, and its password.
		for name, tc := range map[string]struct{ value, leak, hidden string }{
			"the single-line spelling": {"http://bob@host.example:3128\r", "bad proxy http://bob@host.example:3128 ", "host.example"},
			"the password as written":  {"http://bob:hunter2@proxy:3128\r", "rejected password hunter2", "hunter2"},
		} {
			src := Source{Lookup: mapLookup(map[string]string{"HTTPS_PROXY": tc.value})}
			_, err := src.Proxy(func(string, string, string) (int, error) { return 0, errors.New(tc.leak) })
			if err == nil || strings.Contains(err.Error(), tc.hidden) {
				t.Errorf("%s: Proxy error = %q; want %q hidden", name, err, tc.hidden)
			}
		}
	})
	t.Run("a percent-encoded password", func(t *testing.T) {
		v := "http://bob:p%40ss@proxy:3128"
		src := Source{Lookup: mapLookup(map[string]string{"https_proxy": v})}
		for _, leak := range []string{"rejected password p@ss", "rejected password p%40ss", "bad userinfo bob:p%40ss"} {
			_, err := src.Proxy(func(string, string, string) (int, error) { return 0, errors.New(leak) })
			if err == nil || strings.Contains(err.Error(), "p@ss") || strings.Contains(err.Error(), "p%40ss") {
				t.Errorf("%s: Proxy error = %q; want the password redacted", leak, err)
			}
		}
	})
	t.Run("a username alone is not redacted", func(t *testing.T) {
		v := "http://proxy@internal:3128"
		src := Source{Lookup: mapLookup(map[string]string{"HTTPS_PROXY": v})}
		clean := errors.New("proxy: path not allowed")
		_, err := src.Proxy(func(string, string, string) (int, error) { return 0, clean })
		if err == nil || err.Error() != "environment variable HTTPS_PROXY: proxy: path not allowed" {
			t.Errorf("Proxy error = %q; want build's clean reason", err)
		}
	})
	t.Run("a password with no scheme", func(t *testing.T) {
		// httpproxy retries a value with no scheme as http://value.
		src := Source{Lookup: mapLookup(map[string]string{"HTTPS_PROXY": "bob:hun%22ter2@proxy:3128"})}
		_, err := src.Proxy(func(string, string, string) (int, error) { return 0, errors.New(`rejected password hun"ter2`) })
		if err == nil || strings.Contains(err.Error(), "ter2") {
			t.Errorf("Proxy error = %q; want the password redacted", err)
		}
	})
	t.Run("a raw no_proxy value", func(t *testing.T) {
		src := Source{Lookup: mapLookup(map[string]string{"NO_PROXY": `int"ernal`})}
		_, err := src.Proxy(func(_, _, n string) (int, error) { return 0, errors.New("no proxy " + n) })
		if err == nil || strings.Contains(err.Error(), "ernal") {
			t.Errorf("Proxy error = %q; want the value redacted", err)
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
