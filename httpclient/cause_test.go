package httpclient_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/cplieger/go/httpclient/v2"
)

// get issues one GET through client and returns its transport error.
func get(t *testing.T, client *http.Client, url string) error {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err == nil {
		resp.Body.Close()
		t.Fatalf("GET %s succeeded, want a transport error", url)
	}
	return err
}

// closedPort returns an address on loopback nothing listens on. A socket holds the port
// without listening: a port that was only closed can be another program's a moment later.
func closedPort(t *testing.T) string {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		t.Fatal(err)
	}
	held, err := syscall.Getsockname(fd)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("127.0.0.1:%d", held.(*syscall.SockaddrInet4).Port)
}

// hangUpServer accepts each connection and, once the request has arrived,
// closes it without answering: with an RST when reset is set, else with a FIN.
// accepts counts the connections it took.
func hangUpServer(t *testing.T, reset bool) (addr string, accepts *atomic.Int32) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	accepts = new(atomic.Int32)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			accepts.Add(1)
			_, _ = conn.Read(make([]byte, 1024))
			if reset {
				_ = conn.(*net.TCPConn).SetLinger(0)
			}
			conn.Close()
		}
	}()
	return ln.Addr().String(), accepts
}

// hangUpAddr is hangUpServer's address alone.
func hangUpAddr(t *testing.T, reset bool) string {
	t.Helper()
	addr, _ := hangUpServer(t, reset)
	return addr
}

func TestCauseOf(t *testing.T) {
	t.Parallel()
	tlsServer := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(tlsServer.Close)
	mtlsServer := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	mtlsServer.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert}
	mtlsServer.StartTLS()
	t.Cleanup(mtlsServer.Close)
	plainServer := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(plainServer.Close)
	stallServer := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	t.Cleanup(stallServer.Close)

	tests := []struct {
		name string
		err  func(t *testing.T) error
		want httpclient.Cause
	}{
		{"nil", func(*testing.T) error { return nil }, httpclient.CauseUnknown},
		{"plain", func(*testing.T) error { return errors.New("decode failed") }, httpclient.CauseUnknown},
		{"status_answer", func(*testing.T) error { return &httpclient.StatusError{Code: 503} }, httpclient.CauseUnknown},
		{"caller_canceled", func(*testing.T) error { return fmt.Errorf("get: %w", context.Canceled) }, httpclient.CauseUnknown},
		{"bare_eof", func(*testing.T) error { return io.EOF }, httpclient.CauseUnknown},
		{"dns_not_found_wrapped_twice", func(*testing.T) error {
			return fmt.Errorf("feed: %w", fmt.Errorf("lookup: %w", &net.DNSError{Err: "no such host", Name: "feed.example", IsNotFound: true}))
		}, httpclient.CauseDNS},
		{"dns_timeout", func(*testing.T) error {
			return &net.DNSError{Err: "i/o timeout", Name: "feed.example", IsTimeout: true}
		}, httpclient.CauseDNS},
		{"refused", func(t *testing.T) error { return get(t, &http.Client{}, "http://"+closedPort(t)+"/") }, httpclient.CauseRefused},
		{"reset", func(t *testing.T) error { return get(t, &http.Client{}, "http://"+hangUpAddr(t, true)+"/") }, httpclient.CauseReset},
		{"server_closed", func(t *testing.T) error { return get(t, &http.Client{}, "http://"+hangUpAddr(t, false)+"/") }, httpclient.CauseReset},
		{"server_closed_reduced", func(t *testing.T) error {
			return httpclient.LogSafeError(get(t, &http.Client{}, "http://"+hangUpAddr(t, false)+"/"))
		}, httpclient.CauseReset},
		{"broken_pipe", func(*testing.T) error {
			return &net.OpError{Op: "write", Net: "tcp", Err: &net.OpError{Op: "write", Err: syscall.EPIPE}}
		}, httpclient.CauseReset},
		{"unexpected_eof", func(*testing.T) error { return fmt.Errorf("body: %w", io.ErrUnexpectedEOF) }, httpclient.CauseReset},
		{"x509_unknown_authority", func(t *testing.T) error { return get(t, &http.Client{}, tlsServer.URL) }, httpclient.CauseTLS},
		{"x509_unknown_authority_bare", func(*testing.T) error { return x509.UnknownAuthorityError{} }, httpclient.CauseTLS},
		{"verification_other", func(*testing.T) error {
			return &tls.CertificateVerificationError{Err: x509.SystemRootsError{}}
		}, httpclient.CauseTLS},
		{"x509_hostname", func(*testing.T) error {
			return x509.HostnameError{Certificate: &x509.Certificate{}, Host: "other.example"}
		}, httpclient.CauseTLS},
		{"x509_invalid", func(*testing.T) error { return x509.CertificateInvalidError{Reason: x509.Expired} }, httpclient.CauseTLS},
		{"remote_alert", func(t *testing.T) error { return get(t, mtlsServer.Client(), mtlsServer.URL) }, httpclient.CauseTLS},
		{"plain_http_answer", func(t *testing.T) error {
			return get(t, &http.Client{}, "https"+plainServer.URL[len("http"):])
		}, httpclient.CauseTLS},
		{"record_header", func(*testing.T) error {
			return tls.RecordHeaderError{Msg: "first record does not look like a TLS handshake"}
		}, httpclient.CauseTLS},
		{"attempt_timeout", func(*testing.T) error { return httpclient.AttemptTimeout(context.DeadlineExceeded) }, httpclient.CauseTimeout},
		{"caller_deadline", func(*testing.T) error { return fmt.Errorf("get: %w", context.DeadlineExceeded) }, httpclient.CauseTimeout},
		{"client_timeout", func(t *testing.T) error {
			return get(t, &http.Client{Timeout: 20 * time.Millisecond}, stallServer.URL)
		}, httpclient.CauseTimeout},
		{"net_timeout", func(*testing.T) error {
			return &net.OpError{Op: "read", Net: "tcp", Err: errTimeout{}}
		}, httpclient.CauseTimeout},
		{"too_large", func(*testing.T) error {
			return fmt.Errorf("feed: %w", httpclient.NewResponseTooLargeError(1<<20))
		}, httpclient.CauseTooLarge},
		{"max_bytes", func(*testing.T) error { return &http.MaxBytesError{Limit: 1 << 20} }, httpclient.CauseTooLarge},
		{"through_permanent", func(*testing.T) error {
			return httpclient.Permanent(&net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED})
		}, httpclient.CauseRefused},
		{"through_mark", func(*testing.T) error { return httpclient.MarkTransient(&net.DNSError{IsNotFound: true}) }, httpclient.CauseDNS},
		{"wrapped_timeout_under_url_error", func(t *testing.T) error {
			return get(t, &http.Client{Transport: wrappingTimeoutRT{}}, "http://feed.example/")
		}, httpclient.CauseTimeout},
		{"timeout_method_alone_under_url_error", func(t *testing.T) error {
			return get(t, &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return nil, timeoutOnly{}
			})}, "http://feed.example/")
		}, httpclient.CauseTimeout},
		{"timeout_in_a_later_join_branch", func(*testing.T) error {
			return errors.Join(&net.OpError{Op: "read", Net: "tcp", Err: errors.New("no timeout")}, errTimeout{})
		}, httpclient.CauseTimeout},
		{"timeout_under_a_proxy_failure", func(t *testing.T) error {
			pce, ok := httpclient.ProxyConnectErrorOf(&net.OpError{Op: "proxyconnect", Net: "tcp", Err: fmt.Errorf("dial: %w", errTimeout{})})
			if !ok {
				t.Fatal("ProxyConnectErrorOf found no proxy failure")
			}
			return pce
		}, httpclient.CauseTimeout},
		{"timeout_behind_a_foreign_as", func(*testing.T) error { return asOnly{cause: errTimeout{}} }, httpclient.CauseTimeout},
		{"timeout_method_alone_behind_a_foreign_as_is_not_asked", func(*testing.T) error { return asOnly{cause: timeoutOnly{}} }, httpclient.CauseUnknown},
		{"timeout_method_alone", func(*testing.T) error { return fmt.Errorf("hop: %w", timeoutOnly{}) }, httpclient.CauseTimeout},
		{"net_error_that_says_no_despite_its_as", func(*testing.T) error { return falseNetTimeoutAs{} }, httpclient.CauseUnknown},
		{"timeout_after_a_net_error_that_says_no", func(*testing.T) error {
			return errors.Join(falseNetTimeoutAs{}, errTimeout{})
		}, httpclient.CauseTimeout},
		{"timeout_behind_the_as_of_a_wrapper_that_says_no", func(*testing.T) error { return falseTimeoutAs{} }, httpclient.CauseTimeout},
		{"timeout_behind_an_as_for_net_error_alone", func(*testing.T) error { return netErrorAs{} }, httpclient.CauseTimeout},
		{"mark_over_an_ordinary_error", func(*testing.T) error {
			return httpclient.AttemptTimeout(errors.New("short read after the bound"))
		}, httpclient.CauseTimeout},
		{"mark_over_a_dns_timeout", func(*testing.T) error {
			return httpclient.AttemptTimeout(&net.DNSError{Err: "i/o timeout", Name: "feed.example", IsTimeout: true})
		}, httpclient.CauseDNS},
		{"mark_over_a_cut_body", func(*testing.T) error { return httpclient.AttemptTimeout(io.ErrUnexpectedEOF) }, httpclient.CauseReset},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.err(t)
			if got := httpclient.CauseOf(err); got != tc.want {
				t.Errorf("CauseOf(%v) = %v, want %v", err, got, tc.want)
			}
		})
	}
}

// errTimeout is a net.Error reporting a timeout that carries no context
// sentinel.
type errTimeout struct{}

func (errTimeout) Error() string   { return "i/o timeout" }
func (errTimeout) Timeout() bool   { return true }
func (errTimeout) Temporary() bool { return true }

// wrappingTimeoutRT is a RoundTripper that wraps a timeout with %w, which
// net/http's *url.Error then holds: its own Timeout reads only that wrapper.
type wrappingTimeoutRT struct{}

func (wrappingTimeoutRT) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, fmt.Errorf("upstream hop: %w", errTimeout{})
}

// timeoutOnly reports a timeout by a Timeout method alone, which is all
// (*url.Error).Timeout asks of the error it holds.
type timeoutOnly struct{}

func (timeoutOnly) Error() string { return "stalled" }
func (timeoutOnly) Timeout() bool { return true }

// netErrorAs hands out a timeout through As for a *net.Error target alone.
type netErrorAs struct{}

func (netErrorAs) Error() string { return "behind as" }
func (netErrorAs) As(target any) bool {
	p, ok := target.(*net.Error)
	if ok {
		*p = errTimeout{}
	}
	return ok
}

// falseTimeoutAs says it did not time out, yet hands out a timeout through As.
type falseTimeoutAs struct{ netErrorAs }

func (falseTimeoutAs) Timeout() bool { return false }

// falseNetTimeoutAs is falseTimeoutAs as a net.Error, whose own Timeout is
// its verdict, as errors.As took it.
type falseNetTimeoutAs struct{ falseTimeoutAs }

func (falseNetTimeoutAs) Temporary() bool { return false }

// countingNo says it did not time out and counts how often it is asked.
type countingNo struct{ asked *int }

func (countingNo) Error() string   { return "no" }
func (c countingNo) Timeout() bool { *c.asked++; return false }

// countingAs is no net.Error and says no, and counts the As probes for a
// net.Error it gets.
type countingAs struct{ probes *int }

func (countingAs) Error() string { return "no" }
func (c countingAs) As(target any) bool {
	if _, ok := target.(*net.Error); ok {
		*c.probes++
	}
	return false
}

// The read asks each node once: the wrappers that forward Timeout to their
// cause, the standard ones and this package's, are skipped, since the read
// visits that cause itself, a *ProxyConnectError that ProxyConnectErrorOf
// built answers from its record without asking its cause again, and a node
// that is no net.Error gets one As probe.
func TestTimeoutAsksEachNodeOnce(t *testing.T) {
	t.Parallel()
	asked := 0
	leaf := &fs.PathError{Op: "read", Path: "body", Err: countingNo{&asked}}
	op := &net.OpError{Op: "read", Net: "tcp", Err: &os.SyscallError{Syscall: "read", Err: leaf}}
	pce, ok := httpclient.ProxyConnectErrorOf(&net.OpError{Op: "proxyconnect", Net: "tcp", Err: op})
	if !ok {
		t.Fatal("ProxyConnectErrorOf found no proxy failure")
	}
	if asked != 1 {
		t.Errorf("ProxyConnectErrorOf asked the leaf %d times, want 1", asked)
	}
	asked = 0
	err := httpclient.Permanent(httpclient.MarkTransient(&url.Error{Op: "Get", URL: "http://feed.example/", Err: pce}))
	if got := httpclient.CauseOf(err); got != httpclient.CauseUnknown || asked != 0 {
		t.Errorf("CauseOf = %v with the leaf asked %d times, want unknown after 0", got, asked)
	}
	probes := 0
	var probed error = countingAs{&probes}
	if got := httpclient.CauseOf(probed); got != httpclient.CauseUnknown || probes != 1 {
		t.Errorf("CauseOf = %v after %d net.Error probes, want unknown after 1", got, probes)
	}
}

// asOnly reaches its cause through As alone, with no Unwrap.
type asOnly struct{ cause error }

func (asOnly) Error() string        { return "as only" }
func (e asOnly) As(target any) bool { return errors.As(e.cause, target) }

// A timeout a RoundTripper wraps with %w is transient, so Do retries it rather
// than return it after one attempt as an unknown failure.
func TestDoRetriesAWrappedTimeout(t *testing.T) {
	t.Parallel()
	client := &http.Client{Transport: wrappingTimeoutRT{}}
	if err := get(t, client, "http://feed.example/"); !httpclient.IsTransient(err) {
		t.Errorf("IsTransient(%v) = false, want true", httpclient.LogSafeError(err))
	}
	calls := 0
	_, err := httpclient.Do(t.Context(), func(ctx context.Context) (struct{}, error) {
		calls++
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://feed.example/", http.NoBody)
		if err != nil {
			return struct{}{}, err
		}
		resp, err := client.Do(req)
		if resp != nil {
			resp.Body.Close()
		}
		return struct{}{}, err
	}, httpclient.WithMaxAttempts(2), httpclient.WithBaseDelay(time.Microsecond),
		httpclient.WithLogger(slog.New(slog.DiscardHandler)))
	if err == nil || calls != 2 {
		t.Errorf("Do = %v after %d calls, want the timeout after 2", err, calls)
	}
}

func TestCauseString(t *testing.T) {
	t.Parallel()
	want := map[httpclient.Cause]string{
		httpclient.CauseUnknown:  "unknown",
		httpclient.CauseDNS:      "dns",
		httpclient.CauseRefused:  "refused",
		httpclient.CauseReset:    "reset",
		httpclient.CauseTimeout:  "timeout",
		httpclient.CauseTLS:      "tls",
		httpclient.CauseTooLarge: "too_large",
		httpclient.Cause(200):    "Cause(200)",
	}
	for c, name := range want {
		if got := c.String(); got != name {
			t.Errorf("Cause(%d).String() = %q, want %q", uint8(c), got, name)
		}
	}
}

// TestServerClosedKeepsEOF pins the hang-up's reduced form: it names the
// hang-up, renders no URL and still matches io.EOF.
func TestServerClosedKeepsEOF(t *testing.T) {
	t.Parallel()
	addr := hangUpAddr(t, false)
	err := httpclient.LogSafeError(get(t, &http.Client{}, "http://user:pw@"+addr+"/?token=secret"))
	if !errors.Is(err, io.EOF) {
		t.Errorf("errors.Is(%v, io.EOF) = false, want true", err)
	}
	if msg := err.Error(); msg != "server closed the connection before responding: EOF" {
		t.Errorf("LogSafeError(hang-up) = %q, want the named hang-up and no URL", msg)
	}
}

func TestCauseText(t *testing.T) {
	t.Parallel()
	names := []string{"unknown", "dns", "refused", "reset", "timeout", "tls", "too_large"}
	for i, name := range names {
		c := httpclient.Cause(i)
		text, err := c.MarshalText()
		if err != nil || string(text) != name {
			t.Errorf("Cause(%d).MarshalText() = %q, %v, want %q", i, text, err, name)
		}
		var back httpclient.Cause
		if err := back.UnmarshalText([]byte(name)); err != nil || back != c {
			t.Errorf("UnmarshalText(%q) = %d, %v, want %d", name, uint8(back), err, i)
		}
	}
	if text, err := httpclient.Cause(len(names)).MarshalText(); err == nil {
		t.Errorf("Cause(%d).MarshalText() = %q, nil, want an error", len(names), text)
	}
	for _, bad := range []string{"", "Reset", "Cause(3)", "3"} {
		back := httpclient.CauseTLS
		if err := back.UnmarshalText([]byte(bad)); err == nil || back != httpclient.CauseTLS {
			t.Errorf("UnmarshalText(%q) = %d, %v, want an error and the value untouched", bad, uint8(back), err)
		}
	}
	var buf strings.Builder
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("probe", "cause", httpclient.CauseRefused)
	if !strings.Contains(buf.String(), `"cause":"refused"`) {
		t.Errorf("JSON log line %s, want \"cause\":\"refused\"", buf.String())
	}
}

// TestIsTransientFollowsCause pins IsTransient to CauseOf for an error no mark
// or Transient implementation decides: DNS, refused, reset and timeout causes
// are retried, the rest are not.
func TestIsTransientFollowsCause(t *testing.T) {
	t.Parallel()
	errs := []error{
		&net.DNSError{IsNotFound: true},
		&net.OpError{Op: "dial", Err: syscall.ECONNREFUSED},
		&net.OpError{Op: "read", Err: syscall.ECONNRESET},
		io.ErrUnexpectedEOF,
		&net.OpError{Op: "read", Err: errTimeout{}},
		x509.UnknownAuthorityError{},
		httpclient.NewResponseTooLargeError(1),
		&http.MaxBytesError{Limit: 1},
		errors.New("plain"),
	}
	for _, err := range errs {
		c := httpclient.CauseOf(err)
		want := c == httpclient.CauseDNS || c == httpclient.CauseRefused || c == httpclient.CauseReset || c == httpclient.CauseTimeout
		if got := httpclient.IsTransient(err); got != want {
			t.Errorf("IsTransient(%v) = %v with cause %v, want %v", err, got, c, want)
		}
	}
}
