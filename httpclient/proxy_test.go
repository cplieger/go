package httpclient_test

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/httpclient/v2"
	"github.com/cplieger/go/httpclient/v2/certtest"
	"github.com/cplieger/go/httpclient/v2/internal/wrapglobal"
	"github.com/cplieger/go/proxyrule"
)

// proxyTarget is a host no resolver answers (RFC 6761), so a direct dial
// fails at once and only a proxy can have seen the request.
const proxyTarget = "proxied.invalid"

// proxyHit is one request a recordingProxy received.
type proxyHit struct {
	method, target, auth string
}

// recordingProxy records every request, a CONNECT or an absolute-form one,
// and refuses it with 407.
type recordingProxy struct {
	*httptest.Server
	mu   sync.Mutex
	hits []proxyHit
}

func newRecordingProxy(t *testing.T) *recordingProxy {
	t.Helper()
	p := &recordingProxy{}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.hits = append(p.hits, proxyHit{r.Method, r.RequestURI, r.Header.Get("Proxy-Authorization")})
		p.mu.Unlock()
		w.WriteHeader(http.StatusProxyAuthRequired)
	}))
	t.Cleanup(p.Close)
	return p
}

func (p *recordingProxy) received() []proxyHit {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]proxyHit(nil), p.hits...)
}

// transportBuilders builds a transport through each constructor that takes
// TransportOption.
func transportBuilders(t *testing.T) map[string]func(...httpclient.TransportOption) *http.Transport {
	t.Helper()
	pem := certtest.SelfSignedCA(t)
	must := func(tr *http.Transport, err error) *http.Transport {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return tr
	}
	return map[string]func(...httpclient.TransportOption) *http.Transport{
		"New": func(opts ...httpclient.TransportOption) *http.Transport {
			tr, ok := httpclient.New(5*time.Second, opts...).Transport.(*http.Transport)
			if !ok {
				t.Fatal("New's client has no *http.Transport")
			}
			return tr
		},
		"Transport": httpclient.Transport,
		"CATransport": func(opts ...httpclient.TransportOption) *http.Transport {
			return must(httpclient.CATransport(pem, opts...))
		},
	}
}

func setProxyEnv(t *testing.T, proxyURL string) {
	t.Helper()
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		t.Setenv(k, proxyURL)
	}
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
}

// ProxyFromEnvironment reads the environment once per process, so the
// listener check fails only when this test is the first to consult it; the
// Proxy field check fails either way.
func TestTransports_dial_direct_despite_proxy_environment(t *testing.T) {
	proxy := newRecordingProxy(t)
	setProxyEnv(t, proxy.URL)
	for name, build := range transportBuilders(t) {
		t.Run(name, func(t *testing.T) {
			tr := build()
			if tr.Proxy != nil {
				t.Error("transport has a Proxy function, want none")
			}
			get(t, &http.Client{Transport: tr, Timeout: 5 * time.Second}, "https://"+proxyTarget+"/")
			if hits := proxy.received(); len(hits) != 0 {
				t.Errorf("proxy from HTTPS_PROXY received %+v, want nothing", hits)
			}
		})
	}
}

func TestRetryRoundTripper_nil_base_dials_direct_despite_proxy_environment(t *testing.T) {
	proxy := newRecordingProxy(t)
	setProxyEnv(t, proxy.URL)
	cfg := httpclient.TransportConfig{MaxAttempts: 1}
	for name, client := range map[string]*http.Client{
		"NewRetryRoundTripper": {Transport: httpclient.NewRetryRoundTripper(nil, cfg)},
		"NewRetry":             httpclient.NewRetry(nil, httpclient.DefaultRedirectPolicy, cfg),
		"zero value":           {Transport: &httpclient.RetryRoundTripper{}},
	} {
		t.Run(name, func(t *testing.T) {
			client.Timeout = 5 * time.Second
			get(t, client, "https://"+proxyTarget+"/")
			if hits := proxy.received(); len(hits) != 0 {
				t.Errorf("proxy from HTTPS_PROXY received %+v, want nothing", hits)
			}
		})
	}
}

func TestTransports_WithProxy_dials_through_the_proxy(t *testing.T) {
	for name, build := range transportBuilders(t) {
		t.Run(name, func(t *testing.T) {
			proxy := newRecordingProxy(t)
			fn, err := httpclient.ProxyFunc("", proxy.URL, "")
			if err != nil {
				t.Fatal(err)
			}
			tr := build(httpclient.WithProxy(fn))
			get(t, &http.Client{Transport: tr, Timeout: 5 * time.Second}, "https://"+proxyTarget+"/")
			want := []proxyHit{{method: http.MethodConnect, target: proxyTarget + ":443"}}
			if hits := proxy.received(); len(hits) != 1 || hits[0] != want[0] {
				t.Errorf("proxy received %+v, want %+v", hits, want)
			}
		})
	}
}

// The test changes the global's fields and then replaces the global, both
// after httpclient's init: a transport built afterwards must not dial through
// the changed DialContext, reach the changed Proxy or send through the
// replacement.
func TestTransports_ignore_DefaultTransport_changed_after_init(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(srv.Close)
	proxy := newRecordingProxy(t)
	proxyURL, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	global, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		t.Fatal("http.DefaultTransport is not *http.Transport")
	}
	savedProxy, savedDial := global.Proxy, global.DialContext
	t.Cleanup(func() {
		http.DefaultTransport = global
		global.Proxy, global.DialContext = savedProxy, savedDial
	})
	var dials atomic.Int64
	global.Proxy = http.ProxyURL(proxyURL)
	global.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		dials.Add(1)
		return savedDial(ctx, network, addr)
	}
	wrapper := &wrapglobal.Transport{RoundTripper: global}
	for _, change := range []string{"fields changed", "replaced"} {
		if change == "replaced" {
			http.DefaultTransport = wrapper
		}
		for name, build := range transportBuilders(t) {
			tr := build()
			t.Run(change+"/"+name, func(t *testing.T) {
				req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, http.NoBody)
				if err != nil {
					t.Fatal(err)
				}
				resp, err := (&http.Client{Transport: tr, Timeout: 5 * time.Second}).Do(req)
				if err != nil {
					t.Fatal(err)
				}
				resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					t.Errorf("status %d, want 200", resp.StatusCode)
				}
				if n := dials.Swap(0); n != 0 {
					t.Errorf("the global's DialContext ran %d times, want 0", n)
				}
				if n := wrapper.Requests.Swap(0); n != 0 {
					t.Errorf("the replacement carried %d requests, want 0", n)
				}
			})
		}
	}
	if hits := proxy.received(); len(hits) != 0 {
		t.Errorf("proxy set on http.DefaultTransport received %+v, want nothing", hits)
	}
}

func TestProxyFunc_routes_requests(t *testing.T) {
	const (
		httpProxy  = "http://Zx9Q:Wq7Kp3Vm@plain.proxy.example:3128"
		httpsProxy = "https://tls.proxy.example/"
	)
	cases := []struct {
		name, httpProxy, httpsProxy, noProxy string
		request                              string
		want                                 string
	}{
		{"http_request_takes_http_proxy_with_userinfo", httpProxy, httpsProxy, "", "http://api.example/x", httpProxy},
		{"https_request_takes_https_proxy_without_port", httpProxy, httpsProxy, "", "https://api.example/x", httpsProxy},
		{"https_proxy_with_port_and_userinfo", "", "https://u:p@tls.proxy.example:8443", "", "https://api.example/", "https://u:p@tls.proxy.example:8443"},
		{"http_proxy_without_port_or_userinfo", "http://plain.proxy.example", "", "", "http://api.example/", "http://plain.proxy.example"},
		{"https_request_does_not_fall_back_to_http_proxy", httpProxy, "", "", "https://api.example/", ""},
		{"all_empty_answers_nil", "", "", "", "https://api.example/", ""},
		{"no_proxy_domain_excludes_subdomain", httpProxy, httpsProxy, "internal.example", "https://api.internal.example/", ""},
		{"no_proxy_leaves_other_hosts", httpProxy, httpsProxy, "internal.example", "https://api.example/", httpsProxy},
		{"no_proxy_cidr", httpProxy, httpsProxy, "10.0.0.0/8", "http://10.1.2.3/", ""},
		{"no_proxy_star", httpProxy, httpsProxy, "*", "https://api.example/", ""},
		{"loopback_v4_never_proxied", httpProxy, httpsProxy, "", "http://127.0.0.1:8080/", ""},
		{"loopback_v6_never_proxied", httpProxy, httpsProxy, "", "https://[::1]/", ""},
		{"localhost_never_proxied", httpProxy, httpsProxy, "", "https://localhost:8443/", ""},
		{"zoned_link_local_http_proxy", "http://[fe80::1%25eth0]:3128", "", "", "http://api.example/x", "http://[fe80::1%25eth0]:3128"},
		{"zoned_link_local_https_proxy", "", "https://u:p@[fe80::1%25en0]:8443", "", "https://api.example/x", "https://u:p@[fe80::1%25en0]:8443"},
		{"zoned_link_local_socks5_proxy", "", "socks5://[fe80::1%25eth0]:1080", "", "https://api.example/x", "socks5://[fe80::1%25eth0]:1080"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fn, err := httpclient.ProxyFunc(tc.httpProxy, tc.httpsProxy, tc.noProxy)
			if err != nil {
				t.Fatalf("ProxyFunc: %v", err)
			}
			req, err := http.NewRequest(http.MethodGet, tc.request, http.NoBody)
			if err != nil {
				t.Fatal(err)
			}
			got, err := fn(req)
			if err != nil {
				t.Fatalf("proxy func: %v", err)
			}
			if gotS := urlString(got); gotS != tc.want {
				t.Errorf("proxy for %s = %q, want %q", tc.request, gotS, tc.want)
			}
		})
	}
}

func urlString(u *url.URL) string {
	if u == nil {
		return ""
	}
	return u.String()
}

// Each value's scheme is mixed-case, which url.Parse accepts, so no 4-byte
// run of it can match the error's own lower-case words by coincidence.
func TestProxyFunc_refuses_without_echoing_the_value(t *testing.T) {
	const cred = "Zx9Q:Wq7Kp3Vm@"
	cases := []struct {
		name   string
		value  string
		reason proxyrule.Reason
	}{
		{"bare_host_port", cred + "Yj4Rt8.Lk2:3128", proxyrule.NoScheme},
		{"bare_host", "Yj4Rt8.Lk2", proxyrule.NoScheme},
		{"unparsable_port", "hTTp://" + cred + "Yj4Rt8.Lk2:31x8", proxyrule.Unparsable},
		{"ftp_scheme", "fTp://" + cred + "Yj4Rt8.Lk2:2121", proxyrule.UnsupportedScheme},
		{"socks4_scheme", "sOcKs4://" + cred + "Yj4Rt8.Lk2:1080", proxyrule.UnsupportedScheme},
		{"no_host", "hTTp://" + cred + ":3128", proxyrule.NoHost},
		{"port_out_of_range", "hTTpS://" + cred + "Yj4Rt8.Lk2:99999", proxyrule.BadPort},
		{"port_zero", "hTTp://" + cred + "Yj4Rt8.Lk2:0", proxyrule.BadPort},
		{"path", "hTTp://" + cred + "Yj4Rt8.Lk2:3128/Pq7Zt", proxyrule.HasPath},
		{"query", "hTTp://" + cred + "Yj4Rt8.Lk2:3128?Qz7k=Vb3n", proxyrule.HasQuery},
		{"empty_query", "hTTp://" + cred + "Yj4Rt8.Lk2:3128?", proxyrule.HasQuery},
		{"fragment", "hTTp://" + cred + "Yj4Rt8.Lk2:3128#Fr4gZ", proxyrule.HasFragment},
		{"hyphen_label", "hTTp://" + cred + "-Yj4Rt8.Lk2:3128", proxyrule.BadHost},
		{"numeric_last_label", "hTTp://" + cred + "Yj4Rt8.2130706433:3128", proxyrule.BadHost},
		{"colon_in_user", "hTTp://Zx9Q%3AWq7K:p3Vm@Yj4Rt8.Lk2:3128", proxyrule.BadUserinfo},
		{"socks5_empty_user", "sOcKs5://:Wq7Kp3Vm@Yj4Rt8.Lk2:1080", proxyrule.BadUserinfo},
		{"socks5h_empty_user", "sOcKs5h://:Wq7Kp3Vm@Yj4Rt8.Lk2:1080", proxyrule.BadUserinfo},
		{"socks5_path", "sOcKs5://" + cred + "Yj4Rt8.Lk2:1080/Pq7Zt", proxyrule.HasPath},
		{"socks5h_query", "sOcKs5h://" + cred + "Yj4Rt8.Lk2:1080?Qz7k=Vb3n", proxyrule.HasQuery},
		{"socks5h_fragment", "sOcKs5h://" + cred + "Yj4Rt8.Lk2:1080#Fr4gZ", proxyrule.HasFragment},
	}
	for _, tc := range cases {
		for _, input := range []httpclient.ProxyInput{httpclient.ProxyHTTP, httpclient.ProxyHTTPS} {
			t.Run(tc.name+"_"+input.String(), func(t *testing.T) {
				httpValue, httpsValue := tc.value, ""
				if input == httpclient.ProxyHTTPS {
					httpValue, httpsValue = "", tc.value
				}
				fn, err := httpclient.ProxyFunc(httpValue, httpsValue, "")
				if fn != nil {
					t.Error("ProxyFunc returned a function alongside a refusal")
				}
				pe, ok := errors.AsType[*httpclient.ProxyError](err)
				if !ok {
					t.Fatalf("err = %v, want a *ProxyError", err)
				}
				if pe.Input != input || pe.Reason != tc.reason {
					t.Errorf("ProxyError = {%v %v}, want {%v %v}", pe.Input, pe.Reason, input, tc.reason)
				}
				for _, rendered := range []string{err.Error(), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err), pe.ProxyReason()} {
					if run := sharedRun(rendered, tc.value, 4); run != "" {
						t.Errorf("rendering %q contains %q from the value", rendered, run)
					}
				}
			})
		}
	}
}

func TestProxyFunc_accepts_and_routes_every_dialable_scheme(t *testing.T) {
	authorities := map[string]struct{ userinfo, port string }{
		"host":          {"", ""},
		"port":          {"", ":1080"},
		"userinfo":      {"Zx9Q:Wq7Kp3Vm@", ""},
		"userinfo_port": {"Zx9Q:Wq7Kp3Vm@", ":1080"},
	}
	routes := []struct{ request, via string }{
		{"http://api.example/x", "http"},
		{"https://api.example/x", "https"},
		{"http://api.internal.example/x", ""},
		{"https://api.internal.example/x", ""},
		{"https://127.0.0.1/x", ""},
	}
	for _, scheme := range []string{"http", "https", "socks5", "socks5h"} {
		for name, a := range authorities {
			t.Run(scheme+"_"+name, func(t *testing.T) {
				proxies := map[string]string{
					"http":  scheme + "://" + a.userinfo + "plain.proxy.example" + a.port,
					"https": scheme + "://" + a.userinfo + "tls.proxy.example" + a.port,
				}
				fn, err := httpclient.ProxyFunc(proxies["http"], proxies["https"], "internal.example")
				if err != nil {
					t.Fatalf("ProxyFunc: %v", err)
				}
				for _, r := range routes {
					req, err := http.NewRequest(http.MethodGet, r.request, http.NoBody)
					if err != nil {
						t.Fatal(err)
					}
					got, err := fn(req)
					if err != nil {
						t.Fatalf("proxy func: %v", err)
					}
					if gotS := urlString(got); gotS != proxies[r.via] {
						t.Errorf("proxy for %s = %q, want %q", r.request, gotS, proxies[r.via])
					}
				}
			})
		}
	}
}

// Every character net/url refuses makes url.Parse quote the whole value in
// its error, so each must come back as a fixed reason with no cause.
func TestProxyFunc_unparsable_value_wraps_nothing(t *testing.T) {
	const password = "s3cretPW"
	values := map[string]string{
		"trailing_newline": "http://user:" + password + "@proxy.example:3128\n",
		"control_char":     "http://user:" + password + "@proxy.ex\x01ample:3128",
		"space":            "http://user:" + password + "@proxy example:3128",
	}
	for name, value := range values {
		for _, input := range []httpclient.ProxyInput{httpclient.ProxyHTTP, httpclient.ProxyHTTPS} {
			t.Run(name+"_"+input.String(), func(t *testing.T) {
				httpValue, httpsValue := value, ""
				if input == httpclient.ProxyHTTPS {
					httpValue, httpsValue = "", value
				}
				_, err := httpclient.ProxyFunc(httpValue, httpsValue, "")
				pe, ok := errors.AsType[*httpclient.ProxyError](err)
				if !ok {
					t.Fatalf("err = %v, want a *ProxyError", err)
				}
				if pe.Input != input || pe.Reason != proxyrule.Unparsable {
					t.Errorf("ProxyError = {%v %v}, want {%v unparsable}", pe.Input, pe.Reason, input)
				}
				if inner := errors.Unwrap(err); inner != nil {
					t.Errorf("errors.Unwrap = %v, want nil", inner)
				}
				for _, rendered := range []string{err.Error(), fmt.Sprintf("%+v", err)} {
					if run := sharedRun(rendered, value, 4); run != "" {
						t.Errorf("rendering %q contains %q from the value", rendered, run)
					}
				}
			})
		}
		// noProxy is handed to httpproxy unchecked, so no error exists to carry it.
		t.Run(name+"_no_proxy", func(t *testing.T) {
			fn, err := httpclient.ProxyFunc("", "", value)
			if err != nil {
				t.Fatalf("ProxyFunc refused noProxy: %v", err)
			}
			req, _ := http.NewRequest(http.MethodGet, "https://api.example/", http.NoBody)
			if got, err := fn(req); got != nil || err != nil {
				t.Errorf("proxy func = (%v, %v), want (nil, nil)", got, err)
			}
		})
	}
}

func TestProxyError_ProxyReason_is_the_fixed_reason_text(t *testing.T) {
	want := map[proxyrule.Reason]string{
		proxyrule.NoScheme:          "no_scheme",
		proxyrule.Unparsable:        "unparsable",
		proxyrule.UnsupportedScheme: "unsupported_scheme",
		proxyrule.NoHost:            "no_host",
		proxyrule.BadPort:           "bad_port",
		proxyrule.HasPath:           "has_path",
		proxyrule.HasQuery:          "has_query",
		proxyrule.HasFragment:       "has_fragment",
		proxyrule.BadHost:           "bad_host",
		proxyrule.BadUserinfo:       "bad_userinfo",
		proxyrule.Reason(0):         "Reason(0)",
		proxyrule.Reason(99):        "Reason(99)",
	}
	for reason, text := range want {
		t.Run(text, func(t *testing.T) {
			for _, input := range []httpclient.ProxyInput{httpclient.ProxyHTTP, httpclient.ProxyHTTPS} {
				e := &httpclient.ProxyError{Input: input, Reason: reason}
				if got := e.ProxyReason(); got != text {
					t.Errorf("ProxyReason() = %q, want %q", got, text)
				}
			}
		})
	}
	// Every refusal ProxyFunc returns answers a reason from the table and no
	// part of the value.
	const value = "hTTp://Zx9Q:Wq7Kp3Vm@Yj4Rt8.Lk2:3128/Pq7Zt"
	_, err := httpclient.ProxyFunc("", value, "")
	pe, ok := errors.AsType[*httpclient.ProxyError](err)
	if !ok {
		t.Fatalf("err = %v, want a *ProxyError", err)
	}
	if got := pe.ProxyReason(); got != "has_path" || sharedRun(got, value, 4) != "" {
		t.Errorf("ProxyReason() = %q, want has_path with no part of the value", got)
	}
}

func TestProxyError_nil_receiver_renders_fixed_fallback(t *testing.T) {
	var e *httpclient.ProxyError
	if got := e.Error(); got != "httpclient: invalid proxy setting" {
		t.Errorf("nil Error() = %q, want the fixed fallback", got)
	}
	if got := e.ProxyReason(); got != "not a valid proxy setting" {
		t.Errorf("nil ProxyReason() = %q, want the fixed fallback", got)
	}
}

// proxyrule.ParseURL returns only a bare *proxyrule.Error today, so these
// rows feed the refusal's reason the errors it must still refuse if that
// changes.
func TestProxyFunc_refusal_reason_of_any_parse_error(t *testing.T) {
	var typedNil *proxyrule.Error
	cases := map[string]struct {
		err  error
		want proxyrule.Reason
	}{
		"rule":         {&proxyrule.Error{Reason: proxyrule.BadHost}, proxyrule.BadHost},
		"wrapped_rule": {fmt.Errorf("parse: %w", &proxyrule.Error{Reason: proxyrule.HasPath}), proxyrule.HasPath},
		"typed_nil":    {typedNil, proxyrule.Unparsable},
		"unrelated":    {errors.New("not a rule"), proxyrule.Unparsable},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := httpclient.SettingReason(tc.err); got != tc.want {
				t.Errorf("reason = %v, want %v", got, tc.want)
			}
		})
	}
}

// A typed-nil *ProxyError in the error interface is non-nil to the caller.
func TestProxyFunc_success_returns_untyped_nil_error(t *testing.T) {
	for _, values := range [][3]string{
		{"", "", ""},
		{"http://proxy.example:3128", "https://u:p@proxy.example/", "internal.example"},
		{"", "", "internal.example"},
	} {
		fn, err := httpclient.ProxyFunc(values[0], values[1], values[2])
		if err != nil {
			t.Errorf("ProxyFunc(%q) err = %#v, want a nil interface", values, err)
		}
		if fn == nil {
			t.Errorf("ProxyFunc(%q) returned no function", values)
		}
	}
}

// sharedRun returns the first n-byte run of value that text contains, or "".
func sharedRun(text, value string, n int) string {
	for i := 0; i+n <= len(value); i++ {
		if strings.Contains(text, value[i:i+n]) {
			return value[i : i+n]
		}
	}
	return ""
}

func TestProxy_credentials_reach_the_proxy_and_no_error(t *testing.T) {
	const user, password = "Zx9Q", "Wq7Kp3Vm"
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+password))
	withCreds := func(t *testing.T, hostPort string) *http.Client {
		t.Helper()
		fn, err := httpclient.ProxyFunc("http://"+user+":"+password+"@"+hostPort, "http://"+user+":"+password+"@"+hostPort, "")
		if err != nil {
			t.Fatal(err)
		}
		return httpclient.New(5*time.Second, httpclient.WithProxy(fn))
	}
	assertClean := func(t *testing.T, err error) {
		t.Helper()
		if err == nil {
			t.Fatal("request succeeded, want an error")
		}
		for _, e := range []error{err, httpclient.LogSafeError(err)} {
			for _, rendered := range []string{e.Error(), fmt.Sprintf("%+v", e), fmt.Sprintf("%#v", e)} {
				if strings.Contains(rendered, password) || strings.Contains(rendered, wantAuth[len("Basic "):]) {
					t.Errorf("error rendering %q carries the proxy credential", rendered)
				}
			}
		}
	}

	t.Run("connect_refused_with_407", func(t *testing.T) {
		proxy := newRecordingProxy(t)
		client := withCreds(t, proxy.Listener.Addr().String())
		assertClean(t, get(t, client, "https://"+proxyTarget+"/"))
		_, err := httpclient.GetBytes(t.Context(), client, "https://"+proxyTarget+"/", httpclient.WithMaxAttempts(1), httpclient.WithLogger(discardLogger()))
		assertClean(t, err)
		want := proxyHit{method: http.MethodConnect, target: proxyTarget + ":443", auth: wantAuth}
		if hits := proxy.received(); len(hits) != 2 || hits[0] != want || hits[1] != want {
			t.Errorf("proxy received %+v, want two of %+v", hits, want)
		}
	})
	t.Run("absolute_form_refused_with_407", func(t *testing.T) {
		proxy := newRecordingProxy(t)
		client := withCreds(t, proxy.Listener.Addr().String())
		_, err := httpclient.GetBytes(t.Context(), client, "http://"+proxyTarget+"/x", httpclient.WithMaxAttempts(1), httpclient.WithLogger(discardLogger()))
		assertClean(t, err)
		want := proxyHit{method: http.MethodGet, target: "http://" + proxyTarget + "/x", auth: wantAuth}
		if hits := proxy.received(); len(hits) != 1 || hits[0] != want {
			t.Errorf("proxy received %+v, want %+v", hits, want)
		}
	})
	t.Run("proxy_unreachable", func(t *testing.T) {
		client := withCreds(t, closedPort(t))
		for _, target := range []string{"https://" + proxyTarget + "/", "http://" + proxyTarget + "/"} {
			assertClean(t, get(t, client, target))
			_, err := httpclient.GetBytes(t.Context(), client, target, httpclient.WithMaxAttempts(1), httpclient.WithLogger(discardLogger()))
			assertClean(t, err)
		}
	})
}

// proxyFuncVerdict is ProxyFunc's verdict on v as HTTP_PROXY: accept or the
// refusal's reason. v as HTTPS_PROXY must give the same verdict.
func proxyFuncVerdict(t *testing.T, v string) string {
	t.Helper()
	verdicts := map[httpclient.ProxyInput]string{}
	for input, values := range map[httpclient.ProxyInput][2]string{httpclient.ProxyHTTP: {v, ""}, httpclient.ProxyHTTPS: {"", v}} {
		verdicts[input] = "accept"
		if _, err := httpclient.ProxyFunc(values[0], values[1], ""); err != nil {
			pe, ok := errors.AsType[*httpclient.ProxyError](err)
			if !ok || pe.Input != input {
				t.Fatalf("ProxyFunc(%q as %v) = %v, want a *ProxyError for that input", v, input, err)
			}
			verdicts[input] = pe.ProxyReason()
		}
	}
	if verdicts[httpclient.ProxyHTTP] != verdicts[httpclient.ProxyHTTPS] {
		t.Errorf("ProxyFunc(%q) = %s as HTTP_PROXY, %s as HTTPS_PROXY", v, verdicts[httpclient.ProxyHTTP], verdicts[httpclient.ProxyHTTPS])
	}
	return verdicts[httpclient.ProxyHTTP]
}

// ProxyFunc accepts and refuses each proxy URL as the table says, and the
// rows reach every rule of the one grammar.
func TestProxyTable_ProxyFunc_verdict_per_url(t *testing.T) {
	seen := map[string]bool{}
	for i, r := range loadProxyTable(t).ProxyURLs {
		t.Run(strconv.Itoa(i), func(t *testing.T) {
			got := proxyFuncVerdict(t, r.URL)
			seen[got] = true
			if got != r.Verdict {
				t.Errorf("ProxyFunc(%q) = %s, want %s", r.URL, got, r.Verdict)
			}
		})
	}
	for r := proxyrule.NoScheme; !strings.HasPrefix(r.String(), "Reason("); r++ {
		if !seen[r.String()] {
			t.Errorf("no proxy_urls row is refused as %s", r)
		}
	}
}
