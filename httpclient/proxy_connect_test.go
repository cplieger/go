package httpclient_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/httpclient/v2"
)

// The proxy login, the reason phrase a test proxy answers with and the name
// no resolver answers are distinctive, so a leak is found by substring.
const (
	connectUser   = "pxuser-Kq4w"
	connectPass   = "pw-Zq7rLx3vT9" // gitleaks:allow
	connectPhrase = "Tunnel Shut Fq2"
	unknownProxy  = "proxy-pc.invalid"
)

// proxyTable is testdata/ssrf_proxy_table.json, which ssrf's suite reads too.
type proxyTable struct {
	Reasons        []reasonRow        `json:"reasons"`
	ConnectAnswers []connectAnswerRow `json:"connect_answers"`
	DialFailures   []dialFailureRow   `json:"dial_failures"`
	ProxyURLs      []proxyURLRow      `json:"proxy_urls"`
}

type reasonRow struct {
	HTTPClient string `json:"httpclient"`
	SSRF       string `json:"ssrf"`
}

type connectAnswerRow struct {
	HTTPClient string `json:"httpclient"`
	SSRF       string `json:"ssrf"`
	Cause      string `json:"cause"`
	Note       string `json:"note"`
	Status     int    `json:"status"`
	Transient  bool   `json:"transient"`
}

type dialFailureRow struct {
	Fixture    string `json:"fixture"`
	Scheme     string `json:"scheme"`
	HTTPClient string `json:"httpclient"`
	SSRF       string `json:"ssrf"`
	Cause      string `json:"cause"`
	Transient  bool   `json:"transient"`
}

// proxyURLRow is one proxy URL with ProxyFunc's verdict (accept or a
// ProxyReason name) and CheckProxyURL's (accept, a ProxyReason label, or
// parse_error when url.Parse refuses it).
type proxyURLRow struct {
	URL           string `json:"url"`
	ProxyFunc     string `json:"proxy_func"`
	CheckProxyURL string `json:"check_proxy_url"`
	Relation      string `json:"relation"`
}

func loadProxyTable(t *testing.T) proxyTable {
	t.Helper()
	b, err := os.ReadFile("testdata/ssrf_proxy_table.json")
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var tbl proxyTable
	if err := dec.Decode(&tbl); err != nil {
		t.Fatalf("testdata/ssrf_proxy_table.json: %v", err)
	}
	return tbl
}

// proxyConnectReasoner is the method set of *httpclient.ProxyConnectError.
type proxyConnectReasoner interface {
	error
	ProxyConnectReason() string
}

// Every reason is named once, as ssrf's label behind "proxy_", and is what at
// least one fixture row produces.
func TestProxyTable_reasons_are_ssrf_labels_and_all_exercised(t *testing.T) {
	tbl := loadProxyTable(t)
	declared := map[string]bool{}
	for _, r := range tbl.Reasons {
		if r.HTTPClient != "proxy_"+r.SSRF {
			t.Errorf("reason %q pairs with ssrf %q, want proxy_<ssrf label>", r.HTTPClient, r.SSRF)
		}
		if declared[r.HTTPClient] {
			t.Errorf("reason %q listed twice", r.HTTPClient)
		}
		declared[r.HTTPClient] = true
	}
	used := map[string]bool{}
	for _, r := range tbl.ConnectAnswers {
		used[r.HTTPClient] = true
	}
	for _, r := range tbl.DialFailures {
		used[r.HTTPClient] = true
	}
	for name := range used {
		if !declared[name] {
			t.Errorf("a fixture row produces %q, which reasons does not list", name)
		}
	}
	for name := range declared {
		if !used[name] {
			t.Errorf("no fixture row produces reason %q", name)
		}
	}
}

// connectAnswerProxy answers every CONNECT with status and connectPhrase,
// then holds the connection until the client closes it.
func connectAnswerProxy(t *testing.T, status int) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(10 * time.Second))
				br := bufio.NewReader(c)
				for {
					line, err := br.ReadString('\n')
					if err != nil {
						return
					}
					if line == "\r\n" {
						break
					}
				}
				_, _ = fmt.Fprintf(c, "HTTP/1.1 %d %s\r\nContent-Length: 0\r\n\r\n", status, connectPhrase)
				_, _ = io.Copy(io.Discard, c)
			}()
		}
	}()
	return ln.Addr().String()
}

// untrustedTLSProxy is an https listener whose certificate no transport
// under test trusts.
func untrustedTLSProxy(t *testing.T) string {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().String()
}

// alertingTLSProxy answers every TLS ClientHello with a fatal
// handshake_failure alert record (RFC 5246 section 7.2), before any
// certificate is sent.
func alertingTLSProxy(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(10 * time.Second))
				_, _ = c.Read(make([]byte, 1024))
				_, _ = c.Write([]byte{0x15, 0x03, 0x03, 0x00, 0x02, 0x02, 0x28})
				_, _ = io.Copy(io.Discard, c)
			}()
		}
	}()
	return ln.Addr().String()
}

// proxyCase is one proxy failure and what every door must report for it.
type proxyCase struct {
	proxy     *url.URL
	reason    string
	cause     string
	markers   []string
	transient bool
	dial      bool
}

func connectCase(t *testing.T, r connectAnswerRow) proxyCase {
	t.Helper()
	addr := connectAnswerProxy(t, r.Status)
	return proxyCase{
		proxy:  &url.URL{Scheme: "http", User: url.UserPassword(connectUser, connectPass), Host: addr},
		reason: r.HTTPClient, cause: r.Cause, transient: r.Transient,
		markers: markersFor(addr, connectPhrase, strconv.Itoa(r.Status)+" "+connectPhrase),
	}
}

func dialCase(t *testing.T, r dialFailureRow) proxyCase {
	t.Helper()
	var addr string
	switch r.Fixture {
	case "closed_port":
		addr = closedPort(t)
	case "unresolvable_name":
		addr = unknownProxy + ":3128"
	case "untrusted_certificate":
		addr = untrustedTLSProxy(t)
	case "tls_alert":
		addr = alertingTLSProxy(t)
	default:
		t.Fatalf("unknown fixture %q", r.Fixture)
	}
	return proxyCase{
		proxy:  &url.URL{Scheme: r.Scheme, User: url.UserPassword(connectUser, connectPass), Host: addr},
		reason: r.HTTPClient, cause: r.Cause, transient: r.Transient, dial: true,
		markers: markersFor(addr),
	}
}

func markersFor(addr string, more ...string) []string {
	host, port, _ := net.SplitHostPort(addr)
	return append([]string{connectUser, connectPass, addr, host, ":" + port}, more...)
}

// door is one way httpclient hands a caller the error of a proxied request.
// typed doors return the *ProxyConnectError for every failure; the raw
// net/http client returns it for a CONNECT answer only.
type door struct {
	run   func(t *testing.T, proxy func(*http.Request) (*url.URL, error), target string) error
	typed bool
}

func doors(t *testing.T) map[string]door {
	t.Helper()
	builders := transportBuilders(t)
	raw := func(build string) door {
		return door{run: func(t *testing.T, proxy func(*http.Request) (*url.URL, error), target string) error {
			t.Helper()
			return get(t, &http.Client{Transport: builders[build](httpclient.WithProxy(proxy)), Timeout: 5 * time.Second}, target)
		}}
	}
	once := httpclient.TransportConfig{MaxAttempts: -1}
	return map[string]door{
		"New client.Do":                   raw("New"),
		"CloneDefaultTransport client.Do": raw("CloneDefaultTransport"),
		"CATransport client.Do":           raw("CATransport"),
		"NewRetry": {typed: true, run: func(t *testing.T, proxy func(*http.Request) (*url.URL, error), target string) error {
			t.Helper()
			client := httpclient.NewRetry(builders["CloneDefaultTransport"](httpclient.WithProxy(proxy)), httpclient.DefaultRedirectPolicy, once)
			client.Timeout = 5 * time.Second
			return get(t, client, target)
		}},
		"NewRetryRoundTripper": {typed: true, run: func(t *testing.T, proxy func(*http.Request) (*url.URL, error), target string) error {
			t.Helper()
			rt := httpclient.NewRetryRoundTripper(builders["CATransport"](httpclient.WithProxy(proxy)), once)
			return get(t, &http.Client{Transport: rt, Timeout: 5 * time.Second}, target)
		}},
		"GetBytes": {typed: true, run: func(t *testing.T, proxy func(*http.Request) (*url.URL, error), target string) error {
			t.Helper()
			_, err := httpclient.GetBytes(t.Context(), httpclient.New(5*time.Second, httpclient.WithProxy(proxy)), target,
				httpclient.WithMaxAttempts(1), httpclient.WithLogger(discardLogger()))
			return err
		}},
		"Do": {typed: true, run: func(t *testing.T, proxy func(*http.Request) (*url.URL, error), target string) error {
			t.Helper()
			client := httpclient.New(5*time.Second, httpclient.WithProxy(proxy))
			_, err := httpclient.Do(t.Context(), func(ctx context.Context) (struct{}, error) {
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, http.NoBody)
				if err != nil {
					return struct{}{}, err
				}
				resp, err := client.Do(req)
				if err == nil {
					resp.Body.Close()
				}
				return struct{}{}, err
			}, httpclient.WithMaxAttempts(1), httpclient.WithLogger(discardLogger()))
			if err == nil {
				t.Fatal("Do succeeded, want a proxy failure")
			}
			return err
		}},
	}
}

// Every CONNECT answer and every failure to reach the proxy is reported with
// its reason, CauseOf and IsTransient verdict through each door, in text
// free of the proxy's address, login and answer.
func TestProxyConnectError_every_reason_through_every_door(t *testing.T) {
	tbl := loadProxyTable(t)
	cases := map[string]func(t *testing.T) proxyCase{}
	targets := map[string][]string{}
	for _, r := range tbl.ConnectAnswers {
		name := "CONNECT_" + strconv.Itoa(r.Status)
		cases[name] = func(t *testing.T) proxyCase { t.Helper(); return connectCase(t, r) }
		targets[name] = []string{"https://" + proxyTarget + "/"}
	}
	for _, r := range tbl.DialFailures {
		name := r.Fixture + "_" + r.Scheme
		cases[name] = func(t *testing.T) proxyCase { t.Helper(); return dialCase(t, r) }
		targets[name] = []string{"https://" + proxyTarget + "/", "http://" + proxyTarget + "/"}
	}
	for name, mk := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for doorName, d := range doors(t) {
				for _, target := range targets[name] {
					t.Run(doorName+"_"+strings.SplitN(target, ":", 2)[0], func(t *testing.T) {
						pc := mk(t)
						err := d.run(t, func(*http.Request) (*url.URL, error) { return pc.proxy, nil }, target)
						checkProxyFailure(t, err, pc, d.typed || !pc.dial)
					})
				}
			}
		})
	}
}

func checkProxyFailure(t *testing.T, err error, pc proxyCase, typed bool) {
	t.Helper()
	if err == nil {
		t.Fatal("request succeeded, want a proxy failure")
	}
	safe := httpclient.LogSafeError(err)
	for label, e := range map[string]error{"error": err, "LogSafeError": safe} {
		if got := httpclient.CauseOf(e).String(); got != pc.cause {
			t.Errorf("CauseOf(%s) = %s, want %s", label, got, pc.cause)
		}
		if got := httpclient.IsTransient(e); got != pc.transient {
			t.Errorf("IsTransient(%s) = %v, want %v", label, got, pc.transient)
		}
	}
	reasoned := map[string]error{"LogSafeError": safe}
	if typed {
		reasoned["error"] = err
	}
	for label, e := range reasoned {
		pce, ok := errors.AsType[proxyConnectReasoner](e)
		if !ok {
			t.Errorf("%s has no ProxyConnectReason in its chain: %q", label, httpclient.LogSafeError(e))
			continue
		}
		if got := fmt.Sprintf("%T", pce); got != "*httpclient.ProxyConnectError" {
			t.Errorf("%s: reason carrier is %s, want *httpclient.ProxyConnectError", label, got)
		}
		if got := pce.ProxyConnectReason(); got != pc.reason {
			t.Errorf("%s: ProxyConnectReason() = %q, want %q", label, got, pc.reason)
		}
		if !strings.Contains(pce.Error(), pc.reason) {
			t.Errorf("%s: Error() = %q, want it to name %q", label, pce.Error(), pc.reason)
		}
		assertRendersNone(t, label+"'s *ProxyConnectError", pce, pc.markers)
		assertRendersNone(t, label, e, pc.markers)
	}
	if pc.dial {
		for label, e := range map[string]error{"error": err, "LogSafeError": safe} {
			if op, ok := errors.AsType[*net.OpError](e); !ok || op.Op != "proxyconnect" {
				t.Errorf("errors.AsType[*net.OpError](%s) = %v, %v; want the proxyconnect OpError", label, op != nil, ok)
			}
			var opErr *net.OpError
			//nolint:modernize // errorsastype: errors.As is the caller shape under test, beside AsType above.
			if !errors.As(e, &opErr) {
				t.Errorf("errors.As(%s, *net.OpError) = false, want true", label)
			}
			if _, ok := errors.AsType[*net.DNSError](e); ok != (pc.cause == "dns") {
				t.Errorf("errors.AsType[*net.DNSError](%s) = %v, want %v", label, ok, pc.cause == "dns")
			}
		}
	}
}

// assertRendersNone fails when any fmt verb renders a marker of e; %x and %X
// are decoded first.
func assertRendersNone(t *testing.T, label string, e error, markers []string) {
	t.Helper()
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X"} {
		rendered := fmt.Sprintf(verb, e)
		if verb == "%x" || verb == "%X" {
			b, err := hex.DecodeString(rendered)
			if err != nil {
				t.Fatalf("%s under %s is not hex: %v", label, verb, err)
			}
			rendered = string(b)
		}
		for _, m := range markers {
			if m != "" && strings.Contains(rendered, m) {
				t.Errorf("%s under %s carries %q", label, verb, m)
			}
		}
	}
}
