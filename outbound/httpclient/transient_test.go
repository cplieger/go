package httpclient

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func quiet() Option { return WithLogger(slog.New(slog.DiscardHandler)) }

// says is an app's own error with a verdict and a wait.
type says struct {
	transient bool
	wait      time.Duration
}

func (says) Error() string                   { return operand }
func (s says) IsTransient() bool             { return s.transient }
func (s says) RetryAfterHint() time.Duration { return s.wait }

// refusesTry wraps an error with a verdict that says no.
type refusesTry struct{ err error }

func (refusesTry) Error() string     { return operand }
func (r refusesTry) Unwrap() error   { return r.err }
func (refusesTry) IsTransient() bool { return false }

// ioTimeout is what net gives for every time limit: it matches the context's
// deadline and is not it.
type ioTimeout struct{}

func (ioTimeout) Error() string        { return "i/o timeout" }
func (ioTimeout) Timeout() bool        { return true }
func (ioTimeout) Temporary() bool      { return true }
func (ioTimeout) Is(target error) bool { return target == context.DeadlineExceeded }

func refusedDial() error {
	return &net.OpError{Op: "proxyconnect", Net: "tcp", Err: &os.SyscallError{Syscall: "connect", Err: syscall.ECONNREFUSED}}
}

// forms are the ways one error reaches the package: as it is, wrapped by an app,
// from an http.Client, and through LogSafeError.
func forms(err error) map[string]error {
	return map[string]error{
		"as it is": err, "wrapped": fmt.Errorf("fetch: %w", err), "from a client": &url.Error{Op: "Get", URL: "http://feed.example/", Err: err},
		"log safe": LogSafeError(err), "log safe, wrapped": fmt.Errorf("fetch: %w", LogSafeError(err)),
	}
}

func TestIsTransientRules(t *testing.T) {
	t.Parallel()
	reset := &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
	for name, tc := range map[string]struct {
		in   error
		want bool
	}{
		"nil":                                     {nil, false},
		"nothing known":                           {errors.New("boom"), false},
		"a reset":                                 {reset, true},
		"Permanent over a reset":                  {Permanent(reset), false},
		"Permanent under a mark":                  {MarkTransient(Permanent(reset)), false},
		"a mark":                                  {MarkTransient(errors.New("boom")), true},
		"a mark over a verdict that says no":      {MarkTransient(says{}), true},
		"a mark under a verdict that says no":     {refusesTry{MarkTransient(errors.New("boom"))}, false},
		"a verdict that says no over a reset":     {refusesTry{reset}, false},
		"a mark beside a verdict that says no":    {errors.Join(MarkTransient(errors.New("boom")), says{}), false},
		"a verdict that says no beside a mark":    {errors.Join(says{}, AttemptTimeout(reset)), false},
		"a verdict that says yes":                 {says{transient: true}, true},
		"a 503":                                   {NewStatusError(503, 0), true},
		"a 501":                                   {NewStatusError(501, 0), false},
		"a 404":                                   {NewStatusError(404, 0), false},
		"a 404 under a mark":                      {MarkTransient(NewStatusError(404, 0)), false},
		"a 429 under a mark":                      {MarkTransient(NewStatusError(429, 0)), false},
		"a canceled caller":                       {context.Canceled, false},
		"a canceled caller under a mark":          {MarkTransient(context.Canceled), false},
		"a canceled caller under AttemptTimeout":  {AttemptTimeout(context.Canceled), false},
		"the caller's deadline":                   {context.DeadlineExceeded, false},
		"the caller's deadline under a mark":      {MarkTransient(context.DeadlineExceeded), false},
		"the end of one attempt":                  {AttemptTimeout(context.DeadlineExceeded), true},
		"a dial that ended at some deadline":      {&net.OpError{Op: "dial", Net: "tcp", Err: ioTimeout{}}, false},
		"a lookup that ended at some deadline":    {&net.DNSError{UnwrapErr: ioTimeout{}, IsTimeout: true}, false},
		"a socket deadline":                       {&net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}, true},
		"a certificate and a timeout":             {errors.Join(x509.UnknownAuthorityError{}, ioTimeout{}), false},
		"an oversized body and a reset":           {errors.Join(&http.MaxBytesError{Limit: 1}, reset), false},
		"a proxy that was not reached":            {refusedDial(), true},
		"a proxy that failed on its side":         {&ProxyConnectError{reason: ProxyUnavailable}, true},
		"a proxy that wants a login":              {&ProxyConnectError{reason: ProxyAuthRequired}, false},
		"a refusing proxy under a mark":           {MarkTransient(&ProxyConnectError{reason: ProxyRefused}), false},
		"a 401 beside a 503":                      {errors.Join(NewStatusError(503, 0), NewStatusError(401, 0)), false},
		"a 503 beside a 401":                      {errors.Join(NewStatusError(401, 0), NewStatusError(503, 0)), false},
		"a refusing proxy after one not reached":  {errors.Join(refusedDial(), &ProxyConnectError{reason: ProxyRefused}), false},
		"a refusing proxy before one not reached": {errors.Join(&ProxyConnectError{reason: ProxyRefused}, refusedDial()), false},
	} {
		if tc.in == nil {
			if IsTransient(nil) {
				t.Error("IsTransient(nil) = true")
			}
			continue
		}
		for form, err := range forms(tc.in) {
			if got := IsTransient(err); got != tc.want {
				t.Errorf("%s, %s: IsTransient = %v, want %v", name, form, got, tc.want)
			}
		}
	}
}

// A failure inside a retry loop came while the caller still waited, so a dial
// that ran out of time is repeated there, by every door. By the error alone it
// may have been the caller's time.
func TestADialThatRunsOutOfTimeIsRepeated(t *testing.T) {
	t.Parallel()
	addr := blackhole(t)
	base := func(tries *atomic.Int32) http.RoundTripper {
		tr := Transport()
		tr.DialContext = (&net.Dialer{Timeout: 50 * time.Millisecond}).DialContext
		return roundTripperFunc(func(r *http.Request) (*http.Response, error) {
			tries.Add(1)
			return tr.RoundTrip(r)
		})
	}
	for name, call := range map[string]func(client *http.Client) error{
		"GetBytes": func(client *http.Client) error {
			_, err := GetBytes(t.Context(), client, "http://"+addr+"/", WithBaseDelay(time.Millisecond), quiet())
			return err
		},
		"Do": func(client *http.Client) error {
			_, err := Do(t.Context(), func(ctx context.Context) (int, error) {
				req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/", http.NoBody)
				resp, err := client.Do(req)
				if err == nil {
					resp.Body.Close()
				}
				return 0, err
			}, WithBaseDelay(time.Millisecond), quiet())
			return err
		},
		"the transport": func(client *http.Client) error {
			retry := NewRetry(client.Transport, RefuseAllRedirects, TransportConfig{BaseDelay: time.Millisecond})
			resp, err := retry.Get("http://" + addr + "/")
			if err == nil {
				resp.Body.Close()
			}
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var tries atomic.Int32
			err := call(&http.Client{Transport: base(&tries), CheckRedirect: RefuseAllRedirects})
			if tries.Load() != 3 || CauseOf(err) != CauseTimeout {
				t.Errorf("%d tries, cause %s (%v), want 3 and a timeout", tries.Load(), CauseOf(err), err)
			}
		})
	}
}

// blackhole returns an address where a connection is neither taken nor refused.
func blackhole(t *testing.T) string {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })
	if err := errors.Join(syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}), syscall.Listen(fd, 0)); err != nil {
		t.Fatal(err)
	}
	sa, err := syscall.Getsockname(fd)
	if err != nil {
		t.Fatal(err)
	}
	addr := fmt.Sprintf("127.0.0.1:%d", sa.(*syscall.SockaddrInet4).Port)
	for range 8 {
		c, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if err != nil {
			return addr
		}
		t.Cleanup(func() { c.Close() })
	}
	t.Fatal("the queue of the listener did not fill")
	return ""
}

// WithAttemptTimeout repeats a try it ended also when the function wrapped the
// error, as most do.
func TestWithAttemptTimeoutRepeatsAWrappedDeadline(t *testing.T) {
	t.Parallel()
	tries := 0
	_, err := Do(t.Context(), func(ctx context.Context) (int, error) {
		tries++
		<-ctx.Done()
		return 0, fmt.Errorf("asking for the list: %w", ctx.Err())
	}, WithAttemptTimeout(10*time.Millisecond), WithBaseDelay(time.Millisecond), quiet())
	if tries != 3 || !IsAttemptTimeout(err) || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("%d tries, %v, want 3 and an attempt timeout", tries, err)
	}
}

// A 429 is Do's to repeat only with WithRateLimitRetry, and never beside a
// refusal the wait does not change.
func TestDoRateLimitBesideARefusal(t *testing.T) {
	t.Parallel()
	limited := NewStatusError(429, 0)
	for name, tc := range map[string]struct {
		in    error
		opts  []Option
		tries int
	}{
		"no option":               {limited, nil, 1},
		"the option":              {limited, []Option{WithRateLimitRetry(time.Millisecond)}, 3},
		"the option, a Permanent": {Permanent(limited), []Option{WithRateLimitRetry(time.Millisecond)}, 1},
	} {
		tries := 0
		_, _ = Do(t.Context(), func(context.Context) (int, error) { tries++; return 0, tc.in },
			append(tc.opts, WithBaseDelay(time.Millisecond), quiet())...)
		if tries != tc.tries {
			t.Errorf("%s: %d tries, want %d", name, tries, tc.tries)
		}
	}
}

// h2Server serves HTTP/2 over TLS and returns a transport that trusts it.
func h2Server(t *testing.T, h http.HandlerFunc) (*httptest.Server, *http.Transport) {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.EnableHTTP2 = true
	srv.Config.ErrorLog = slog.NewLogLogger(slog.DiscardHandler, 0)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	tr := Transport()
	tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	return srv, tr
}

// muteConn swallows what is written to it once it is mute.
type muteConn struct {
	net.Conn
	mute atomic.Bool
}

func (c *muteConn) Write(b []byte) (int, error) {
	if c.mute.Load() {
		return len(b), nil
	}
	return c.Conn.Write(b)
}

// Over HTTP/2 a broken exchange has other errors than over HTTP/1, with no type
// one can name. They are a reset all the same.
func TestABrokenHTTP2ExchangeIsAReset(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		handler func(srv **httptest.Server) http.HandlerFunc
		silent  bool
	}{
		"stream reset": {handler: func(**httptest.Server) http.HandlerFunc {
			return func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }
		}},
		"connection closed": {handler: func(srv **httptest.Server) http.HandlerFunc {
			return func(http.ResponseWriter, *http.Request) { (*srv).CloseClientConnections() }
		}},
		"server went silent": {silent: true, handler: func(**httptest.Server) http.HandlerFunc {
			return func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }
		}},
		"reset in the body": {handler: func(**httptest.Server) http.HandlerFunc { return halfThen(func() { panic(http.ErrAbortHandler) }) }},
		"closed in the body": {handler: func(srv **httptest.Server) http.HandlerFunc {
			return halfThen(func() { (*srv).CloseClientConnections() })
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var srv *httptest.Server
			srv, tr := h2Server(t, func(w http.ResponseWriter, r *http.Request) { tc.handler(&srv)(w, r) })
			if tc.silent {
				tr.HTTP2 = &http.HTTP2Config{SendPingTimeout: 100 * time.Millisecond, PingTimeout: 100 * time.Millisecond}
				tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
					conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
					if err != nil {
						return nil, err
					}
					c := &muteConn{Conn: conn}
					time.AfterFunc(150*time.Millisecond, func() { c.mute.Store(true) })
					return c, nil
				}
			}
			_, err := GetBytes(t.Context(), &http.Client{Transport: tr}, srv.URL, WithMaxAttempts(2), WithBaseDelay(time.Millisecond), quiet())
			if CauseOf(err) != CauseReset || !IsTransient(err) {
				t.Errorf("GetBytes = %v: cause %s, transient %v, want a reset worth another try", err, CauseOf(err), IsTransient(err))
			}
		})
	}
	goAway := errors.New(`http2: server sent GOAWAY and closed the connection; LastStreamID=1, ErrCode=NO_ERROR, debug="` + operand + `"`)
	if got := LogSafeError(goAway); CauseOf(got) != CauseReset || !IsTransient(got) {
		t.Errorf("GOAWAY = %v: cause %s, want a reset", got, CauseOf(got))
	}
}

func halfThen(end func()) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "half")
		w.(http.Flusher).Flush()
		end()
	}
}

// A body that is cut off after a 200 is a failed read, and the next try can
// bring all of it.
func TestGetBytesRepeatsACutBody(t *testing.T) {
	t.Parallel()
	var tries atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "5")
		if tries.Add(1) == 1 {
			_, _ = io.WriteString(w, "ha")
			return
		}
		_, _ = io.WriteString(w, "whole")
	}))
	t.Cleanup(srv.Close)
	var causes []Cause
	body, err := GetBytes(t.Context(), srv.Client(), srv.URL, WithBaseDelay(time.Millisecond), quiet(),
		WithObserver(Observer{Attempt: func(a Attempt) { causes = append(causes, a.Cause) }}))
	if err != nil || string(body) != "whole" || len(causes) != 2 || causes[0] != CauseReset {
		t.Errorf("GetBytes = %q, %v after causes %v, want the whole body on the second try", body, err, causes)
	}
}

// A server that sends a status and then stalls inside the body does not hold the
// next try up.
func TestAStalledErrorBodyHoldsNobodyUp(t *testing.T) {
	t.Parallel()
	var tries atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tries.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(srv.Close)
	client := NewRetry(Transport(), RefuseAllRedirects, TransportConfig{BaseDelay: time.Millisecond})
	start := time.Now()
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if took := time.Since(start); resp.StatusCode != http.StatusOK || took > 5*time.Second {
		t.Errorf("status %d after %v, want a 200 at once", resp.StatusCode, took)
	}
}

type selfWrap struct{}

func (*selfWrap) Error() string   { return operand }
func (e *selfWrap) Unwrap() error { return e }

// An error that contains itself, or a nil pointer, ends every question about it,
// and is not worth another try.
func TestAnErrorThatMustNotBeLookedInto(t *testing.T) {
	t.Parallel()
	loop := &url.Error{Op: "Get", URL: "http://feed.example/"}
	loop.Err = loop
	var none *net.OpError
	for name, in := range map[string]error{
		"contains itself": &selfWrap{}, "contains itself in Go's own type": loop,
		"beside a reset": errors.Join(syscall.ECONNRESET, &selfWrap{}), "a nil pointer": none,
		"a nil pointer in a client's error": &url.Error{Op: "Get", URL: "http://feed.example/", Err: none},
	} {
		_, atProxy := ProxyConnectErrorOf(in)
		if CauseOf(in) != CauseUnknown || IsTransient(in) || IsPermanent(in) || IsAttemptTimeout(in) || atProxy {
			t.Errorf("%s: read as something", name)
		}
		if got := LogSafeError(in); got.Error() != unknownFailure || IsTransient(got) {
			t.Errorf("%s: LogSafeError = %q", name, got)
		}
		tries := 0
		_, err := Do(t.Context(), func(context.Context) (int, error) { tries++; return 0, in }, quiet(),
			WithRateLimitRetry(0), WithAttemptTimeout(time.Nanosecond), WithObserver(Observer{Attempt: func(Attempt) {}, Outcome: func(Outcome) {}}))
		if tries != 1 || err != in {
			t.Errorf("%s: Do gave %d tries, want one and the error", name, tries)
		}
	}
}

// A given-up body gives its connection back without being read here: net/http
// reads the rest of it on Close.
func TestAnUnreadBodyGivesItsConnectionBack(t *testing.T) {
	t.Parallel()
	var tries, conns atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if tries.Add(1) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		_, _ = w.Write(make([]byte, 32<<10))
	}))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			conns.Add(1)
		}
	}
	srv.Start()
	t.Cleanup(srv.Close)
	if _, err := GetBytes(t.Context(), srv.Client(), srv.URL, WithBaseDelay(20*time.Millisecond), quiet()); err != nil {
		t.Fatal(err)
	}
	if conns.Load() != 1 {
		t.Errorf("%d connections for %d tries, want 1", conns.Load(), tries.Load())
	}
}
