package envx

import (
	"errors"
	"fmt"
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
// uppercase, empty as unset, and build called once.
func TestProxyReadsTheKeys(t *testing.T) {
	for name, tc := range map[string]struct {
		env  map[string]string
		want proxyArgs
	}{
		"none set":              {env: map[string]string{}, want: proxyArgs{calls: 1}},
		"uppercase alone":       {env: map[string]string{"HTTP_PROXY": "http://a:1", "HTTPS_PROXY": "http://b:2", "NO_PROXY": "c"}, want: proxyArgs{"http://a:1", "http://b:2", "c", 1}},
		"lowercase alone":       {env: map[string]string{"http_proxy": "http://a:1", "https_proxy": "http://b:2", "no_proxy": "c"}, want: proxyArgs{"http://a:1", "http://b:2", "c", 1}},
		"lowercase wins":        {env: map[string]string{"HTTPS_PROXY": "http://up:1", "https_proxy": "http://low:2"}, want: proxyArgs{https: "http://low:2", calls: 1}},
		"empty lowercase":       {env: map[string]string{"https_proxy": "", "HTTPS_PROXY": "http://up:2"}, want: proxyArgs{https: "http://up:2", calls: 1}},
		"empty both is unset":   {env: map[string]string{"NO_PROXY": "", "no_proxy": ""}, want: proxyArgs{calls: 1}},
		"a blank value is kept": {env: map[string]string{"http_proxy": " ", "HTTP_PROXY": "http://up"}, want: proxyArgs{http: " ", calls: 1}},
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

// reasoned is a parser error that declares a fixed reason, as
// httpclient.ProxyError does.
type reasoned struct{ reason, text string }

func (e *reasoned) Error() string       { return e.text }
func (e *reasoned) ProxyReason() string { return e.reason }

// TestProxyRefusal checks the refusal: it names the key whose value alone is
// refused, shows the parser's declared reason or the fixed sentence, never
// the parser's text, and wraps nothing.
func TestProxyRefusal(t *testing.T) {
	const value = "http://bob:p@ss#w/rd@proxy:3128\n"
	// The error url.Parse gives a value with a control character, which
	// quotes the value with its password.
	parseErr := &url.Error{Op: "parse", URL: "http://bob:p@ss@proxy:3128\n", Err: errors.New("net/url: invalid control character in URL")}
	env := map[string]string{"https_proxy": value, "NO_PROXY": "internal"}
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"a declared reason":              {&reasoned{reason: "path not allowed", text: "bad " + value}, "environment variable https_proxy: path not allowed"},
		"a declared reason, wrapped":     {&url.Error{Op: "proxy", URL: value, Err: &reasoned{reason: "scheme not allowed", text: value}}, "environment variable https_proxy: scheme not allowed"},
		"url.Parse's error":              {parseErr, "environment variable https_proxy: not a valid proxy setting"},
		"free text holding the password": {errors.New("rejected password p@ss#w/rd"), "environment variable https_proxy: not a valid proxy setting"},
		"a declared reason, joined":      {errors.Join(errors.New("free "+value), &reasoned{reason: "host not allowed", text: value}), "environment variable https_proxy: host not allowed"},
		"a declared reason, two levels":  {fmt.Errorf("outer: %w", fmt.Errorf("inner %s: %w", value, &reasoned{reason: "port not allowed", text: value})), "environment variable https_proxy: port not allowed"},
		"an empty declared reason":       {&reasoned{reason: "", text: value}, "environment variable https_proxy: not a valid proxy setting"},
	} {
		t.Run(name, func(t *testing.T) {
			v, err := Source{Lookup: mapLookup(env)}.Proxy(func(string, string, string) (int, error) { return 7, tc.err })
			if err == nil || err.Error() != tc.want {
				t.Errorf("Proxy error = %q, want %q", err, tc.want)
			}
			if v != 0 {
				t.Errorf("Proxy value = %d on a refusal, want the zero value", v)
			}
			assertErrorOmits(t, err, "p@ss")
		})
	}
	t.Run("the refused key among valid ones", func(t *testing.T) {
		env := map[string]string{"HTTP_PROXY": "http://ok:1", "https_proxy": "bad:3128", "no_proxy": "internal"}
		build := func(h, hs, _ string) (int, error) {
			switch {
			case hs == "bad:3128" && h != "": // the joint call's reason differs from the alone call's
				return 0, &reasoned{reason: "joint", text: hs}
			case hs == "bad:3128":
				return 0, &reasoned{reason: "no_scheme", text: hs}
			}
			return 1, nil
		}
		_, err := Source{Lookup: mapLookup(env)}.Proxy(build)
		if want := "environment variable https_proxy: no_scheme"; err == nil || err.Error() != want {
			t.Errorf("Proxy error = %q, want %q", err, want)
		}
	})
	t.Run("a refusal no single value causes names every set key", func(t *testing.T) {
		env := map[string]string{"HTTP_PROXY": "http://a:1", "https_proxy": "http://b:1"}
		build := func(h, hs, _ string) (int, error) {
			if h != "" && hs != "" {
				return 7, &reasoned{reason: "conflict", text: h + hs}
			}
			return 1, nil
		}
		v, err := Source{Lookup: mapLookup(env)}.Proxy(build)
		if want := "environment variable HTTP_PROXY, https_proxy: conflict"; err == nil || err.Error() != want {
			t.Errorf("Proxy error = %q, want %q", err, want)
		}
		if v != 0 {
			t.Errorf("Proxy value = %d on a refusal, want the zero value", v)
		}
	})
	t.Run("no key set", func(t *testing.T) {
		var got proxyArgs
		_, err := Source{Lookup: mapLookup(map[string]string{})}.Proxy(recordProxy(&got, errors.New("bad")))
		if err == nil || err.Error() != "outbound proxy settings: not a valid proxy setting" || strings.Contains(err.Error(), "bad") {
			t.Errorf("Proxy error = %q", err)
		}
	})
	t.Run("no key set, a declared reason", func(t *testing.T) {
		var got proxyArgs
		_, err := Source{Lookup: mapLookup(map[string]string{})}.Proxy(recordProxy(&got, &reasoned{reason: "no_scheme", text: "bad"}))
		if want := "outbound proxy settings: no_scheme"; err == nil || err.Error() != want {
			t.Errorf("Proxy error = %q, want %q", err, want)
		}
		assertErrorOmits(t, err, "bad")
	})
}
