package httpclient_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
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
	Unretryable5xx []int              `json:"unretryable_5xx"`
	DialFailures   []dialFailureRow   `json:"dial_failures"`
	SOCKSReplies   []socksReplyRow    `json:"socks_replies"`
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
	Note       string `json:"note"`
	Transient  bool   `json:"transient"`
}

// socksReplyRow is a SOCKS5 CONNECT reply code (RFC 1928 section 6) and the
// reason it gives.
type socksReplyRow struct {
	HTTPClient string `json:"httpclient"`
	SSRF       string `json:"ssrf"`
	Reply      int    `json:"reply"`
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
	ProxyConnectReason() httpclient.ProxyConnectReason
}

// Each ProxyConnectReason constant's String is one reasons row's label, and
// a value outside the constants renders its number.
func TestProxyTable_reasons_are_the_constants(t *testing.T) {
	constants := []httpclient.ProxyConnectReason{
		httpclient.ProxyAuthRequired, httpclient.ProxyRefused, httpclient.ProxyUnavailable,
		httpclient.ProxyDialFailed, httpclient.ProxyLookupFailed, httpclient.ProxyTLSFailed,
	}
	labels := map[string]bool{}
	for _, r := range loadProxyTable(t).Reasons {
		labels[r.HTTPClient] = true
	}
	if len(labels) != len(constants) {
		t.Errorf("the table lists %d reasons, the package %d", len(labels), len(constants))
	}
	for _, c := range constants {
		if !labels[c.String()] {
			t.Errorf("ProxyConnectReason %d renders %q, which reasons does not list", int(c), c.String())
		}
	}
	for _, n := range []int{0, len(constants) + 1} {
		if got, want := httpclient.ProxyConnectReason(n).String(), "ProxyConnectReason("+strconv.Itoa(n)+")"; got != want {
			t.Errorf("ProxyConnectReason(%d).String() = %q, want %q", n, got, want)
		}
	}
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
	for _, r := range tbl.SOCKSReplies {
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

// unretryable_5xx, the CONNECT answers ssrf refuses, is exactly the 5xx codes
// IsRetryableStatus never retries.
func TestProxyTable_unretryable_5xx_is_IsRetryableStatus(t *testing.T) {
	listed := map[int]bool{}
	for _, status := range loadProxyTable(t).Unretryable5xx {
		if listed[status] {
			t.Errorf("unretryable_5xx lists %d twice", status)
		}
		listed[status] = true
	}
	for status := range listed {
		if status < 500 || status > 599 {
			t.Errorf("unretryable_5xx lists %d, outside 500-599", status)
		}
	}
	for status := 500; status <= 599; status++ {
		if got, want := httpclient.IsRetryableStatus(status), !listed[status]; got != want {
			t.Errorf("IsRetryableStatus(%d) = %v, unretryable_5xx says %v", status, got, want)
		}
	}
}

// Every 5xx CONNECT answer reaches New's client as proxy_refused, not
// transient, exactly when unretryable_5xx lists it, and as proxy_unavailable,
// transient, otherwise.
func TestProxyConnectError_every_5xx_CONNECT_answer(t *testing.T) {
	refused := map[int]bool{}
	for _, status := range loadProxyTable(t).Unretryable5xx {
		refused[status] = true
	}
	d := doors(t)["New client.Do"]
	for status := 500; status <= 599; status++ {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			t.Parallel()
			row := connectAnswerRow{Status: status, HTTPClient: "proxy_unavailable", Cause: "unknown", Transient: true}
			if refused[status] {
				row.HTTPClient, row.Transient = "proxy_refused", false
			}
			pc := connectCase(t, row)
			checkProxyFailure(t, d.run(t, pc, "https://"+proxyTarget+"/"), pc, true)
		})
	}
}

// rawProxy is a loopback listener that runs serve on each connection it
// accepts, for up to 10 seconds.
func rawProxy(t *testing.T, serve func(net.Conn)) string {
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
				serve(c)
			}()
		}
	}()
	return ln.Addr().String()
}

// connectAnswerProxy answers every CONNECT with status and connectPhrase,
// then holds the connection until the client closes it.
func connectAnswerProxy(t *testing.T, status int) string {
	t.Helper()
	return rawProxy(t, func(c net.Conn) {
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
	})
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
	return rawProxy(t, func(c net.Conn) {
		_, _ = c.Read(make([]byte, 1024))
		_, _ = c.Write([]byte{0x15, 0x03, 0x03, 0x00, 0x02, 0x02, 0x28})
		_, _ = io.Copy(io.Discard, c)
	})
}

// stalledTLSProxy accepts TCP and never answers the TLS ClientHello.
func stalledTLSProxy(t *testing.T) string {
	t.Helper()
	return rawProxy(t, func(c net.Conn) { _, _ = io.Copy(io.Discard, c) })
}

// readHead reads a request head up to its blank line.
func readHead(r io.Reader) bool {
	br := bufio.NewReader(r)
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return false
		}
		if line == "\r\n" {
			return true
		}
	}
}

// connectProxyThen reads every CONNECT and runs then on the connection, over
// TLS with a certificate roots trusts when useTLS is set. Returning from then
// closes the TCP connection, with no TLS close_notify.
func connectProxyThen(t *testing.T, useTLS bool, then func(io.ReadWriter)) (string, *x509.CertPool) {
	t.Helper()
	if !useTLS {
		return rawProxy(t, func(c net.Conn) {
			if readHead(c) {
				then(c)
			}
		}), nil
	}
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.StartTLS()
	t.Cleanup(srv.Close)
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	cfg := srv.TLS.Clone()
	return rawProxy(t, func(c net.Conn) {
		tc := tls.Server(c, cfg)
		if tc.Handshake() == nil && readHead(tc) {
			then(tc)
		}
	}), roots
}

// tlsHijackProxy is an https proxy that hijacks every request and closes it,
// which ends the TLS session with a close_notify before any answer.
func tlsHijackProxy(t *testing.T) (string, *x509.CertPool) {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if c, _, err := http.NewResponseController(w).Hijack(); err == nil {
			_ = c.Close()
		}
	}))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	return srv.Listener.Addr().String(), roots
}

// proxyCase is one proxy failure and what every door must report for it.
// handshake, when set, is the TLSHandshakeTimeout of every transport the
// case runs on, and roots, when set, the proxy's trust. op is the Op of the
// *net.OpError a dial-side failure keeps.
type proxyCase struct {
	proxy     *url.URL
	roots     *x509.CertPool
	reason    string
	cause     string
	op        string
	markers   []string
	handshake time.Duration
	transient bool
	dial      bool
}

func (pc proxyCase) proxyFunc() func(*http.Request) (*url.URL, error) {
	return func(*http.Request) (*url.URL, error) { return pc.proxy, nil }
}

func (pc proxyCase) tune(tr *http.Transport) *http.Transport {
	if pc.handshake > 0 {
		tr.TLSHandshakeTimeout = pc.handshake
	}
	if pc.roots != nil {
		tr.TLSClientConfig = &tls.Config{RootCAs: pc.roots, MinVersion: tls.VersionTLS12}
	}
	return tr
}

// newClient is New's client through pc's proxy.
func (pc proxyCase) newClient(t *testing.T) *http.Client {
	t.Helper()
	client := httpclient.New(5*time.Second, httpclient.WithProxy(pc.proxyFunc()))
	tr, ok := client.Transport.(*http.Transport)
	if !ok {
		t.Fatal("New's client has no *http.Transport")
	}
	pc.tune(tr)
	return client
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
	var handshake time.Duration
	var roots *x509.CertPool
	op := "proxyconnect"
	switch r.Fixture {
	case "closed_port":
		addr = closedPort(t)
	case "unresolvable_name":
		addr = unknownProxy + ":3128"
	case "untrusted_certificate":
		addr = untrustedTLSProxy(t)
	case "tls_alert":
		addr = alertingTLSProxy(t)
	case "stalled_tls_handshake":
		addr, handshake = stalledTLSProxy(t), 250*time.Millisecond
	case "connect_hang_up":
		addr, roots = connectProxyThen(t, r.Scheme == "https", func(io.ReadWriter) {})
	case "connect_no_answer":
		addr, roots = connectProxyThen(t, r.Scheme == "https", func(rw io.ReadWriter) { _, _ = io.Copy(io.Discard, rw) })
	case "socks_hang_up":
		addr, op = socksHangUpProxy(t, false), "socks connect"
	default:
		t.Fatalf("unknown fixture %q", r.Fixture)
	}
	return proxyCase{
		proxy:  &url.URL{Scheme: r.Scheme, User: url.UserPassword(connectUser, connectPass), Host: addr},
		reason: r.HTTPClient, cause: r.Cause, transient: r.Transient, dial: true, op: op,
		markers: markersFor(addr), handshake: handshake, roots: roots,
	}
}

// shortensBound reports a row that waits out the CONNECT answer bound, which
// only a test that is not parallel may shorten.
func (r dialFailureRow) shortensBound() bool { return r.Fixture == "connect_no_answer" }

// targets are the targets a dial row runs on: a CONNECT opens for an
// https target alone, and an http one is forwarded to the proxy as it is.
func (r dialFailureRow) targets() []string {
	if strings.HasPrefix(r.Fixture, "connect_") {
		return []string{"https://" + proxyTarget + "/"}
	}
	return []string{"https://" + proxyTarget + "/", "http://" + proxyTarget + "/"}
}

func markersFor(addr string, more ...string) []string {
	host, port, _ := net.SplitHostPort(addr)
	return append([]string{connectUser, connectPass, addr, host, ":" + port}, more...)
}

// door is one way httpclient hands a caller the error of a proxied request.
// typed doors return the *ProxyConnectError for every failure; the raw
// net/http client returns it for a CONNECT answer only.
type door struct {
	run   func(t *testing.T, pc proxyCase, target string) error
	typed bool
}

func doors(t *testing.T) map[string]door {
	t.Helper()
	builders := transportBuilders(t)
	raw := func(build string) door {
		return door{run: func(t *testing.T, pc proxyCase, target string) error {
			t.Helper()
			tr := pc.tune(builders[build](httpclient.WithProxy(pc.proxyFunc())))
			return get(t, &http.Client{Transport: tr, Timeout: 5 * time.Second}, target)
		}}
	}
	once := httpclient.TransportConfig{MaxAttempts: -1}
	return map[string]door{
		"New client.Do":         raw("New"),
		"Transport client.Do":   raw("Transport"),
		"CATransport client.Do": raw("CATransport"),
		"NewRetry": {typed: true, run: func(t *testing.T, pc proxyCase, target string) error {
			t.Helper()
			tr := pc.tune(builders["Transport"](httpclient.WithProxy(pc.proxyFunc())))
			client := httpclient.NewRetry(tr, httpclient.DefaultRedirectPolicy, once)
			client.Timeout = 5 * time.Second
			return get(t, client, target)
		}},
		"NewRetryRoundTripper": {typed: true, run: func(t *testing.T, pc proxyCase, target string) error {
			t.Helper()
			tr := pc.tune(builders["CATransport"](httpclient.WithProxy(pc.proxyFunc())))
			rt := httpclient.NewRetryRoundTripper(tr, once)
			return get(t, &http.Client{Transport: rt, Timeout: 5 * time.Second}, target)
		}},
		"GetBytes": {typed: true, run: func(t *testing.T, pc proxyCase, target string) error {
			t.Helper()
			_, err := httpclient.GetBytes(t.Context(), pc.newClient(t), target,
				httpclient.WithMaxAttempts(1), httpclient.WithLogger(discardLogger()))
			return err
		}},
		"Do": {typed: true, run: func(t *testing.T, pc proxyCase, target string) error {
			t.Helper()
			_, err := doRawGet(t, pc.newClient(t), target, httpclient.WithMaxAttempts(1))
			if err == nil {
				t.Fatal("Do succeeded, want a proxy failure")
			}
			return err
		}},
	}
}

// doRawGet runs Do over a raw client.Do GET of target and returns how many
// attempts fn made.
func doRawGet(t *testing.T, client *http.Client, target string, opts ...httpclient.DoOption) (int, error) {
	t.Helper()
	attempts := 0
	_, err := httpclient.Do(t.Context(), func(ctx context.Context) (struct{}, error) {
		attempts++
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, http.NoBody)
		if err != nil {
			return struct{}{}, err
		}
		resp, err := client.Do(req)
		if err == nil {
			resp.Body.Close()
		}
		return struct{}{}, err
	}, append([]httpclient.DoOption{httpclient.WithLogger(discardLogger())}, opts...)...)
	return attempts, err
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
		if r.shortensBound() {
			continue // TestProxyConnectError_CONNECT_answer_deadline
		}
		name := r.Fixture + "_" + r.Scheme
		cases[name] = func(t *testing.T) proxyCase { t.Helper(); return dialCase(t, r) }
		targets[name] = r.targets()
	}
	for name, mk := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for doorName, d := range doors(t) {
				for _, target := range targets[name] {
					t.Run(doorName+"_"+strings.SplitN(target, ":", 2)[0], func(t *testing.T) {
						pc := mk(t)
						err := d.run(t, pc, target)
						checkProxyFailure(t, err, pc, d.typed || !pc.dial)
					})
				}
			}
		})
	}
}

// An https proxy that never answers the TLS ClientHello fails each attempt
// past TLSHandshakeTimeout, which Do over a raw client.Do retries as a
// timeout, and the error it returns still reads as a timeout.
func TestProxyConnectError_stalled_handshake_retries_through_Do(t *testing.T) {
	t.Parallel()
	pc := proxyCase{proxy: &url.URL{Scheme: "https", Host: stalledTLSProxy(t)}, handshake: 100 * time.Millisecond}
	attempts, err := doRawGet(t, pc.newClient(t), "https://"+proxyTarget+"/",
		httpclient.WithMaxAttempts(3), httpclient.WithBaseDelay(time.Millisecond))
	if attempts != 3 {
		t.Errorf("Do ran %d attempts, want 3", attempts)
	}
	if got := httpclient.CauseOf(err); got != httpclient.CauseTimeout {
		t.Errorf("CauseOf = %s, want timeout", got)
	}
	if !httpclient.IsTransient(err) {
		t.Error("IsTransient = false, want true")
	}
	if urlErr, ok := errors.AsType[*url.Error](err); !ok || !urlErr.Timeout() {
		t.Errorf("errors.AsType[*url.Error] = %v; want one whose Timeout() is true", ok)
	}
	pce, ok := errors.AsType[*httpclient.ProxyConnectError](err)
	if !ok {
		t.Fatalf("Do's error %q holds no *ProxyConnectError", httpclient.LogSafeError(err))
	}
	if got := pce.ProxyConnectReason(); got != httpclient.ProxyDialFailed {
		t.Errorf("ProxyConnectReason() = %v, want ProxyDialFailed", got)
	}
	if to, ok := any(pce).(interface{ Timeout() bool }); !ok || !to.Timeout() {
		t.Errorf("*ProxyConnectError has Timeout() %v; want it, answering true", ok)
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
	ne, ok := errors.AsType[net.Error](err)
	if got, want := ok && ne.Timeout(), pc.cause == "timeout"; got != want {
		t.Errorf("net.Error Timeout() on the error = %v, want %v", got, want)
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
		if got := pce.ProxyConnectReason().String(); got != pc.reason {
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
			if op, ok := errors.AsType[*net.OpError](e); !ok || op.Op != pc.op {
				t.Errorf("errors.AsType[*net.OpError](%s) = %v, %v; want the %s OpError", label, op != nil, ok, pc.op)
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
