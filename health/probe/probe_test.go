package probe

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/textproto"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// credential stands for a value a miswired setting can hold: no reason the
// probe writes may carry it. gitleaks:allow
const credential = "hunter2-cred-7f3a91"

// One marker per source a value can come from, so an output holding any of
// them names the source that leaked it. gitleaks:allow
const (
	markerTarget   = "leak-target-a19f4c"
	markerPhrase   = "leak-phrase-b27e51"
	markerHeader   = "leak-header-c38d62"
	markerBody     = "leak-body-d49c73"
	markerLocation = "leak-location-e5ab84"
	markerCert     = "leak-cert-f6ba95"
	markerDNS      = "leak-dns-07c9a6"
	markerAddr     = "leak-addr-18d8b7"
)

// errTransport is a transport failure with no value in it, for a case whose
// subject is the URL the probe built rather than the error it met.
var errTransport = errors.New("dial failed")

// roundTripperFunc is the seam for a dial failure a real network would need an
// external resolver or a free port to produce.
type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// withTransport makes every probed URL's client send through rt, under the
// probe's checks. runTransport is a package variable, so no test using it may
// run in parallel.
func withTransport(t *testing.T, rt http.RoundTripper) {
	t.Helper()
	old := runTransport
	runTransport = func() http.RoundTripper { return rt }
	t.Cleanup(func() { runTransport = old })
}

// ownTransport is the network transport a probed URL's client sends through.
func ownTransport(t *testing.T) *http.Transport {
	t.Helper()
	c, ok := newClient().Transport.(*checked)
	if !ok {
		t.Fatalf("the client's transport is %T, want *checked", newClient().Transport)
	}
	tr, ok := c.next.(*http.Transport)
	if !ok {
		t.Fatalf("the checked transport wraps %T, want *http.Transport", c.next)
	}
	return tr
}

// withFailingTransport makes every probe GET fail with err, without dialing.
func withFailingTransport(t *testing.T, err error) {
	t.Helper()
	withTransport(t, roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return nil, err
	}))
}

// dialError is the shape a dial failure reaches the client in: an OpError
// naming the remote address, around the cause.
func dialError(cause error) error {
	return &net.OpError{Op: "dial", Net: "tcp", Addr: markerNetAddr{}, Err: cause}
}

// markerNetAddr is the remote address net.OpError.Error() prints.
type markerNetAddr struct{}

func (markerNetAddr) Network() string { return "tcp" }
func (markerNetAddr) String() string  { return markerAddr }

// statusHandler answers every request with status.
func statusHandler(status int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
	})
}

// statusServer returns a test server that always responds with status.
func statusServer(t *testing.T, status int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(statusHandler(status))
	t.Cleanup(srv.Close)
	return srv
}

// rawStatusHandler answers with statusLine written on the connection itself,
// since ResponseWriter writes the reason phrase from the server's own table
// and refuses a code outside 100 to 999. report receives a fixture failure.
func rawStatusHandler(report func(format string, args ...any), statusLine string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			report("ResponseWriter = %T, want an http.Hijacker", w)
			return
		}
		conn, buf, err := hj.Hijack()
		if err != nil {
			report("Hijack() error = %v", err)
			return
		}
		defer func() { _ = conn.Close() }()
		if _, err := buf.WriteString(statusLine + "\r\nContent-Length: 0\r\n\r\n"); err != nil {
			report("write status line error = %v", err)
			return
		}
		if err := buf.Flush(); err != nil {
			report("flush error = %v", err)
		}
	})
}

// phraseHandler answers 503 with phrase as the status line's reason phrase.
func phraseHandler(t *testing.T, phrase string) http.Handler {
	return rawStatusHandler(t.Errorf, "HTTP/1.1 503 "+phrase)
}

// phraseServer serves phraseHandler.
func phraseServer(t *testing.T, phrase string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(phraseHandler(t, phrase))
	t.Cleanup(srv.Close)
	return srv
}

// headerServer answers 503 with marker in a response header.
func headerServer(t *testing.T, marker string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Probe-Leak", marker)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// bodyServer answers 503 with marker as the whole body.
func bodyServer(t *testing.T, marker string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, marker)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// locationServer answers 302 with location in the Location header, which the
// client quotes in the error it returns when it cannot parse it.
func locationServer(t *testing.T, location string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", location)
		w.WriteHeader(http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// loopServer redirects to itself for as long as a client follows, with marker
// in every Location, so a run past the limit carries it in url.Error.URL.
func loopServer(t *testing.T, marker string) *httptest.Server {
	t.Helper()
	var hops atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next := hops.Add(1)
		http.Redirect(w, r, "/"+marker+"/"+strconv.Itoa(int(next)), http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// testCA issues the certificates of the TLS fixtures. A client that trusts it
// fails verification on the name alone, and Go's HostnameError lists the
// certificate's names in its text, so the name is a value the probe meets.
type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pool *x509.CertPool
}

func newTestCA(t *testing.T) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "probe test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return &testCA{cert: cert, key: key, pool: pool}
}

// mismatchedServer serves TLS on loopback with a certificate the CA issued
// for name alone, so a client dialing localhost fails on the name.
func (ca *testCA) mismatchedServer(t *testing.T, name string) *httptest.Server {
	t.Helper()
	srv := ca.unstartedMismatchedServer(t, name)
	srv.StartTLS()
	return srv
}

// unstartedMismatchedServer is mismatchedServer before StartTLS, for a test
// that wraps its listener.
func (ca *testCA) unstartedMismatchedServer(t *testing.T, name string) *httptest.Server {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: name},
		DNSNames:     []string{name},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(statusHandler(http.StatusOK))
	srv.TLS = &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
	}
	t.Cleanup(srv.Close)
	return srv
}

// countingListener counts the connections it accepts, so a test can assert
// that a listener was never dialed at all.
type countingListener struct {
	net.Listener
	accepts *atomic.Int32
}

func (l countingListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err == nil {
		l.accepts.Add(1)
	}
	return conn, err
}

// localhostURL is srv's URL with the host spelled localhost, the name the
// certificate does not carry.
func localhostURL(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return "https://localhost:" + port
}

// trustCA makes the probe's client trust ca, keeping the rest of its transport,
// and returns a control client with the same transport and http.Client's own
// redirect policy, which establishes what error the probe meets.
func trustCA(t *testing.T, ca *testCA) *http.Client {
	t.Helper()
	tr := ownTransport(t).Clone()
	tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: ca.pool}
	withTransport(t, tr)
	return &http.Client{Transport: tr}
}

// requireErrorNaming is the premise of a certificate case: the control
// client's GET of target fails with an error whose text carries marker.
func requireErrorNaming(t *testing.T, control *http.Client, target, marker string) {
	t.Helper()
	resp, err := control.Get(target)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatalf("premise: GET %s succeeded, want a verification failure", target)
	}
	if !strings.Contains(err.Error(), marker) {
		t.Fatalf("premise: GET %s error = %v, want it to carry %q", target, err, marker)
	}
}

// refusedPort returns a loopback port that refuses connections and the reason
// the probe gives for the refusal, from a control dial. The port is the local
// end of a connection this test holds open, bound and not listening, so no
// other process can take it while the test runs.
func refusedPort(t *testing.T) (port, reason string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	peer, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = peer.Close() })
	_, port, err = net.SplitHostPort(conn.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	probe, err := net.DialTimeout("tcp", "127.0.0.1:"+port, time.Second)
	if err == nil {
		_ = probe.Close()
		t.Fatalf("premise: port %s, bound and not listening, accepted a connection", port)
	}
	return port, socketReason(err)
}

// socketReason is the reason the package documents for a failed dial: the
// operating system's message joined into one line when the failure carries an
// errno, and the generic reason when it carries none, as on Plan 9, whose
// network errors are text.
func socketReason(err error) string {
	if errno, ok := errors.AsType[syscall.Errno](err); ok {
		return strings.Join(strings.Fields(errno.Error()), " ")
	}
	return "the request failed"
}

func TestGet_statusTable(t *testing.T) {
	tests := []struct {
		name     string
		status   int
		wantFail bool
	}{
		{"ok", http.StatusOK, false},
		{"created", http.StatusCreated, false},
		{"no content", http.StatusNoContent, false},
		{"last_2xx_status", 299, false},
		{"not found", http.StatusNotFound, true},
		{"server error", http.StatusInternalServerError, true},
		{"service unavailable", http.StatusServiceUnavailable, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := statusServer(t, tc.status)
			reason := get(t.Context(), DefaultTimeout, srv.URL)
			if (reason != "") != tc.wantFail {
				t.Errorf("get(status %d) reason = %q, wantFail %v", tc.status, reason, tc.wantFail)
			}
		})
	}
}

// TestGet_statusReason pins the reason a non-2xx answer gives: the code and
// the status text of this process's own table.
func TestGet_statusReason(t *testing.T) {
	tests := []struct {
		name   string
		status int
		want   string
	}{
		{"service unavailable", http.StatusServiceUnavailable, "answered 503 Service Unavailable"},
		{"not found", http.StatusNotFound, "answered 404 Not Found"},
		{"unassigned code", 599, "answered 599"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := statusServer(t, tc.status)
			if reason := get(t.Context(), DefaultTimeout, srv.URL+"/healthz"); reason != tc.want {
				t.Errorf("get(status %d) reason = %q, want %q", tc.status, reason, tc.want)
			}
		})
	}
}

// TestGet_peerStatusPhraseIsNotUsed pins where the status text comes from. The
// answering peer writes the reason phrase on the status line, so a reason that
// repeated resp.Status would put text an outsider chose into the health log.
func TestGet_peerStatusPhraseIsNotUsed(t *testing.T) {
	srv := phraseServer(t, markerPhrase)

	reason := get(t.Context(), DefaultTimeout, srv.URL+"/healthz")
	if reason != "answered 503 Service Unavailable" {
		t.Errorf("reason = %q, want %q", reason, "answered 503 Service Unavailable")
	}
	if strings.Contains(reason, markerPhrase) {
		t.Errorf("reason %q repeats the phrase the peer wrote", reason)
	}
}

func TestGet_followsRedirect(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/new", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/old", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/new", http.StatusFound)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	if reason := get(t.Context(), DefaultTimeout, srv.URL+"/old"); reason != "" {
		t.Errorf("get(redirect to 200) reason = %q, want none", reason)
	}
}

func TestGet_contextDeadline(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if reason := get(ctx, 50*time.Millisecond, srv.URL+"/healthz"); reason != "no answer within 50ms" {
		t.Errorf("get(hung endpoint) reason = %q, want %q", reason, "no answer within 50ms")
	}
}

func TestGet_connectionRefused(t *testing.T) {
	port, want := refusedPort(t)
	reason := get(t.Context(), DefaultTimeout, "http://127.0.0.1:"+port+"/healthz")
	if reason != want {
		t.Errorf("get(refused port) reason = %q, want %q", reason, want)
	}
	if strings.Contains(reason, port) {
		t.Errorf("reason %q names the port", reason)
	}
}

func TestGet_invalidURL(t *testing.T) {
	reason := get(t.Context(), DefaultTimeout, "://"+credential)
	if reason != "the URL is not valid" {
		t.Errorf("get(invalid URL) reason = %q, want %q", reason, "the URL is not valid")
	}
	if strings.Contains(reason, credential) {
		t.Errorf("reason %q holds the rejected value", reason)
	}
}

// TestGet_statusBoundary property-checks the 2xx decision: exactly
// [200,299] is healthy, everything else is unhealthy.
func TestGet_statusBoundary(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		code, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/"))
		if err != nil {
			code = http.StatusInternalServerError
		}
		w.WriteHeader(code)
	}))
	t.Cleanup(srv.Close)

	rapid.Check(t, func(rt *rapid.T) {
		code := rapid.IntRange(200, 599).Draw(rt, "status")
		reason := get(t.Context(), DefaultTimeout, fmt.Sprintf("%s/%d", srv.URL, code))
		healthy := code <= 299
		if healthy != (reason == "") {
			rt.Fatalf("status %d: reason = %q, want healthy=%v", code, reason, healthy)
		}
	})
}

// TestGet_http1StatusOutsideTheRange pins the one value a peer picks: HTTP/1
// requires three digits but accepts any of them, so "+20" is three bytes that
// parse as 20, and a code outside 100 to 599 is a fixed failure whose digits
// never reach the line.
func TestGet_http1StatusOutsideTheRange(t *testing.T) {
	for _, line := range []string{"HTTP/1.1 600 " + markerPhrase, "HTTP/1.1 099 " + markerPhrase, "HTTP/1.1 +20 " + markerPhrase} {
		t.Run(line[9:12], func(t *testing.T) {
			srv := httptest.NewServer(rawStatusHandler(t.Errorf, line))
			t.Cleanup(srv.Close)
			if reason := get(t.Context(), DefaultTimeout, srv.URL+"/healthz"); reason != "answered an invalid status code" {
				t.Errorf("reason = %q, want %q", reason, "answered an invalid status code")
			}
		})
	}
}

// TestGet_http1StatusOfAnotherLength pins the overlap the published table
// names: Go's HTTP/1 reader requires exactly three bytes and fails before the
// probe reads a code, so a status of another length is the generic reason and
// not the invalid-status one. Each premise is a client without the probe's
// checks reading no status from the same fixture, so the generic reason is
// pinned to the reader's own refusal and not to an unrelated failure.
func TestGet_http1StatusOfAnotherLength(t *testing.T) {
	tests := []struct {
		line    string
		premise string
	}{
		{"HTTP/1.1 20 " + markerPhrase, `malformed HTTP status code "20"`},
		{"HTTP/1.1 0200 " + markerPhrase, `malformed HTTP status code "0200"`},
	}
	for _, tc := range tests {
		t.Run(strings.Fields(tc.line)[1], func(t *testing.T) {
			srv := httptest.NewServer(rawStatusHandler(t.Errorf, tc.line))
			t.Cleanup(srv.Close)
			target := srv.URL + "/healthz"
			resp, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Get(target)
			if err == nil {
				_ = resp.Body.Close()
				t.Fatalf("premise: GET without the probe's checks = %d, want no status read", resp.StatusCode)
			}
			if !strings.Contains(err.Error(), tc.premise) {
				t.Fatalf("premise: GET without the probe's checks error = %v, want it to name %s", err, tc.premise)
			}

			reason := get(t.Context(), DefaultTimeout, target)
			if reason != "the request failed" {
				t.Errorf("reason = %q, want %q", reason, "the request failed")
			}
			if strings.Contains(reason, markerPhrase) {
				t.Errorf("reason %q repeats the status line the peer wrote", reason)
			}
		})
	}
}

// TestCheck_informationalResponseIsRefused pins the refusal of every 1xx
// response on the wire: an interim 1xx before a 200 would otherwise read as
// healthy, and a final 101 ends the response. Each premise is a client
// without the probe's checks reading the final code.
func TestCheck_informationalResponseIsRefused(t *testing.T) {
	const want = "unhealthy: URL 1: answered an informational status code\n"
	tests := []struct {
		name     string
		response string
		premise  int
	}{
		{"a 103 before a 200", "HTTP/1.1 103 Early Hints\r\n\r\nHTTP/1.1 200 OK", http.StatusOK},
		{"a 100 before a 200", "HTTP/1.1 100 Continue\r\n\r\nHTTP/1.1 200 OK", http.StatusOK},
		{"a final 101", "HTTP/1.1 101 Switching Protocols", http.StatusSwitchingProtocols},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(rawStatusHandler(t.Errorf, tc.response))
			t.Cleanup(srv.Close)
			target := srv.URL + "/healthz"
			resp, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Get(target)
			if err != nil {
				t.Fatalf("premise: GET without the probe's checks error = %v", err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != tc.premise {
				t.Fatalf("premise: GET without the probe's checks = %d, want %d", resp.StatusCode, tc.premise)
			}

			var out strings.Builder
			code := Check(&out, DefaultTimeout, target)
			if got := out.String(); got != want {
				t.Errorf("output = %q, want %q", got, want)
			}
			if code != 1 {
				t.Errorf("Check = %d, want 1", code)
			}
		})
	}
}

// TestCheck_everyInformationalCodeIsRefused pins the hook's own range rather
// than the codes the wire fixtures happen to send: a hook narrowed to 101 and
// 103 answers every one of those fixtures and is caught only here.
func TestCheck_everyInformationalCodeIsRefused(t *testing.T) {
	const want = "unhealthy: URL 1: answered an informational status code\n"
	for code := 100; code <= 199; code++ {
		withInterimThenSuccess(t, code)
		var out strings.Builder
		if got := Check(&out, DefaultTimeout, "http://127.0.0.1:7681/healthz"); got != 1 {
			t.Errorf("interim %d: Check = %d, want 1", code, got)
		}
		if got := out.String(); got != want {
			t.Errorf("interim %d: output = %q, want %q", code, got, want)
		}
	}
}

// TestCheck_informationalSurvivesAFinalResponse pins the invariant at
// checked.RoundTrip's exits: no return path answers a response without
// consulting the observation first, so a round trip that reported an interim
// 1xx and then returned a final response with no error is still refused, and
// the body that response carried is closed rather than leaked.
func TestCheck_informationalSurvivesAFinalResponse(t *testing.T) {
	body := withInterimThenSuccess(t, 103)

	var out strings.Builder
	if code := Check(&out, DefaultTimeout, "http://127.0.0.1:7681/healthz"); code != 1 {
		t.Errorf("Check = %d, want 1 (output %q)", code, out.String())
	}
	if got, want := out.String(), "unhealthy: URL 1: answered an informational status code\n"; got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
	if !body.closed.Load() {
		t.Error("the refused response's body was not closed")
	}
}

// withInterimThenSuccess installs a transport that reports interim through the
// probe's own Got1xxResponse hook and then answers 200, and returns the body
// it hands back. http.Client calls RoundTrip on the caller's goroutine, so a
// fixture failure here reports on the test's own.
func withInterimThenSuccess(t *testing.T, interim int) *closeTracker {
	t.Helper()
	body := &closeTracker{}
	withTransport(t, roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		trace := httptrace.ContextClientTrace(r.Context())
		if trace == nil || trace.Got1xxResponse == nil {
			t.Error("the probe installed no Got1xxResponse hook")
			return nil, errTransport
		}
		_ = trace.Got1xxResponse(interim, textproto.MIMEHeader{})
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: body, Request: r}, nil
	}))
	return body
}

// closeTracker is a response body that records being closed, so a refusal
// that drops the response the transport returned can be told from one that
// closes it.
type closeTracker struct{ closed atomic.Bool }

func (b *closeTracker) Read([]byte) (int, error) { return 0, io.EOF }

func (b *closeTracker) Close() error {
	b.closed.Store(true)
	return nil
}

// TestCheck_interimFromTheReaderGoroutineIsRefused pins the refusal when the
// hook runs on another goroutine, as Go's HTTP/1 reader calls it, and the
// round trip returns only once that delivery has finished. The refusal must
// hold for whatever final status follows, a redirect included: the response
// is refused with its body closed and the redirect is never followed.
func TestCheck_interimFromTheReaderGoroutineIsRefused(t *testing.T) {
	tests := []struct {
		name   string
		status int
		header http.Header
	}{
		{"a final 200", http.StatusOK, http.Header{}},
		{"a final 204", http.StatusNoContent, http.Header{}},
		{"a redirect", http.StatusFound, http.Header{"Location": {"/next"}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			body := &closeTracker{}
			var requests atomic.Int32
			withTransport(t, roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				if requests.Add(1) > 1 {
					return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: http.Header{}, Body: http.NoBody, Request: r}, nil
				}
				trace := httptrace.ContextClientTrace(r.Context())
				if trace == nil || trace.Got1xxResponse == nil {
					t.Error("the probe installed no Got1xxResponse hook")
					return nil, errTransport
				}
				delivered := make(chan struct{})
				go func() {
					defer close(delivered)
					_ = trace.Got1xxResponse(http.StatusEarlyHints, textproto.MIMEHeader{})
				}()
				<-delivered
				status := strconv.Itoa(tc.status) + " " + http.StatusText(tc.status)
				return &http.Response{StatusCode: tc.status, Status: status, Header: tc.header, Body: body, Request: r}, nil
			}))

			var out strings.Builder
			code := Check(&out, DefaultTimeout, "http://127.0.0.1:7681/healthz")
			if got, want := out.String(), "unhealthy: URL 1: answered an informational status code\n"; got != want {
				t.Errorf("output = %q, want %q", got, want)
			}
			if code != 1 {
				t.Errorf("Check = %d, want 1", code)
			}
			if !body.closed.Load() {
				t.Error("the refused response's body was not closed")
			}
			if n := requests.Load(); n != 1 {
				t.Errorf("the transport saw %d requests, want 1", n)
			}
		})
	}
}

// TestGet_decoderFailureIsTheGenericReason pins the case the published rule
// names as an earlier failure: Go's HTTP/1 reader parses an interim status
// line and then refuses a malformed header line in it before the probe's hook
// runs, so the verdict is the request failed and stays unhealthy. The premise
// is a client without the probe's checks reading no status from the same
// fixture, so the generic reason is pinned to the reader's refusal.
func TestGet_decoderFailureIsTheGenericReason(t *testing.T) {
	srv := httptest.NewServer(rawStatusHandler(t.Errorf, "HTTP/1.1 103 Early Hints\r\n"+markerHeader+"\r\n\r\nHTTP/1.1 200 OK"))
	t.Cleanup(srv.Close)
	target := srv.URL + "/healthz"
	resp, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Get(target)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatalf("premise: GET without the probe's checks = %d, want no status read", resp.StatusCode)
	}
	if !strings.Contains(err.Error(), "malformed MIME header: missing colon") {
		t.Fatalf("premise: GET without the probe's checks error = %v, want a header line with no colon", err)
	}

	reason := get(t.Context(), DefaultTimeout, target)
	if reason != "the request failed" {
		t.Errorf("reason = %q, want %q", reason, "the request failed")
	}
	if strings.Contains(reason, markerHeader) {
		t.Errorf("reason %q repeats the header line the peer wrote", reason)
	}
}

// TestGet_targetMustNameAListener pins the refusal of a target no listener
// answers: the browser's Fetch API builds a data: response itself and
// resolves a relative reference against the hosting page, and a native dial
// of a port with no host reaches the local system, so each would read as
// healthy. The transport would answer 200, so only a refusal before
// dispatch gives the reason, and it must see no request at all.
func TestGet_targetMustNameAListener(t *testing.T) {
	tests := []struct {
		name   string
		target string
	}{
		{"a data URL", "data:,ok"},
		{"a relative reference", "/healthz"},
		{"a scheme-relative reference", "//127.0.0.1:7681/healthz"},
		{"an absolute URL with no host", "http:///healthz"},
		{"a port with no host", "http://:7681/healthz"},
		{"an https port with no host", "https://:7681/healthz"},
		{"another scheme", "ftp://127.0.0.1:7681/healthz"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			requests := countingTransport(t)
			if reason := get(t.Context(), DefaultTimeout, tc.target); reason != "the URL is not valid" {
				t.Errorf("get(%q) reason = %q, want %q", tc.target, reason, "the URL is not valid")
			}
			if n := requests.Load(); n != 0 {
				t.Errorf("the transport saw %d requests, want 0", n)
			}
		})
	}
}

// TestGet_spentBudgetDispatchesNothing pins the budget check the probe makes
// itself: js/wasm's Fetch transport calls fetch before it reads the request's
// context, and without an AbortController that request outlives the verdict.
// The transport here answers 200 and checks no context either, so only the
// probe's own check keeps the request in.
func TestGet_spentBudgetDispatchesNothing(t *testing.T) {
	requests := countingTransport(t)
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()

	if reason := get(ctx, 4*time.Second, "http://127.0.0.1:7681/healthz"); reason != "no answer within 4s" {
		t.Errorf("reason = %q, want %q", reason, "no answer within 4s")
	}
	if n := requests.Load(); n != 0 {
		t.Errorf("the transport saw %d requests, want 0", n)
	}
}

// TestGet_lateSuccessAfterTheBudgetIsUnhealthy pins the budget on an answer
// that arrives after it ran out: net/http's cancellation path and js/wasm's
// Fetch can both hand back a ready response once the context is done, and a
// spent budget is never healthy. An interim response the same round trip
// reported keeps its own refusal, and the late body is closed either way.
func TestGet_lateSuccessAfterTheBudgetIsUnhealthy(t *testing.T) {
	tests := []struct {
		name    string
		interim bool
		want    string
	}{
		{"a late 200", false, "no answer within 50ms"},
		{"a late 200 after an interim response", true, "answered an informational status code"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			body := &closeTracker{}
			withTransport(t, roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				if tc.interim {
					trace := httptrace.ContextClientTrace(r.Context())
					if trace == nil || trace.Got1xxResponse == nil {
						t.Error("the probe installed no Got1xxResponse hook")
						return nil, errTransport
					}
					_ = trace.Got1xxResponse(http.StatusEarlyHints, textproto.MIMEHeader{})
				}
				<-r.Context().Done()
				return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: body, Request: r}, nil
			}))
			ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
			defer cancel()

			if reason := get(ctx, 50*time.Millisecond, "http://127.0.0.1:7681/healthz"); reason != tc.want {
				t.Errorf("reason = %q, want %q", reason, tc.want)
			}
			if !body.closed.Load() {
				t.Error("the late response's body was not closed")
			}
		})
	}
}

// TestClient_speaksHTTP1Only pins the protocol of every probe request: a TLS
// listener offering h2 in ALPN and a cleartext one accepting prior-knowledge
// h2c both receive HTTP/1.1, and the probe's own transport offers no h2. Each
// premise is a client that speaks HTTP/2 reaching the same listener over it,
// so the fixture offers what the probe declines.
func TestClient_speaksHTTP1Only(t *testing.T) {
	// The probe's transport is used unmodified here: a TLSClientConfig that
	// trusts the listener itself turns off net/http's automatic HTTP/2
	// (Transport.protocols), so it would hide a transport offering h2. The
	// offer is read from the ClientHello, before the certificate is refused.
	t.Run("the probe's own transport offers no h2", func(t *testing.T) {
		offers := make(chan []string, 2)
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		srv.EnableHTTP2 = true
		srv.TLS = &tls.Config{MinVersion: tls.VersionTLS12, GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			offers <- hello.SupportedProtos
			return nil, nil
		}}
		srv.StartTLS()
		t.Cleanup(srv.Close)
		target := srv.URL + "/healthz"
		if resp, err := (&http.Client{Transport: &http.Transport{}}).Get(target); err == nil {
			_ = resp.Body.Close()
		}
		if got := <-offers; !slices.Contains(got, "h2") {
			t.Fatalf("premise: a default transport offered %q in ALPN, want h2 among them", got)
		}

		_ = Check(io.Discard, DefaultTimeout, target)
		if got := <-offers; slices.Contains(got, "h2") {
			t.Errorf("the probe offered %q in ALPN, want no h2", got)
		}
	})
	t.Run("a TLS listener offering h2", func(t *testing.T) {
		ca := newTestCA(t)
		srv := ca.unstartedMismatchedServer(t, "localhost")
		protos := recordProtocols(srv)
		srv.EnableHTTP2 = true
		srv.StartTLS()
		target := localhostURL(t, srv) + "/healthz"
		premise := &http.Client{Transport: &http.Transport{
			ForceAttemptHTTP2: true,
			TLSClientConfig:   &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: ca.pool},
		}}
		requireProtocol(t, premise, target, protos, "HTTP/2.0")

		trustCA(t, ca)
		if code := Check(io.Discard, DefaultTimeout, target); code != 0 {
			t.Fatalf("Check = %d, want 0", code)
		}
		if got := <-protos; got != "HTTP/1.1" {
			t.Errorf("the listener received %s, want HTTP/1.1", got)
		}
	})
	t.Run("a cleartext listener accepting h2c", func(t *testing.T) {
		srv := httptest.NewUnstartedServer(nil)
		protos := recordProtocols(srv)
		srv.Config.Protocols = new(http.Protocols)
		srv.Config.Protocols.SetHTTP1(true)
		srv.Config.Protocols.SetUnencryptedHTTP2(true)
		srv.Start()
		t.Cleanup(srv.Close)
		target := srv.URL + "/healthz"
		h2c := &http.Transport{Protocols: new(http.Protocols)}
		h2c.Protocols.SetUnencryptedHTTP2(true)
		requireProtocol(t, &http.Client{Transport: h2c}, target, protos, "HTTP/2.0")

		if code := Check(io.Discard, DefaultTimeout, target); code != 0 {
			t.Fatalf("Check = %d, want 0", code)
		}
		if got := <-protos; got != "HTTP/1.1" {
			t.Errorf("the listener received %s, want HTTP/1.1", got)
		}
	})
}

// recordProtocols makes srv answer 200 and report the protocol of each
// request it receives.
func recordProtocols(srv *httptest.Server) <-chan string {
	protos := make(chan string, 2)
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		protos <- r.Proto
		w.WriteHeader(http.StatusOK)
	})
	return protos
}

// requireProtocol is the premise of a protocol case: control's GET of target
// reaches the listener over want.
func requireProtocol(t *testing.T, control *http.Client, target string, protos <-chan string, want string) {
	t.Helper()
	resp, err := control.Get(target)
	if err != nil {
		t.Fatalf("premise: GET over %s error = %v", want, err)
	}
	_ = resp.Body.Close()
	if got := <-protos; got != want {
		t.Fatalf("premise: the listener received %s, want %s", got, want)
	}
}

// TestCheck_oneAttemptPerURL pins the probe's single attempt per URL: the
// orchestrator owns retries. A connection the listener drops after reading the
// request is a failure, not a retry, and no connection carries over to the
// next URL, where net/http would retry an idempotent request that a reused
// connection lost (persistConn.shouldRetryRequest).
func TestCheck_oneAttemptPerURL(t *testing.T) {
	t.Run("a dropped connection is not retried", func(t *testing.T) {
		target, requests := droppingServer(t, 1)
		if code := Check(io.Discard, DefaultTimeout, target); code != 1 {
			t.Errorf("Check = %d, want 1", code)
		}
		if n := requests.Load(); n != 1 {
			t.Errorf("the listener saw %d requests, want 1", n)
		}
	})
	t.Run("no connection carries over to the next URL", func(t *testing.T) {
		target, requests := droppingServer(t, 2)
		var out strings.Builder
		if code := Check(&out, DefaultTimeout, target, target); code != 1 {
			t.Errorf("Check = %d, want 1", code)
		}
		if got := out.String(); !strings.HasPrefix(got, "unhealthy: URL 2: ") || strings.Contains(got, "URL 1") {
			t.Errorf("output = %q, want one line for URL 2", got)
		}
		if n := requests.Load(); n != 2 {
			t.Errorf("the listener saw %d requests, want 2", n)
		}
	})
}

// droppingServer answers 200 to each request before the nth, counted from 1,
// and from the nth on closes the connection without answering. It returns the
// target and the count of requests received.
func droppingServer(t *testing.T, nth int32) (string, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) < nth {
			w.WriteHeader(http.StatusOK)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Errorf("ResponseWriter = %T, want an http.Hijacker", w)
			return
		}
		conn, _, err := hj.Hijack()
		if err != nil {
			t.Errorf("Hijack() error = %v", err)
			return
		}
		_ = conn.Close()
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/healthz", &requests
}

// countingTransport answers every request with 200 and counts them, so a case
// whose subject is a refusal before dispatch fails if a request is sent.
func countingTransport(t *testing.T) *atomic.Int32 {
	t.Helper()
	var requests atomic.Int32
	withTransport(t, roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		requests.Add(1)
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: http.NoBody, Request: r}, nil
	}))
	return &requests
}

// TestFailure_reasonsCarryNoValue pins each reason a failed GET gives and the
// property every one of them has: the *url.Error client.Do returns quotes the
// URL, and a lookup failure inside it repeats the host, so a reason that
// restated either would put a credential in the health log.
func TestFailure_reasonsCarryNoValue(t *testing.T) {
	host := credential + ".invalid"
	// spent is a probe whose own budget expired; the other cases run under a
	// live budget, so only the resolver's clock can have run out.
	spent, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	tests := []struct {
		name string
		ctx  context.Context
		err  error
		want string
	}{
		{"deadline", spent, context.DeadlineExceeded, "no answer within 4s"},
		{"deadline beside a lookup timeout", spent, &net.DNSError{Err: "i/o timeout", Name: markerDNS, Server: markerDNS, IsTimeout: true, UnwrapErr: context.DeadlineExceeded}, "no answer within 4s"},
		{"lookup timeout that is also temporary", context.Background(), &net.DNSError{Err: "i/o timeout", Name: markerDNS, Server: markerDNS, IsTimeout: true, IsTemporary: true}, "the host lookup timed out"},
		{"lookup timeout", context.Background(), &net.DNSError{Err: "timeout", Name: markerDNS, Server: markerDNS, IsTimeout: true}, "the host lookup timed out"},
		{"resolver deadline", context.Background(), &net.DNSError{Err: "i/o timeout", Name: markerDNS, Server: markerDNS, IsTimeout: true, UnwrapErr: context.DeadlineExceeded}, "the host lookup timed out"},
		{"lookup temporary", context.Background(), &net.DNSError{Err: "server misbehaving", Name: markerDNS, Server: markerDNS, IsTemporary: true}, "the host lookup failed temporarily"},
		{"no such host", context.Background(), &net.DNSError{Err: "no such host", Name: markerDNS, Server: markerDNS, IsNotFound: true}, "the host does not resolve"},
		// A resolver answering REFUSED sets no flag: it established no fact
		// about the name, so the reason may not claim the name has no address.
		{"lookup unclassified", context.Background(), &net.DNSError{Err: "server misbehaving", Name: markerDNS, Server: markerDNS}, "the host lookup failed"},
		{"errno", context.Background(), dialError(os.NewSyscallError("connect", syscall.Errno(1))), syscall.Errno(1).Error()},
		{"errno directly under the dial", context.Background(), dialError(syscall.Errno(1)), syscall.Errno(1).Error()},
		// An unreadable CA bundle: the errno is the certificate store's, and
		// a reason naming it would blame the connection.
		{"errno under a certificate error", context.Background(), certStoreError(), "the request failed"},
		{"errno under a certificate error under a dial", context.Background(), dialError(certStoreError()), "the request failed"},
		{"anything else", context.Background(), errors.New("tls: handshake failure for " + markerCert), "the request failed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := &url.Error{Op: "Get", URL: "http://" + host + ":7681/healthz", Err: tc.err}
			got := failure(tc.ctx, err, 4*time.Second)
			if got != tc.want {
				t.Errorf("failure(%v) = %q, want %q", err, got, tc.want)
			}
			for _, absent := range []string{credential, markerDNS, markerAddr, markerCert} {
				if strings.Contains(got, absent) {
					t.Errorf("reason %q holds %q", got, absent)
				}
			}
		})
	}
}

// certStoreError is the chain a verification with no usable roots returns
// when the CA bundle cannot be read.
func certStoreError() error {
	return &tls.CertificateVerificationError{Err: x509.SystemRootsError{
		Err: &fs.PathError{Op: "open", Path: "/etc/ssl/" + markerCert, Err: syscall.Errno(1)},
	}}
}

// TestOneLine pins the operating system's message as the line a reason is:
// Windows keeps line breaks inside a system message, and an empty message, or
// one holding a rune unicode.IsPrint refuses, is replaced by fixed text.
func TestOneLine(t *testing.T) {
	tests := []struct {
		name string
		msg  string
		want string
	}{
		{"one line", "connection refused", "connection refused"},
		{"a two-line system message", "A connection attempt failed\r\nbecause the connected party did not respond.\r\n", "A connection attempt failed because the connected party did not respond."},
		{"empty", "", "the connection failed"},
		{"only line breaks", "\r\n", "the connection failed"},
		{"a control byte", "refused\x1b[2J", "the connection failed"},
		{"only a zero-width space", "\u200b", "the connection failed"},
		{"a zero-width space inside", "refused\u200b", "the connection failed"},
		{"a no-break space between words", "connection\u00a0refused", "connection refused"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := oneLine(tc.msg); got != tc.want {
				t.Errorf("oneLine(%q) = %q, want %q", tc.msg, got, tc.want)
			}
		})
	}
}

// TestFailure_errnoMessageIsOneLine pins the path from a dial's errno to the
// reason: the message passes through oneLine, so a Windows system message,
// which keeps its line breaks, still makes one line.
func TestFailure_errnoMessageIsOneLine(t *testing.T) {
	const windows = "A connection attempt failed because the connected party did not properly respond after a period of time.\r\n"
	old := errnoMessage
	errnoMessage = func(syscall.Errno) string { return windows }
	t.Cleanup(func() { errnoMessage = old })

	err := &url.Error{Op: "Get", URL: "http://127.0.0.1:7681/healthz", Err: dialError(os.NewSyscallError("connectex", syscall.Errno(10060)))}
	want := "A connection attempt failed because the connected party did not properly respond after a period of time."
	if got := failure(t.Context(), err, time.Second); got != want {
		t.Errorf("failure(%v) = %q, want %q", err, got, want)
	}
}

// TestCheck_urlsShareOneDeadline pins the shared budget: every request carries
// the same absolute deadline, and once it passes a later URL fails without its
// listener seeing a request.
func TestCheck_urlsShareOneDeadline(t *testing.T) {
	t.Run("one deadline on every request", func(t *testing.T) {
		var deadlines []time.Time
		withTransport(t, roundTripperFunc(func(r *http.Request) (*http.Response, error) {
			d, ok := r.Context().Deadline()
			if !ok {
				t.Error("a request carries no deadline")
			}
			deadlines = append(deadlines, d)
			return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: http.NoBody, Request: r}, nil
		}))
		if code := Check(io.Discard, DefaultTimeout, "http://a.invalid/healthz", "http://b.invalid/healthz"); code != 0 {
			t.Errorf("Check = %d, want 0", code)
		}
		if len(deadlines) != 2 {
			t.Fatalf("the transport saw %d requests, want 2", len(deadlines))
		}
		if !deadlines[0].Equal(deadlines[1]) {
			t.Errorf("deadlines = %v and %v, want one", deadlines[0], deadlines[1])
		}
	})
	t.Run("a spent budget reaches no later listener", func(t *testing.T) {
		hung := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		}))
		t.Cleanup(hung.Close)
		var requests atomic.Int32
		healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			requests.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		t.Cleanup(healthy.Close)

		var out strings.Builder
		if code := Check(&out, 200*time.Millisecond, hung.URL+"/healthz", healthy.URL+"/healthz"); code != 1 {
			t.Errorf("Check = %d, want 1", code)
		}
		want := "unhealthy: URL 1: no answer within 200ms\nunhealthy: URL 2: no answer within 200ms\n"
		if got := out.String(); got != want {
			t.Errorf("output = %q, want %q", got, want)
		}
		if n := requests.Load(); n != 0 {
			t.Errorf("the healthy listener saw %d requests, want 0", n)
		}
	})
}

func TestCheck_allHealthy(t *testing.T) {
	a := statusServer(t, http.StatusOK)
	b := statusServer(t, http.StatusNoContent)

	var out strings.Builder
	code := Check(&out, DefaultTimeout, a.URL, b.URL)
	if code != 0 {
		t.Errorf("code = %d, want 0", code)
	}
	if out.Len() != 0 {
		t.Errorf("output = %q, want empty", out.String())
	}
}

// TestCheck_failureNamesThePositionNotTheURL pins the URL mode's failure line:
// the URL's position in the call, never the URL, which carries the host, the
// port and the path.
func TestCheck_failureNamesThePositionNotTheURL(t *testing.T) {
	good := statusServer(t, http.StatusOK)
	bad := statusServer(t, http.StatusInternalServerError)

	var out strings.Builder
	code := Check(&out, DefaultTimeout, good.URL+"/good", bad.URL+"/bad/"+credential)
	if code != 1 {
		t.Errorf("code = %d, want 1", code)
	}
	if got, want := out.String(), "unhealthy: URL 2: answered 500 Internal Server Error\n"; got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
	for _, absent := range []string{credential, "/bad", "/good", strings.TrimPrefix(bad.URL, "http://")} {
		if strings.Contains(out.String(), absent) {
			t.Errorf("output %q names %q", out.String(), absent)
		}
	}
}

// TestCheck_probesAllURLs pins that the check does not stop at the
// first failure.
func TestCheck_probesAllURLs(t *testing.T) {
	bad1 := statusServer(t, http.StatusInternalServerError)
	bad2 := statusServer(t, http.StatusNotFound)

	var out strings.Builder
	code := Check(&out, DefaultTimeout, bad1.URL+"/one", bad2.URL+"/two")
	if code != 1 {
		t.Errorf("code = %d, want 1", code)
	}
	for _, want := range []string{
		"unhealthy: URL 1: answered 500 Internal Server Error\n",
		"unhealthy: URL 2: answered 404 Not Found\n",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output %q missing line %q", out.String(), want)
		}
	}
}

// TestCheck_invalidURLNamesItsPosition pins that a URL making no request is
// reported like any other failure, by position and a fixed reason.
func TestCheck_invalidURLNamesItsPosition(t *testing.T) {
	good := statusServer(t, http.StatusOK)

	var out strings.Builder
	code := Check(&out, DefaultTimeout, good.URL, "://"+credential)
	if code != 1 {
		t.Errorf("code = %d, want 1", code)
	}
	if got, want := out.String(), "unhealthy: URL 2: the URL is not valid\n"; got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
}

func TestCheck_noURLs(t *testing.T) {
	var out strings.Builder
	code := Check(&out, DefaultTimeout)
	if code != 1 {
		t.Errorf("code = %d, want 1 (empty probe must not report healthy)", code)
	}
	if !strings.Contains(out.String(), "no URLs") {
		t.Errorf("output = %q, want a no-URLs message", out.String())
	}
}

// The client's transport has no deadline of its own, so Check's context is
// the only bound on a probe: a non-positive timeout must fail before it dials.
func TestCheck_nonPositiveTimeout(t *testing.T) {
	for _, tc := range []struct {
		timeout time.Duration
		want    string
	}{
		{0, "unhealthy: URL 1: no answer within 0s\n"},
		{-time.Second, "unhealthy: URL 1: no answer within -1s\n"},
	} {
		t.Run(tc.timeout.String(), func(t *testing.T) {
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				w.WriteHeader(http.StatusOK)
			}))
			t.Cleanup(srv.Close)

			var out strings.Builder
			if code := Check(&out, tc.timeout, srv.URL+"/healthz"); code != 1 {
				t.Errorf("Check(timeout %v) = %d, want 1", tc.timeout, code)
			}
			if got := out.String(); got != tc.want {
				t.Errorf("output = %q, want %q", got, tc.want)
			}
			if n := requests.Load(); n != 0 {
				t.Errorf("server saw %d requests, want 0", n)
			}
		})
	}
}

func TestCheckSetting_healthy(t *testing.T) {
	srv := statusServer(t, http.StatusOK)

	var out strings.Builder
	code := CheckSetting(&out, DefaultTimeout, "LISTEN_ADDR", srv.Listener.Addr().String(), "/healthz")
	if code != 0 {
		t.Errorf("code = %d, want 0 (output %q)", code, out.String())
	}
	if out.Len() != 0 {
		t.Errorf("output = %q, want empty", out.String())
	}
}

// TestCheckSetting_statusFailureNamesTheSetting pins the line for a served
// verdict: the setting and the status, no address and no peer text.
func TestCheckSetting_statusFailureNamesTheSetting(t *testing.T) {
	srv := statusServer(t, http.StatusServiceUnavailable)

	var out strings.Builder
	if code := CheckSetting(&out, DefaultTimeout, "LISTEN_ADDR", srv.Listener.Addr().String(), "/healthz"); code != 1 {
		t.Errorf("code = %d, want 1", code)
	}
	if got, want := out.String(), "unhealthy: LISTEN_ADDR: answered 503 Service Unavailable\n"; got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
}

// TestCheckSetting_refusedAddressNamesTheSetting pins the lines for an address
// or route the probe cannot turn into a URL. That failure happens before any
// request, and the setting is the only identity the operator needs.
func TestCheckSetting_refusedAddressNamesTheSetting(t *testing.T) {
	tests := []struct {
		name       string
		listenAddr string
		route      string
		want       string
	}{
		{"no port", credential, "/healthz", "unhealthy: LISTEN_ADDR: the listen address is not a host and a port\n"},
		{"bad port", "127.0.0.1:" + credential, "/healthz", "unhealthy: LISTEN_ADDR: the port is not a number from 1 to 65535\n"},
		{"relative route", "127.0.0.1:8080", credential, "unhealthy: LISTEN_ADDR: the path does not start with a slash\n"},
		{"host makes no URL", "a " + credential + ":8080", "/healthz", "unhealthy: LISTEN_ADDR: the listen address gives no valid URL\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var out strings.Builder
			if code := CheckSetting(&out, DefaultTimeout, "LISTEN_ADDR", tc.listenAddr, tc.route); code != 1 {
				t.Errorf("code = %d, want 1", code)
			}
			if got := out.String(); got != tc.want {
				t.Errorf("output = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestCheckSetting_noValueReachesTheOutput pins the property across the four
// places a value can sit in a probed URL. A compose interpolation mistake can
// put a credential on any setting, and Docker keeps a healthcheck's output in
// the container's health log. The cases that would otherwise dial or resolve
// run against a controlled transport, so no case depends on a resolver or on a
// released port staying free.
func TestCheckSetting_noValueReachesTheOutput(t *testing.T) {
	tests := []struct {
		name   string
		setup  func(t *testing.T) (listenAddr, route string)
		want   string
		absent []string
	}{
		{
			name: "value in the host",
			setup: func(t *testing.T) (string, string) {
				withFailingTransport(t, errTransport)
				return markerTarget + ".invalid:7681", "/healthz"
			},
			want:   "unhealthy: LISTEN_ADDR: the request failed\n",
			absent: []string{markerTarget, "7681"},
		},
		{
			name: "value in the port",
			setup: func(*testing.T) (string, string) {
				return "127.0.0.1:" + markerTarget, "/healthz"
			},
			want:   "unhealthy: LISTEN_ADDR: the port is not a number from 1 to 65535\n",
			absent: []string{markerTarget},
		},
		{
			name: "value in the path",
			setup: func(t *testing.T) (string, string) {
				srv := statusServer(t, http.StatusServiceUnavailable)
				return srv.Listener.Addr().String(), "/healthz/" + markerTarget
			},
			want:   "unhealthy: LISTEN_ADDR: answered 503 Service Unavailable\n",
			absent: []string{markerTarget},
		},
		{
			name: "value in the query",
			setup: func(t *testing.T) (string, string) {
				srv := statusServer(t, http.StatusServiceUnavailable)
				return srv.Listener.Addr().String(), "/healthz?token=" + markerTarget
			},
			want:   "unhealthy: LISTEN_ADDR: answered 503 Service Unavailable\n",
			absent: []string{markerTarget},
		},
		{
			name: "the whole address refused",
			setup: func(*testing.T) (string, string) {
				return markerTarget + ":99999", "/healthz"
			},
			want:   "unhealthy: LISTEN_ADDR: the port is not a number from 1 to 65535\n",
			absent: []string{markerTarget, "99999"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			listenAddr, route := tc.setup(t)
			var out strings.Builder
			if code := CheckSetting(&out, DefaultTimeout, "LISTEN_ADDR", listenAddr, route); code != 1 {
				t.Fatalf("code = %d, want 1 (output %q)", code, out.String())
			}
			if got := out.String(); got != tc.want {
				t.Errorf("output = %q, want %q", got, tc.want)
			}
			absent := tc.absent
			if _, port, err := net.SplitHostPort(listenAddr); err == nil {
				absent = append(append([]string{}, absent...), port)
			}
			for _, value := range absent {
				if strings.Contains(out.String(), value) {
					t.Errorf("output = %q carries %q", out.String(), value)
				}
			}
		})
	}
}

// No behavioural test: ProxyFromEnvironment reads the environment once per
// process and skips loopback, so only a non-loopback name would show a proxy,
// and resolving one sends packets off the host.
func TestClientNeverUsesAProxy(t *testing.T) {
	tr := ownTransport(t)
	if tr.Proxy != nil {
		t.Error("client transport has a Proxy func, want nil")
	}
	if !tr.DisableKeepAlives {
		t.Error("client transport keeps idle connections, want DisableKeepAlives")
	}
}

// TestProductionCodeReadsNoEnvironment pins the no-knob rule the guarantee
// rests on: no production file in the module references one of the
// environment APIs environmentAPIs lists, so no switch reading them can change
// a verdict or what a verdict carries. go/parser reads a file whatever its
// build constraints, so a file built for another platform is covered too.
func TestProductionCodeReadsNoEnvironment(t *testing.T) {
	if reads := environmentReads(t, ".."); len(reads) != 0 {
		t.Errorf("production files read the environment: %s", strings.Join(reads, ", "))
	}
}

// environmentReads walks root for the module's production Go files, its test
// files and testdata apart, and returns every reference to an environment API
// as "<file>:<line>:<col> <import path>.<name>".
func environmentReads(t *testing.T, root string) []string {
	t.Helper()
	fset := token.NewFileSet()
	var reads []string
	parsed := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir():
			if d.Name() == "testdata" {
				return fs.SkipDir
			}
			return nil
		case !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go"):
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		parsed++
		reads = append(reads, fileEnvironmentReads(fset, file)...)
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	// Without this the check passes vacuously on a root that holds no source.
	if parsed == 0 {
		t.Fatalf("no production Go file found under %s", root)
	}
	return reads
}

// environmentAPIs are the environment reads the check covers, by import path.
var environmentAPIs = map[string]map[string]bool{
	"os":      {"Getenv": true, "LookupEnv": true, "Environ": true, "ExpandEnv": true},
	"syscall": {"Getenv": true, "Environ": true},
}

// fileEnvironmentReads resolves file's own import names, so a reference is
// matched by the package it names, under an alias or a dot import too, and
// not by its spelling.
func fileEnvironmentReads(fset *token.FileSet, file *ast.File) []string {
	named := map[string]string{}
	var dotted []string
	for _, imp := range file.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil || environmentAPIs[path] == nil {
			continue
		}
		switch {
		case imp.Name == nil:
			named[path[strings.LastIndex(path, "/")+1:]] = path
		case imp.Name.Name == ".":
			dotted = append(dotted, path)
		case imp.Name.Name != "_":
			named[imp.Name.Name] = path
		}
	}
	var reads []string
	selected := map[*ast.Ident]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			selected[n.Sel] = true
			if pkg, ok := n.X.(*ast.Ident); ok && environmentAPIs[named[pkg.Name]][n.Sel.Name] {
				reads = append(reads, fmt.Sprintf("%v %s.%s", fset.Position(n.Pos()), named[pkg.Name], n.Sel.Name))
			}
		case *ast.Ident:
			for _, path := range dotted {
				if !selected[n] && environmentAPIs[path][n.Name] {
					reads = append(reads, fmt.Sprintf("%v %s.%s", fset.Position(n.Pos()), path, n.Name))
				}
			}
		}
		return true
	})
	return reads
}

// TestEnvironmentReads_resolvesImportNames pins the walk's reach: a read under
// an aliased import or a dot import, in files built for other platforms, is
// found by the package it names, and a package of another path imported as
// "os" is not.
func TestEnvironmentReads_resolvesImportNames(t *testing.T) {
	root := t.TempDir()
	for name, src := range map[string]string{
		"alias_windows.go": "package x\n\nimport env \"os\"\n\nfunc f() { _, _ = env.LookupEnv(\"K\") }\n",
		"dot_plan9.go":     "//go:build plan9\n\npackage x\n\nimport . \"syscall\"\n\nvar v, _ = Getenv(\"K\")\n",
		"other.go":         "package x\n\nimport os \"example.test/notos\"\n\nvar w = os.Getenv(\"K\")\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	for _, read := range environmentReads(t, root) {
		pos, call, _ := strings.Cut(read, " ")
		pos = pos[:strings.LastIndex(pos[:strings.LastIndex(pos, ":")], ":")]
		got = append(got, filepath.Base(pos)+" "+call)
	}
	slices.Sort(got)
	if want := []string{"alias_windows.go os.LookupEnv", "dot_plan9.go syscall.Getenv"}; !slices.Equal(got, want) {
		t.Errorf("reads = %q, want %q", got, want)
	}
}

// TestCheckSetting_labelIsAnIdentifier pins the label CheckSetting writes. The
// setting name is the one caller-supplied string the line carries, so a label
// holding a control byte would inject a line into the health log, and a label
// holding a value would disclose it.
func TestCheckSetting_labelIsAnIdentifier(t *testing.T) {
	tests := []struct {
		name    string
		setting string
		want    string
	}{
		{"environment variable name", "LISTEN_ADDR", "LISTEN_ADDR"},
		{"dotted and dashed", "listen.addr-2", "listen.addr-2"},
		{"64 bytes", strings.Repeat("A", 64), strings.Repeat("A", 64)},
		{"empty", "", "setting"},
		{"65 bytes", strings.Repeat("A", 65), "setting"},
		{"newline", "LISTEN\nADDR", "setting"},
		{"escape byte", "\x1bADDR", "setting"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var out strings.Builder
			if code := CheckSetting(&out, DefaultTimeout, tc.setting, "LISTEN_ADDR", "/healthz"); code != 1 {
				t.Fatalf("code = %d, want 1 (output %q)", code, out.String())
			}
			want := "unhealthy: " + tc.want + ": the listen address is not a host and a port\n"
			if got := out.String(); got != want {
				t.Errorf("output = %q, want %q", got, want)
			}
		})
	}
}

// TestCheckSetting_labelOnAServedVerdict pins the label on the line a served
// answer writes, the second place CheckSetting writes it.
func TestCheckSetting_labelOnAServedVerdict(t *testing.T) {
	srv := statusServer(t, http.StatusServiceUnavailable)
	var out strings.Builder
	if code := CheckSetting(&out, DefaultTimeout, "LISTEN\nADDR", srv.Listener.Addr().String(), "/healthz"); code != 1 {
		t.Fatalf("code = %d, want 1 (output %q)", code, out.String())
	}
	if got, want := out.String(), "unhealthy: setting: answered 503 Service Unavailable\n"; got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
}

// TestCheckSetting_swappedArguments pins the mistake the signature allows:
// setting and listenAddr are both strings, so passing them the other way
// round compiles. The reason carries no value either way. The label is the
// caller's own string: an address with a port is not an identifier, so it is
// written as "setting", while a colon-free host is one and passes through,
// which is why the godoc asks for a public name.
func TestCheckSetting_swappedArguments(t *testing.T) {
	tests := []struct {
		name    string
		setting string
		want    string
		absent  []string
	}{
		{"an address with a port", "127.0.0.1:8123", "setting", []string{"127.0.0.1", "8123"}},
		{"a host with no port", "localhost", "localhost", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var out strings.Builder
			if code := CheckSetting(&out, DefaultTimeout, tc.setting, "LISTEN_ADDR", "/healthz"); code != 1 {
				t.Fatalf("code = %d, want 1 (output %q)", code, out.String())
			}
			want := "unhealthy: " + tc.want + ": the listen address is not a host and a port\n"
			if got := out.String(); got != want {
				t.Errorf("output = %q, want %q", got, want)
			}
			for _, absent := range tc.absent {
				if strings.Contains(out.String(), absent) {
					t.Errorf("output = %q carries %q", out.String(), absent)
				}
			}
		})
	}
}

// TestCheckSetting_sendsTheRouteAsWritten pins what the listener receives. The
// route is the application's own, so its escaping and its query go on the wire
// unchanged; a fragment is the client's and goes nowhere.
func TestCheckSetting_sendsTheRouteAsWritten(t *testing.T) {
	tests := []struct {
		name     string
		route    string
		wantURI  string
		wantPath string
	}{
		{"a query", "/ready?full=1", "/ready?full=1", "/ready"},
		{"a bare question mark stays", "/ready?", "/ready?", "/ready"},
		{"a fragment is dropped", "/ready?full=1#ui", "/ready?full=1", "/ready"},
		{"an escaped path stays escaped", "/a%20b", "/a%20b", "/a b"},
		{"an escaped slash stays escaped", "/a%2Fb", "/a%2Fb", "/a/b"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv, seen := recordingServer(t)
			var out strings.Builder
			if code := CheckSetting(&out, DefaultTimeout, "LISTEN_ADDR", srv.Listener.Addr().String(), tc.route); code != 0 {
				t.Fatalf("code = %d, want 0 (output %q)", code, out.String())
			}
			got := <-seen
			if got.uri != tc.wantURI {
				t.Errorf("RequestURI = %q, want %q", got.uri, tc.wantURI)
			}
			if got.path != tc.wantPath {
				t.Errorf("r.URL.Path = %q, want %q", got.path, tc.wantPath)
			}
		})
	}
}

// TestCheckSetting_encodedLeadingSlashIsRefused pins the literal slash a route
// starts with. "%2Fready" decodes to a path starting with a slash, and written
// after the authority it would ask for "/%2Fready".
func TestCheckSetting_encodedLeadingSlashIsRefused(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)

	var out strings.Builder
	if code := CheckSetting(&out, DefaultTimeout, "LISTEN_ADDR", srv.Listener.Addr().String(), "%2Fready"); code != 1 {
		t.Errorf("code = %d, want 1", code)
	}
	if got, want := out.String(), "unhealthy: LISTEN_ADDR: the path does not start with a slash\n"; got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
	if n := requests.Load(); n != 0 {
		t.Errorf("the listener saw %d requests, want 0", n)
	}
}

// TestCheck_sendsTheQueryAsWritten pins the same for the URL mode, where the
// caller writes the whole URL.
func TestCheck_sendsTheQueryAsWritten(t *testing.T) {
	srv, seen := recordingServer(t)
	var out strings.Builder
	if code := Check(&out, DefaultTimeout, srv.URL+"/ready?full=1"); code != 0 {
		t.Fatalf("code = %d, want 0 (output %q)", code, out.String())
	}
	got := <-seen
	if got.uri != "/ready?full=1" {
		t.Errorf("RequestURI = %q, want %q", got.uri, "/ready?full=1")
	}
}

// TestCheckSetting_refusesARouteThatIsNotAPath pins the refusals: a route that
// names another origin, or that cannot be parsed, would send the probe
// somewhere the application did not ask for. An empty authority with no path
// names no origin but no path either, so it is refused as a path.
func TestCheckSetting_refusesARouteThatIsNotAPath(t *testing.T) {
	const notAPath = "unhealthy: LISTEN_ADDR: the route is not a valid path\n"
	const noSlash = "unhealthy: LISTEN_ADDR: the path does not start with a slash\n"
	tests := []struct {
		name  string
		route string
		want  string
	}{
		{"a network path", "//" + markerTarget + ".invalid/x", notAPath},
		{"an absolute URL", "http://" + markerTarget + ".invalid/y", notAPath},
		{"an invalid escape", "/a%zz" + markerTarget, notAPath},
		{"an opaque route", "mailto:" + markerTarget, notAPath},
		{"an empty authority", "//", noSlash},
		{"an empty authority with a query", "//?q=1", noSlash},
		{"userinfo alone", "//" + markerTarget + "@/ready", notAPath},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Every request would read healthy, so only a refusal before any
			// request gives the refusal's text.
			var requests atomic.Int32
			withTransport(t, roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				requests.Add(1)
				return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: http.NoBody, Request: r}, nil
			}))
			var out strings.Builder
			code := CheckSetting(&out, DefaultTimeout, "LISTEN_ADDR", "127.0.0.1:8080", tc.route)
			if n := requests.Load(); n != 0 {
				t.Errorf("the transport saw %d requests, want 0", n)
			}
			if code != 1 {
				t.Fatalf("code = %d, want 1 (output %q)", code, out.String())
			}
			want := tc.want
			if got := out.String(); got != want {
				t.Errorf("output = %q, want %q", got, want)
			}
			if strings.Contains(out.String(), markerTarget) {
				t.Errorf("output = %q carries the route", out.String())
			}
		})
	}
}

// TestGet_crossOriginRedirectIsRefused pins that no request leaves the
// origin the probe started from: a redirect to another scheme, host or port
// fails before the client sends anything there, also after a same-origin hop,
// since the request would carry the path and query the listener chose.
func TestGet_crossOriginRedirectIsRefused(t *testing.T) {
	var reached atomic.Int32
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(second.Close)
	var firstRequests atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/away", func(w http.ResponseWriter, r *http.Request) {
		firstRequests.Add(1)
		http.Redirect(w, r, second.URL+"/ready?token="+markerTarget, http.StatusFound)
	})
	mux.HandleFunc("/hop", func(w http.ResponseWriter, r *http.Request) {
		firstRequests.Add(1)
		http.Redirect(w, r, "/away", http.StatusFound)
	})
	first := httptest.NewServer(mux)
	t.Cleanup(first.Close)

	tests := []struct {
		name     string
		path     string
		requests int32
	}{
		{"a redirect to another port", "/away", 1},
		{"the same after a same-origin hop", "/hop", 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			reached.Store(0)
			firstRequests.Store(0)
			if reason := get(t.Context(), DefaultTimeout, first.URL+tc.path+"?token="+markerTarget); reason != "redirected to another origin" {
				t.Errorf("reason = %q, want %q", reason, "redirected to another origin")
			}
			if n := reached.Load(); n != 0 {
				t.Errorf("the other origin saw %d requests, want 0", n)
			}
			if n := firstRequests.Load(); n != tc.requests {
				t.Errorf("the first origin saw %d requests, want %d", n, tc.requests)
			}
		})
	}
}

// TestGet_zonedRedirectSendsNoReferer pins the Referer of a same-origin hop
// on a zoned IPv6 host: the client builds it from the previous URL, zone
// included, and the zone names an interface of the probing machine. The
// transport answers in place of a link-local listener.
func TestGet_zonedRedirectSendsNoReferer(t *testing.T) {
	referer := make(chan []string, 1)
	withTransport(t, roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/old" {
			return &http.Response{
				StatusCode: http.StatusFound, Status: "302 Found",
				Header: http.Header{"Location": {"/new"}}, Body: http.NoBody, Request: r,
			}, nil
		}
		referer <- r.Header.Values("Referer")
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Body: http.NoBody, Request: r}, nil
	}))

	if reason := get(t.Context(), DefaultTimeout, "http://[fe80::1%25eth0]:8080/old"); reason != "" {
		t.Fatalf("reason = %q, want none", reason)
	}
	if got := <-referer; len(got) != 0 {
		t.Errorf("Referer at /new = %q, want none", got)
	}
}

// TestGet_sameOriginRedirectDropsTheFragment pins the Referer a same-origin
// hop keeps: the client builds it from the previous URL, fragment included,
// and a fragment is the client's own and never goes on the wire.
func TestGet_sameOriginRedirectDropsTheFragment(t *testing.T) {
	referer := make(chan string, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/old", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/new", http.StatusFound)
	})
	mux.HandleFunc("/new", func(w http.ResponseWriter, r *http.Request) {
		referer <- r.Header.Get("Referer")
		w.WriteHeader(http.StatusOK)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	if reason := get(t.Context(), DefaultTimeout, srv.URL+"/old#private-note"); reason != "" {
		t.Fatalf("reason = %q, want none", reason)
	}
	if got, want := <-referer, srv.URL+"/old"; got != want {
		t.Errorf("Referer at /new = %q, want %q", got, want)
	}
}

// TestKeepRedirectsQuiet_origin pins what one origin is: RFC 6454's scheme,
// host and port, with the spellings of one origin equal (RFC 3986 section
// 6.2.2 case, an IP address as an address, a port as a number with the
// scheme's default) and any other difference refused. A followed hop keeps a
// Referer without its fragment, and none on a zoned host.
func TestKeepRedirectsQuiet_origin(t *testing.T) {
	const refused = "refused"
	tests := []struct {
		name string
		from string
		to   string
		want string
	}{
		{"the same origin", "http://example.test/old#private-note", "http://example.test/new", "http://example.test/old"},
		{"the host in another case", "http://Example.TEST/old", "http://example.test/new", "http://Example.TEST/old"},
		{"an explicit default port", "http://example.test:80/old", "http://example.test/new", "http://example.test:80/old"},
		{"the default port of https", "https://example.test/old", "https://example.test:443/new", "https://example.test/old"},
		{"a port with a leading zero", "http://example.test:08080/old", "http://example.test:8080/new", "http://example.test:08080/old"},
		{"an IPv6 address spelled two ways", "http://[0:0::1]:8080/old", "http://[::1]:8080/new", "http://[0:0::1]:8080/old"},
		{"a zoned IPv6 host", "http://[fe80::1%25eth0]:8080/old", "http://[fe80::1%25eth0]:8080/new", ""},
		{"another host", "http://example.test/old", "http://other.test/new", refused},
		{"another scheme only", "http://example.test/old", "https://example.test/new", refused},
		{"another port only", "http://example.test:8080/old", "http://example.test:8081/new", refused},
		{"the default port of another scheme", "http://example.test:443/old", "https://example.test/new", refused},
		{"a trailing dot", "http://example.test/old", "http://example.test./new", refused},
		{"another zone", "http://[fe80::1%25eth0]:8080/old", "http://[fe80::1%25eth1]:8080/new", refused},
		{"a zone added", "http://[fe80::1]:8080/old", "http://[fe80::1%25eth0]:8080/new", refused},
		{"an IPv4-mapped spelling", "http://127.0.0.1:8080/old", "http://[::ffff:127.0.0.1]:8080/new", refused},
		{"a host byte that is no valid UTF-8", "http://a%FE.test/old", "http://a%FE.test/new", "http://a%FE.test/old"},
		{"the same host byte under another case", "http://A%FE.test/old", "http://a%FE.test/new", "http://A%FE.test/old"},
		{"two host bytes that are each no valid UTF-8", "http://a%FE.test/old", "http://a%FF.test/new", refused},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			first, err := http.NewRequest(http.MethodGet, tc.from, http.NoBody)
			if err != nil {
				t.Fatal(err)
			}
			req, err := http.NewRequest(http.MethodGet, tc.to, http.NoBody)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Referer", first.URL.String())
			err = keepRedirectsQuiet(req, []*http.Request{first})
			if tc.want == refused {
				if !errors.Is(err, errCrossOrigin) {
					t.Errorf("keepRedirectsQuiet error = %v, want %v", err, errCrossOrigin)
				}
				return
			}
			if err != nil {
				t.Fatalf("keepRedirectsQuiet error = %v, want none", err)
			}
			if got := req.Header.Get("Referer"); got != tc.want {
				t.Errorf("Referer = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestKeepRedirectsQuiet_comparesWithTheFirstRequest pins the origin a hop is
// compared with: the URL the probe started from, not the hop before it.
func TestKeepRedirectsQuiet_comparesWithTheFirstRequest(t *testing.T) {
	var via []*http.Request
	for _, u := range []string{"http://example.test/a", "http://other.test/b"} {
		r, err := http.NewRequest(http.MethodGet, u, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		via = append(via, r)
	}
	req, err := http.NewRequest(http.MethodGet, "http://other.test/c", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	if err := keepRedirectsQuiet(req, via); !errors.Is(err, errCrossOrigin) {
		t.Errorf("keepRedirectsQuiet error = %v, want %v", err, errCrossOrigin)
	}
}

// TestKeepRedirectsQuiet_crossOriginBeforeTheHopLimit pins the order of the
// two refusals: the origin is compared before the hop count, so a tenth hop
// to another origin gets the named cross-origin reason and not the generic
// one the limit gives. Both arms refuse, and the named reason is the more
// specific truth.
func TestKeepRedirectsQuiet_crossOriginBeforeTheHopLimit(t *testing.T) {
	var via []*http.Request
	for range 10 {
		r, err := http.NewRequest(http.MethodGet, "http://example.test/hop", http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		via = append(via, r)
	}
	req, err := http.NewRequest(http.MethodGet, "http://other.test/new", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	if err := keepRedirectsQuiet(req, via); !errors.Is(err, errCrossOrigin) {
		t.Errorf("keepRedirectsQuiet error = %v, want %v", err, errCrossOrigin)
	}
}

// TestGet_crossOriginAtTheHopLimitNamesTheOrigin is the same order through
// the client: the tenth hop leaves the origin, so the verdict is the
// cross-origin refusal rather than the request-failed reason the limit gives,
// and the other origin still sees no request.
func TestGet_crossOriginAtTheHopLimitNamesTheOrigin(t *testing.T) {
	var reached atomic.Int32
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(second.Close)
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		left, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/hop/"))
		switch {
		case err != nil:
			t.Errorf("the fixture was asked for %q", r.URL.Path)
		case left == 0:
			http.Redirect(w, r, second.URL+"/ready", http.StatusFound)
		default:
			// A relative Location keeps the hop inside this origin.
			http.Redirect(w, r, "/hop/"+strconv.Itoa(left-1), http.StatusFound)
		}
	}))
	t.Cleanup(first.Close)

	if reason := get(t.Context(), DefaultTimeout, first.URL+"/hop/9"); reason != "redirected to another origin" {
		t.Errorf("reason = %q, want %q", reason, "redirected to another origin")
	}
	if n := reached.Load(); n != 0 {
		t.Errorf("the other origin saw %d requests, want 0", n)
	}
}

// TestGet_redirectChainLength pins http.Client's own limit, which the custom
// CheckRedirect carries: ten requests, so nine redirects are followed and a
// tenth is not.
func TestGet_redirectChainLength(t *testing.T) {
	tests := []struct {
		name      string
		redirects int
		want      string
	}{
		{"nine redirects", 9, ""},
		{"ten redirects", 10, "the request failed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				left, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/hop/"))
				if err != nil || left == 0 {
					w.WriteHeader(http.StatusOK)
					return
				}
				http.Redirect(w, r, "/hop/"+strconv.Itoa(left-1), http.StatusFound)
			}))
			t.Cleanup(srv.Close)

			if reason := get(t.Context(), DefaultTimeout, srv.URL+"/hop/"+strconv.Itoa(tc.redirects)); reason != tc.want {
				t.Errorf("reason = %q, want %q", reason, tc.want)
			}
			if n := requests.Load(); n != 10 {
				t.Errorf("the listener saw %d requests, want 10", n)
			}
		})
	}
}

// TestGet_redirectLimit pins the limit a custom CheckRedirect takes over from
// http.Client, and that the last Location does not reach the reason: at the
// limit the client puts it in url.Error.URL.
func TestGet_redirectLimit(t *testing.T) {
	srv := loopServer(t, markerLocation)

	reason := get(t.Context(), DefaultTimeout, srv.URL+"/start")
	if reason != "the request failed" {
		t.Errorf("reason = %q, want %q", reason, "the request failed")
	}
	if strings.Contains(reason, markerLocation) {
		t.Errorf("reason %q carries the Location the peer wrote", reason)
	}
}

// TestGet_malformedLocation pins the other Location path: the client quotes an
// unparseable Location inside the error it returns.
func TestGet_malformedLocation(t *testing.T) {
	srv := locationServer(t, "://"+markerLocation)

	reason := get(t.Context(), DefaultTimeout, srv.URL+"/old")
	if reason != "the request failed" {
		t.Errorf("reason = %q, want %q", reason, "the request failed")
	}
	if strings.Contains(reason, markerLocation) {
		t.Errorf("reason %q carries the Location the peer wrote", reason)
	}
}

// TestCheck_noSourceReachesTheOutput walks every source a value can come from
// on the URL path of Check: the target the caller wrote, the four pieces of
// text the answering peer chooses, the certificate it presents, and the two
// fields a dial failure carries. Each source plants its own marker, so a line
// that carried one names where it came from.
func TestCheck_noSourceReachesTheOutput(t *testing.T) {
	tests := []struct {
		name   string
		setup  func(t *testing.T) string
		want   string
		absent []string
	}{
		{
			name: "the target the caller wrote",
			setup: func(t *testing.T) string {
				return statusServer(t, http.StatusServiceUnavailable).URL + "/" + markerTarget + "?token=" + markerTarget
			},
			want:   "unhealthy: URL 1: answered 503 Service Unavailable\n",
			absent: []string{markerTarget},
		},
		{
			name:   "the peer's reason phrase",
			setup:  func(t *testing.T) string { return phraseServer(t, markerPhrase).URL + "/healthz" },
			want:   "unhealthy: URL 1: answered 503 Service Unavailable\n",
			absent: []string{markerPhrase},
		},
		{
			name:   "a response header",
			setup:  func(t *testing.T) string { return headerServer(t, markerHeader).URL + "/healthz" },
			want:   "unhealthy: URL 1: answered 503 Service Unavailable\n",
			absent: []string{markerHeader},
		},
		{
			name:   "the response body",
			setup:  func(t *testing.T) string { return bodyServer(t, markerBody).URL + "/healthz" },
			want:   "unhealthy: URL 1: answered 503 Service Unavailable\n",
			absent: []string{markerBody},
		},
		{
			name:   "a malformed Location",
			setup:  func(t *testing.T) string { return locationServer(t, "://"+markerLocation).URL + "/old" },
			want:   "unhealthy: URL 1: the request failed\n",
			absent: []string{markerLocation},
		},
		{
			name:   "a redirect chain past the limit",
			setup:  func(t *testing.T) string { return loopServer(t, markerLocation).URL + "/start" },
			want:   "unhealthy: URL 1: the request failed\n",
			absent: []string{markerLocation},
		},
		{
			name: "the server certificate's name",
			setup: func(t *testing.T) string {
				ca := newTestCA(t)
				srv := ca.mismatchedServer(t, markerCert+".invalid")
				target := localhostURL(t, srv) + "/healthz"
				requireErrorNaming(t, trustCA(t, ca), target, markerCert)
				return target
			},
			want:   "unhealthy: URL 1: the request failed\n",
			absent: []string{markerCert},
		},
		{
			name: "a lookup failure and the remote address",
			setup: func(t *testing.T) string {
				withFailingTransport(t, dialError(&net.DNSError{Err: "server misbehaving", Name: markerDNS, Server: markerDNS}))
				return "http://127.0.0.1:7681/healthz"
			},
			want:   "unhealthy: URL 1: the host lookup failed\n",
			absent: []string{markerDNS, markerAddr},
		},
		{
			name: "an errno and the remote address",
			setup: func(t *testing.T) string {
				withFailingTransport(t, dialError(os.NewSyscallError("connect", syscall.Errno(1))))
				return "http://127.0.0.1:7681/healthz"
			},
			want:   "unhealthy: URL 1: " + syscall.Errno(1).Error() + "\n",
			absent: []string{markerAddr},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			target := tc.setup(t)
			var out strings.Builder
			if code := Check(&out, DefaultTimeout, target); code != 1 {
				t.Fatalf("Check = %d, want 1 (output %q)", code, out.String())
			}
			if got := out.String(); got != tc.want {
				t.Errorf("output = %q, want %q", got, tc.want)
			}
			for _, absent := range withPort(t, target, tc.absent) {
				if strings.Contains(out.String(), absent) {
					t.Errorf("output = %q carries %q", out.String(), absent)
				}
			}
		})
	}
}

// TestCheckSetting_noSourceReachesTheOutput is the same walk through the
// setting mode, where the probe builds the URL from the address and the route.
func TestCheckSetting_noSourceReachesTheOutput(t *testing.T) {
	route := "/" + markerTarget + "?token=" + markerTarget
	tests := []struct {
		name   string
		setup  func(t *testing.T) string
		want   string
		absent []string
	}{
		{
			name:   "the peer's reason phrase",
			setup:  func(t *testing.T) string { return phraseServer(t, markerPhrase).Listener.Addr().String() },
			want:   "unhealthy: LISTEN_ADDR: answered 503 Service Unavailable\n",
			absent: []string{markerPhrase},
		},
		{
			name:   "a response header",
			setup:  func(t *testing.T) string { return headerServer(t, markerHeader).Listener.Addr().String() },
			want:   "unhealthy: LISTEN_ADDR: answered 503 Service Unavailable\n",
			absent: []string{markerHeader},
		},
		{
			name:   "the response body",
			setup:  func(t *testing.T) string { return bodyServer(t, markerBody).Listener.Addr().String() },
			want:   "unhealthy: LISTEN_ADDR: answered 503 Service Unavailable\n",
			absent: []string{markerBody},
		},
		{
			name:   "a malformed Location",
			setup:  func(t *testing.T) string { return locationServer(t, "://"+markerLocation).Listener.Addr().String() },
			want:   "unhealthy: LISTEN_ADDR: the request failed\n",
			absent: []string{markerLocation},
		},
		{
			name:   "a redirect chain past the limit",
			setup:  func(t *testing.T) string { return loopServer(t, markerLocation).Listener.Addr().String() },
			want:   "unhealthy: LISTEN_ADDR: the request failed\n",
			absent: []string{markerLocation},
		},
		{
			// CheckSetting builds an http URL, so the handshake never starts
			// and the certificate's text cannot reach the line at all: the
			// server answers the plaintext request with 400 instead.
			name: "a TLS listener probed over http",
			setup: func(t *testing.T) string {
				return newTestCA(t).mismatchedServer(t, markerCert+".invalid").Listener.Addr().String()
			},
			want:   "unhealthy: LISTEN_ADDR: answered 400 Bad Request\n",
			absent: []string{markerCert},
		},
		{
			name: "a lookup failure and the remote address",
			setup: func(t *testing.T) string {
				withFailingTransport(t, dialError(&net.DNSError{Err: "server misbehaving", Name: markerDNS, Server: markerDNS}))
				return "127.0.0.1:7681"
			},
			want:   "unhealthy: LISTEN_ADDR: the host lookup failed\n",
			absent: []string{markerDNS, markerAddr},
		},
		{
			name: "an errno and the remote address",
			setup: func(t *testing.T) string {
				withFailingTransport(t, dialError(os.NewSyscallError("connect", syscall.Errno(1))))
				return "127.0.0.1:7681"
			},
			want:   "unhealthy: LISTEN_ADDR: " + syscall.Errno(1).Error() + "\n",
			absent: []string{markerAddr},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			listenAddr := tc.setup(t)
			var out strings.Builder
			if code := CheckSetting(&out, DefaultTimeout, "LISTEN_ADDR", listenAddr, route); code != 1 {
				t.Fatalf("CheckSetting = %d, want 1 (output %q)", code, out.String())
			}
			if got := out.String(); got != tc.want {
				t.Errorf("output = %q, want %q", got, tc.want)
			}
			absent := append([]string{markerTarget}, tc.absent...)
			if _, port, err := net.SplitHostPort(listenAddr); err == nil {
				absent = append(absent, port)
			}
			for _, value := range absent {
				if strings.Contains(out.String(), value) {
					t.Errorf("output = %q carries %q", out.String(), value)
				}
			}
		})
	}
}

// TestCheckSetting_redirectToHTTPSIsRefused pins the one way CheckSetting's
// http URL could reach TLS: a redirect to https is to another origin, so the
// probe never dials the TLS listener and its certificate's name cannot reach
// the line. Check and the binary meet the certificate on an https URL.
func TestCheckSetting_redirectToHTTPSIsRefused(t *testing.T) {
	var accepts atomic.Int32
	tlsSrv := newTestCA(t).unstartedMismatchedServer(t, markerCert+".invalid")
	tlsSrv.Listener = countingListener{Listener: tlsSrv.Listener, accepts: &accepts}
	tlsSrv.StartTLS()
	next := localhostURL(t, tlsSrv) + "/healthz"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, next, http.StatusFound)
	}))
	t.Cleanup(srv.Close)

	var out strings.Builder
	code := CheckSetting(&out, DefaultTimeout, "LISTEN_ADDR", srv.Listener.Addr().String(), "/healthz")
	if want := "unhealthy: LISTEN_ADDR: redirected to another origin\n"; out.String() != want {
		t.Errorf("output = %q, want %q", out.String(), want)
	}
	if code != 1 {
		t.Errorf("CheckSetting = %d, want 1", code)
	}
	if n := accepts.Load(); n != 0 {
		t.Errorf("the TLS listener accepted %d connections, want 0", n)
	}
}

// request is what a handler saw, read after the response so the channel
// carries it across goroutines.
type request struct {
	uri  string
	path string
}

// recordingServer answers 200 and reports the request line it received.
func recordingServer(t *testing.T) (*httptest.Server, <-chan request) {
	t.Helper()
	seen := make(chan request, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- request{uri: r.RequestURI, path: r.URL.Path}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return srv, seen
}

// withPort adds target's port to absent, since the port is a part of the
// target like any other.
func withPort(t *testing.T, target string, absent []string) []string {
	t.Helper()
	u, err := url.Parse(target)
	if err != nil {
		t.Fatalf("test target %q does not parse: %v", target, err)
	}
	if u.Port() == "" {
		return absent
	}
	return append(append([]string{}, absent...), u.Port())
}

// The re-exec harness for Run. The child serves its own listener and takes
// nothing from its environment but the mode and where to report the port, so
// the URL it probes is built in the child: a value the parent passed would be
// a value the probe's output could carry back.
const (
	probeRunMode    = "PROBE_TEST_REEXEC_RUN"
	probePortOut    = "PROBE_TEST_PORT_FILE"
	fixtureReturned = 4
)

// TestMain re-executes the test binary as a probe process whose last call is
// Run, so Run, which ends in os.Exit and writes to the process's own stderr,
// can be observed from outside. In any other mode it runs the package's tests.
func TestMain(m *testing.M) {
	if mode := os.Getenv(probeRunMode); mode != "" {
		runProbeProcess(mode)
		// Run ends the process; falling through would run the tests again.
		os.Exit(fixtureReturned)
	}
	os.Exit(m.Run())
}

// runProbeProcess serves the listener mode names on an ephemeral loopback
// port, open until Run exits the process, reports the port so the parent can
// assert its absence, and ends in Run.
func runProbeProcess(mode string) {
	report := func(format string, args ...any) { fmt.Fprintf(os.Stderr, "fixture: "+format+"\n", args...) }
	h := statusHandler(http.StatusOK)
	if mode == "phrase" {
		h = rawStatusHandler(report, "HTTP/1.1 503 "+markerPhrase)
	}
	srv := httptest.NewServer(h)
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err == nil {
		err = os.WriteFile(os.Getenv(probePortOut), []byte(port), 0o600)
	}
	if err != nil {
		report("%v", err)
		os.Exit(3)
	}
	Run(4*time.Second, srv.URL+"/"+markerTarget+"?token="+markerTarget)
}

// runRun re-executes this test binary as that probe process and returns its
// exit status, its stdout and its stderr apart, the only place Run's writer,
// os.Stderr, can be read, and the port it probed.
func runRun(t *testing.T, mode string) (code int, stdout, stderr, port string) {
	t.Helper()
	requireChildProcess(t)
	// Bounded: every case asserts the child EXITS, so a regression that waited
	// instead would otherwise hold CombinedOutput open until the package-wide
	// timeout panics. Background rather than t.Context(), because cancel is
	// registered as a Cleanup and t.Context() is cancelled before those run.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	portFile := filepath.Join(t.TempDir(), "port")
	cmd := exec.CommandContext(ctx, os.Args[0])
	cmd.Env = append(os.Environ(), probeRunMode+"="+mode, probePortOut+"="+portFile, childGORACE())
	var out, errOut strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exitErr):
		code = exitCode(t, exitErr.ProcessState)
	default:
		t.Fatalf("re-exec as a probe process: %v", err)
	}
	b, err := os.ReadFile(portFile)
	if err != nil || len(b) == 0 {
		t.Fatalf("the child reported no port (%v); stderr: %s", err, errOut.String())
	}
	return code, out.String(), errOut.String(), string(b)
}

// requireChildProcess skips a case whose subject is the probe as a process on
// a platform that starts none: syscall.StartProcess returns ENOSYS under
// js/wasm and wasip1, so there the in-process tests are the whole coverage.
func requireChildProcess(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "js" || runtime.GOOS == "wasip1" {
		t.Skipf("%s starts no child process", runtime.GOOS)
	}
}

// exitCode is the status the child passed to os.Exit.
func exitCode(t *testing.T, state *os.ProcessState) int {
	t.Helper()
	if runtime.GOOS != "plan9" {
		return state.ExitCode()
	}
	code, err := plan9ExitCode(state.Sys())
	if err != nil {
		t.Fatalf("the child's Plan 9 wait status: %v", err)
	}
	return code
}

// plan9ExitCode reads the exit status out of a Plan 9 wait message. Plan 9's
// process status is the string os.Exit wrote and syscall.Waitmsg.ExitStatus
// answers 1 for every nonempty one (syscall/syscall_plan9.go), which would
// make a usage error, a verdict and the fixture's own return one value. The
// field is reached by name because its type exists only on that platform.
func plan9ExitCode(sys any) (int, error) {
	v := reflect.Indirect(reflect.ValueOf(sys))
	if v.Kind() != reflect.Struct {
		return 0, fmt.Errorf("%T is no wait message", sys)
	}
	msg := v.FieldByName("Msg")
	if !msg.IsValid() || msg.Kind() != reflect.String {
		return 0, fmt.Errorf("%T carries no Msg string", sys)
	}
	if msg.String() == "" {
		// Plan 9: a process that exited normally carries no message.
		return 0, nil
	}
	code, err := strconv.Atoi(msg.String())
	if err != nil {
		return 0, fmt.Errorf("the wait message %q is not an exit status", msg.String())
	}
	return code, nil
}

// TestPlan9ExitCode pins the decode the Plan 9 oracle rests on, on any host:
// the wait message is the string os.Exit wrote, so "4" is 4 and not the 1
// that syscall.Waitmsg.ExitStatus reports for every nonempty message.
func TestPlan9ExitCode(t *testing.T) {
	type waitmsg struct {
		Pid int
		Msg string
	}
	tests := []struct {
		name    string
		sys     any
		want    int
		wantErr bool
	}{
		{"a normal exit", &waitmsg{}, 0, false},
		{"a verdict", &waitmsg{Msg: "1"}, 1, false},
		{"a usage status", &waitmsg{Msg: "2"}, 2, false},
		{"the fixture's own return", &waitmsg{Msg: strconv.Itoa(fixtureReturned)}, fixtureReturned, false},
		{"a note", &waitmsg{Msg: "killed"}, 0, true},
		{"another platform's status", 0, 0, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := plan9ExitCode(tc.sys)
			if (err != nil) != tc.wantErr {
				t.Fatalf("plan9ExitCode(%v) error = %v, wantErr %v", tc.sys, err, tc.wantErr)
			}
			if got != tc.want {
				t.Errorf("plan9ExitCode(%v) = %d, want %d", tc.sys, got, tc.want)
			}
		})
	}
}

// childGORACE is the GORACE entry for a re-executed test binary: the inherited
// options plus atexit_sleep_ms=0, since a race-enabled binary otherwise sleeps
// 1 s before it exits (https://go.dev/doc/articles/race_detector#Options). It
// goes after os.Environ() in cmd.Env, because os/exec keeps a key's last value.
func childGORACE() string {
	return "GORACE=" + strings.TrimSpace(os.Getenv("GORACE")+" atexit_sleep_ms=0")
}

// TestRun_exitsWithTheVerdictAndNoValue pins the exported stderr wrapper where
// it can be read at all: Run ends in os.Exit and writes to a stream no test in
// this process holds, so the assertion is the child's whole output. Its URL
// carries one marker and the answering listener's status line another, the
// shape a wrapper that also printed its target would fail on.
func TestRun_exitsWithTheVerdictAndNoValue(t *testing.T) {
	tests := []struct {
		name string
		mode string
		code int
		want string
	}{
		{"the listener answers 2xx", "ok", 0, ""},
		{"the listener answers 503 with its own phrase", "phrase", 1, "unhealthy: URL 1: answered 503 Service Unavailable\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, out, port := runRun(t, tc.mode)
			if code != tc.code {
				t.Errorf("exit code = %d, want %d; output: %s", code, tc.code, out)
			}
			if stdout != "" {
				t.Errorf("stdout = %q, want none", stdout)
			}
			if out != tc.want {
				t.Errorf("output = %q, want %q", out, tc.want)
			}
			for _, absent := range []string{markerTarget, markerPhrase, port} {
				if strings.Contains(stdout+out, absent) {
					t.Errorf("output = %q carries %q", stdout+out, absent)
				}
			}
		})
	}
}
