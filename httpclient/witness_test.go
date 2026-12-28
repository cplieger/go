package httpclient_test

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/cplieger/go/httpclient/v2"
)

// post sends one POST with a body that can be sent again.
func post(ctx context.Context, t *testing.T, rt http.RoundTripper, target string) error {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader("x"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Idempotency-Key", "k")
	resp, err := rt.RoundTrip(req) //nolint:bodyclose // DrainClose below closes it
	if err == nil {
		httpclient.DrainClose(resp.Body)
	}
	return err
}

// deadAddress is the address of a listener that is closed.
func deadAddress(t *testing.T) string {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return "http://" + ln.Addr().String()
}

// hangUp is a server that reads a request and closes the connection.
func hangUp(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestUnsent(t *testing.T) {
	t.Parallel()
	untrusted := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(untrusted.Close)
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	quick := httpclient.TransportConfig{BaseDelay: time.Nanosecond}
	for name, wrap := range map[string]func(http.RoundTripper) http.RoundTripper{
		"WitnessSend": httpclient.WitnessSend,
		"WitnessSend over StallTimeout": func(next http.RoundTripper) http.RoundTripper {
			return httpclient.WitnessSend(httpclient.StallTimeout(next, time.Minute))
		},
		"the retries": func(next http.RoundTripper) http.RoundTripper { return httpclient.NewRetryRoundTripper(next, quick) },
		"the retries over both": func(next http.RoundTripper) http.RoundTripper {
			return httpclient.NewRetryRoundTripper(httpclient.WitnessSend(next), quick)
		},
	} {
		for what, c := range map[string]struct {
			ctx    context.Context
			next   http.RoundTripper
			target string
			want   bool
		}{
			"nobody listens":           {target: deadAddress(t), want: true},
			"a certificate is refused": {target: untrusted.URL, want: true},
			"the server hangs up":      {target: hangUp(t), want: false},
			"another transport": {next: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return nil, errors.New("no trace")
			}), target: "http://app.example", want: false},
			"the context had ended":      {ctx: ended, target: deadAddress(t), want: true},
			"a transport that hides one": {next: roundTripFunc(httpclient.Transport().RoundTrip), target: deadAddress(t), want: false},
			"a witness below one":        {next: roundTripFunc(httpclient.WitnessSend(httpclient.Transport()).RoundTrip), target: deadAddress(t), want: true},
		} {
			ctx, next := c.ctx, c.next
			if ctx == nil {
				ctx = t.Context()
			}
			if next == nil {
				next = httpclient.Transport()
			}
			err := post(ctx, t, wrap(next), c.target)
			if got := httpclient.Unsent(err); err == nil || got != c.want {
				t.Errorf("%s, %s: Unsent(%v) = %v, want %v", name, what, err, got, c.want)
			}
			if err != nil && httpclient.Unsent(&url.Error{Op: "Post", URL: "x", Err: err}) != c.want {
				t.Errorf("%s, %s: http.Client's wrapper hides the answer", name, what)
			}
		}
	}
	if httpclient.Unsent(nil) || httpclient.Unsent(errors.New("mine")) {
		t.Error("Unsent = true for an error nobody watched")
	}
}

// The mark changes neither the text nor the cause of what it marks.
func TestUnsent_keepsTheError(t *testing.T) {
	t.Parallel()
	target := deadAddress(t)
	plain := post(t.Context(), t, httpclient.Transport(), target)
	marked := post(t.Context(), t, httpclient.WitnessSend(httpclient.Transport()), target)
	if plain.Error() != marked.Error() || httpclient.CauseOf(marked) != httpclient.CauseRefused || !httpclient.IsTransient(marked) {
		t.Errorf("%v became %v, cause %v, transient %v", plain, marked, httpclient.CauseOf(marked), httpclient.IsTransient(marked))
	}
	if !httpclient.Unsent(httpclient.LogSafeError(marked)) {
		t.Error("LogSafeError lost the answer")
	}
}

// Several tries are unsent only when each of them was.
func TestUnsent_overSeveralTries(t *testing.T) {
	t.Parallel()
	dead, reads := deadAddress(t), hangUp(t)
	for name, c := range map[string]struct {
		targets []string
		want    bool
	}{
		"none left":            {targets: []string{dead, dead}, want: true},
		"the first left":       {targets: []string{reads, dead}, want: false},
		"the last left":        {targets: []string{dead, reads}, want: false},
		"the one between left": {targets: []string{dead, reads, dead}, want: false},
	} {
		tries := 0
		next := httpclient.WitnessSend(nil)
		var last httpclient.Attempt
		rt := httpclient.NewRetryRoundTripper(roundTripFunc(func(r *http.Request) (*http.Response, error) {
			u, err := url.Parse(c.targets[tries])
			if err != nil {
				return nil, err
			}
			tries++
			r = r.Clone(r.Context())
			r.URL = u
			return next.RoundTrip(r)
		}), httpclient.TransportConfig{
			BaseDelay: time.Nanosecond, MaxAttempts: len(c.targets),
			Observer: httpclient.Observer{Attempt: func(a httpclient.Attempt) { last = a }},
		})
		err := post(t.Context(), t, rt, "http://app.example")
		if tries != len(c.targets) || httpclient.Unsent(err) != c.want || httpclient.Unsent(last.Err) != c.want {
			t.Errorf("%s: after %d tries Unsent(%v) = %v, want %v", name, tries, err, httpclient.Unsent(err), c.want)
		}
	}
}

// The retries stand on net/http's transport itself, and the second dial is refused.
func TestUnsent_theSecondDialIsRefused(t *testing.T) {
	t.Parallel()
	reads := hangUp(t)
	dials := 0
	var last httpclient.Attempt
	rt := httpclient.NewRetryRoundTripper(httpclient.Transport(httpclient.WithDialContext(func(ctx context.Context, network, addr string) (net.Conn, error) {
		if dials++; dials > 1 {
			return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
		}
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	})), httpclient.TransportConfig{
		BaseDelay: time.Nanosecond, MaxAttempts: 2,
		Observer: httpclient.Observer{Attempt: func(a httpclient.Attempt) { last = a }},
	})
	err := post(t.Context(), t, rt, reads)
	if httpclient.Unsent(last.Err) {
		t.Errorf("the second try's own error is a proof: %v", last.Err)
	}
	if dials != 2 || httpclient.CauseOf(err) != httpclient.CauseRefused || httpclient.Unsent(err) {
		t.Errorf("after %d dials: %v, Unsent %v; want the second refusal and no proof", dials, err, httpclient.Unsent(err))
	}
}

// A protocol the caller gave the transport need not tell a trace what it sends.
func TestUnsent_aProtocolOfTheCallers(t *testing.T) {
	t.Parallel()
	for _, proto := range []string{"own", "h2"} {
		srv := httptest.NewUnstartedServer(http.NotFoundHandler())
		srv.TLS = &tls.Config{NextProtos: []string{proto}, MinVersion: tls.VersionTLS12}
		srv.StartTLS()
		tr, ok := srv.Client().Transport.(*http.Transport)
		if !ok {
			t.Fatal("httptest's client has another transport")
		}
		tr.TLSClientConfig.NextProtos = []string{proto}
		tr.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{proto: func(string, *tls.Conn) http.RoundTripper {
			return roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("sent, and then lost") })
		}}
		if err := post(t.Context(), t, httpclient.WitnessSend(tr), srv.URL); err == nil || !strings.Contains(err.Error(), "then lost") || httpclient.Unsent(err) {
			t.Errorf("%s: %v, Unsent %v; want the protocol's own error and no proof", proto, err, httpclient.Unsent(err))
		}
		srv.Close()
	}
}

// What a request reads its own body from can fail with the error of another call.
func TestUnsent_theBodyCarriesAnothersProof(t *testing.T) {
	t.Parallel()
	neighbour := post(t.Context(), t, httpclient.WitnessSend(nil), deadAddress(t))
	for name, c := range map[string]struct{ http2, answered bool }{
		"HTTP/1.1":                       {},
		"HTTP/2":                         {http2: true},
		"HTTP/1.1, in the answer's body": {answered: true},
		"HTTP/2, in the answer's body":   {http2: true, answered: true},
	} {
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if c.answered {
				w.Header().Set("Content-Length", "100")
				_ = http.NewResponseController(w).EnableFullDuplex()
				_, _ = io.WriteString(w, "half")
				_ = http.NewResponseController(w).Flush()
			}
			_, _ = io.Copy(io.Discard, r.Body)
		}))
		srv.EnableHTTP2 = c.http2
		srv.StartTLS()
		own := srv.Client().Transport
		once := httpclient.TransportConfig{MaxAttempts: -1}
		for how, rt := range map[string]http.RoundTripper{
			"WitnessSend":                   httpclient.WitnessSend(own),
			"the retries":                   httpclient.NewRetryRoundTripper(own, once),
			"WitnessSend over the caller's": httpclient.WitnessSend(roundTripFunc(own.RoundTrip)),
			"the retries over the caller's": httpclient.NewRetryRoundTripper(roundTripFunc(own.RoundTrip), once),
			"the caller's over WitnessSend": httpclient.WitnessSend(roundTripFunc(httpclient.WitnessSend(own).RoundTrip)),
		} {
			body, writer := io.Pipe()
			// A context that cannot end.
			req, err := http.NewRequestWithContext(context.WithoutCancel(t.Context()), http.MethodPost, srv.URL, body)
			if err != nil {
				t.Fatal(err)
			}
			answered := make(chan struct{})
			go func() {
				_, _ = io.WriteString(writer, "the first part")
				if c.answered {
					<-answered
				}
				_ = writer.CloseWithError(neighbour)
			}()
			resp, err := rt.RoundTrip(req)
			close(answered)
			if err == nil {
				_, err = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}
			if err == nil || httpclient.Unsent(err) {
				t.Errorf("%s over %s: %v, Unsent %v; the server had the request", how, name, err, httpclient.Unsent(err))
			}
		}
		srv.Close()
	}
}

// Do's own rules look at the top of an error, past the mark.
func TestUnsent_underDo(t *testing.T) {
	t.Parallel()
	hangs := httpclient.Transport(httpclient.WithDialContext(func(ctx context.Context, _, _ string) (net.Conn, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}))
	proxy := deadAddress(t)
	tunnel := httpclient.Transport(httpclient.WithProxy(func(*http.Request) (*url.URL, error) { return url.Parse(proxy) }))
	proxyDown := func(err error) bool {
		_, ok := httpclient.ProxyConnectErrorOf(err)
		return ok
	}
	for name, c := range map[string]struct {
		rt    http.RoundTripper
		check func(error) bool
		limit time.Duration
	}{
		"a connection that hangs": {hangs, httpclient.IsAttemptTimeout, 20 * time.Millisecond},
		"a proxy that is down":    {tunnel, proxyDown, time.Minute},
	} {
		for how, rt := range map[string]http.RoundTripper{"plain": c.rt, "watched": httpclient.WitnessSend(c.rt)} {
			tries := 0
			client := &http.Client{Transport: rt}
			_, err := httpclient.Do(t.Context(), func(ctx context.Context) (struct{}, error) {
				tries++
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://app.example", strings.NewReader("x"))
				if err != nil {
					return struct{}{}, err
				}
				resp, err := client.Do(req)
				if err == nil {
					resp.Body.Close()
				}
				return struct{}{}, err
			}, httpclient.WithAttemptTimeout(c.limit), httpclient.WithBaseDelay(time.Nanosecond), httpclient.WithMaxAttempts(2))
			if tries != 2 || !c.check(err) || httpclient.Unsent(err) != (how == "watched") {
				t.Errorf("%s, %s: %d tries, %v, Unsent %v; want 2 tries and the same error as without the mark", name, how, tries, err, httpclient.Unsent(err))
			}
		}
	}
}

// A dial that goes through another client fails with that client's *url.Error, which
// then stands under the mark and not over it.
func TestUnsent_overAnotherClientsError(t *testing.T) {
	t.Parallel()
	refused := &net.OpError{Op: "proxyconnect", Net: "tcp", Err: syscall.ECONNREFUSED}
	rt := httpclient.WitnessSend(httpclient.Transport(httpclient.WithDialContext(func(context.Context, string, string) (net.Conn, error) {
		return nil, &url.Error{Op: "Get", URL: "https://relay.example", Err: refused}
	})))
	_, err := httpclient.Do(t.Context(), func(ctx context.Context) (struct{}, error) {
		return struct{}{}, post(ctx, t, rt, "http://app.example")
	}, httpclient.WithMaxAttempts(1))
	if _, ok := httpclient.ProxyConnectErrorOf(err); !ok || !httpclient.Unsent(err) {
		t.Errorf("%v, a proxy's refusal %v, Unsent %v; want both", err, ok, httpclient.Unsent(err))
	}
}

// A round tripper of the caller's that sends by itself is unsent when all it sent is.
func TestUnsent_theCallerSendsTwice(t *testing.T) {
	t.Parallel()
	dead, reads := deadAddress(t), hangUp(t)
	for name, c := range map[string]struct {
		targets []string
		want    bool
	}{
		"neither left":   {targets: []string{dead, dead}, want: true},
		"the first left": {targets: []string{reads, dead}, want: false},
		"the last left":  {targets: []string{dead, reads}, want: false},
	} {
		watched := httpclient.WitnessSend(nil)
		twice := roundTripFunc(func(r *http.Request) (resp *http.Response, err error) {
			for _, target := range c.targets {
				u, parseErr := url.Parse(target)
				if parseErr != nil {
					return nil, parseErr
				}
				again := r.Clone(r.Context())
				again.URL = u
				if resp, err = watched.RoundTrip(again); err == nil {
					break
				}
			}
			return resp, err
		})
		for how, rt := range map[string]http.RoundTripper{
			"WitnessSend": httpclient.WitnessSend(twice),
			"the retries": httpclient.NewRetryRoundTripper(twice, httpclient.TransportConfig{MaxAttempts: -1}),
		} {
			if err := post(t.Context(), t, rt, "http://app.example"); err == nil || httpclient.Unsent(err) != c.want {
				t.Errorf("%s, %s: Unsent(%v) = %v, want %v", how, name, err, httpclient.Unsent(err), c.want)
			}
		}
	}
}

// A hook that hands back the first try's error does not hide that the second left.
func TestUnsent_fromAHook(t *testing.T) {
	t.Parallel()
	targets := []string{deadAddress(t), hangUp(t)}
	next := httpclient.WitnessSend(httpclient.Transport())
	tries := 0
	var first error
	err := post(t.Context(), t, httpclient.NewRetryRoundTripper(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		u, err := url.Parse(targets[tries])
		if err != nil {
			return nil, err
		}
		tries++
		r = r.Clone(r.Context())
		r.URL = u
		return next.RoundTrip(r)
	}), httpclient.TransportConfig{
		BaseDelay: time.Nanosecond,
		OnRetry: func(_ int, _ *http.Request, _ *http.Response, err error) {
			if first == nil {
				first = err
			}
		},
		PrepareRetry: func(*http.Request) error {
			if tries == 2 {
				return first
			}
			return nil
		},
	}), "http://app.example")
	if !httpclient.Unsent(first) || tries != 2 || err == nil || httpclient.Unsent(err) {
		t.Errorf("after %d tries, the first unsent (%v), the hook's error = %v, Unsent %v; want no proof", tries, httpclient.Unsent(first), err, httpclient.Unsent(err))
	}
}

// net/http ends a call with the cause its context was given, and an errgroup gives the
// error of the call beside it. That error says nothing about this call.
func TestCallEndedByItsNeighbour(t *testing.T) {
	t.Parallel()
	neighbour := httpclient.Permanent(post(t.Context(), t, httpclient.WitnessSend(httpclient.Transport()), deadAddress(t)))
	if !httpclient.Unsent(neighbour) {
		t.Fatalf("the neighbour's %v is no proof", neighbour)
	}
	for name, half := range map[string]bool{"before the answer": false, "in the middle of it": true} {
		answered := make(chan struct{}, 1)
		tell := func(rt http.RoundTripper) http.RoundTripper {
			return roundTripFunc(func(r *http.Request) (*http.Response, error) {
				resp, err := rt.RoundTrip(r)
				if err == nil {
					answered <- struct{}{}
				}
				return resp, err
			})
		}
		for how, call := range map[string]func(ctx context.Context, target string) error{
			"WitnessSend": func(ctx context.Context, target string) error {
				return readAll(ctx, t, tell(httpclient.WitnessSend(nil)), target)
			},
			"WitnessSend over the caller's": func(ctx context.Context, target string) error {
				return readAll(ctx, t, tell(httpclient.WitnessSend(roundTripFunc(httpclient.Transport().RoundTrip))), target)
			},
			"StallTimeout": func(ctx context.Context, target string) error {
				err := readAll(ctx, t, tell(httpclient.StallTimeout(nil, time.Minute)), target)
				if !half {
					return ctx.Err() // it leaves the round trip's own error alone
				}
				return err
			},
			"the retries": func(ctx context.Context, target string) error {
				return readAll(ctx, t, tell(httpclient.NewRetryRoundTripper(nil, httpclient.TransportConfig{})), target)
			},
			"GetBytes": func(ctx context.Context, target string) error {
				client := httpclient.New(time.Minute)
				client.Transport = tell(client.Transport)
				_, err := httpclient.GetBytes(ctx, client, target)
				return err
			},
		} {
			ctx, cancel := context.WithCancelCause(t.Context())
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if half {
					w.Header().Set("Content-Length", "100")
					_, _ = io.WriteString(w, "half")
					_ = http.NewResponseController(w).Flush()
					<-answered
				}
				cancel(neighbour)
				<-r.Context().Done()
			}))
			err := call(ctx, srv.URL)
			srv.Close()
			if !errors.Is(err, context.Canceled) || httpclient.Unsent(err) || httpclient.CauseOf(err) == httpclient.CauseRefused {
				t.Errorf("%s, ended %s: %v, Unsent %v, cause %v; want context.Canceled alone", how, name, err, httpclient.Unsent(err), httpclient.CauseOf(err))
			}
		}
	}
}

// readAll makes one GET through rt and reads its body.
func readAll(ctx context.Context, t *testing.T, rt http.RoundTripper, target string) error {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := rt.RoundTrip(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, err = io.Copy(io.Discard, resp.Body)
	return err
}

// http.Client keeps its own word for a server that speaks plain HTTP.
func TestWitnessSend_plainServer(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	client := &http.Client{Transport: httpclient.WitnessSend(httpclient.Transport())}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https"+strings.TrimPrefix(srv.URL, "http"), http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err == nil {
		resp.Body.Close()
	}
	if !errors.Is(err, http.ErrSchemeMismatch) {
		t.Errorf("err = %v, want http.ErrSchemeMismatch", err)
	}
	if !httpclient.Unsent(err) {
		t.Errorf("Unsent(%v) = false, want true: the handshake failed", err)
	}
}

// A redirect's second hop follows a request that was answered.
func TestUnsent_afterARedirect(t *testing.T) {
	t.Parallel()
	dead := deadAddress(t)
	srv := httptest.NewServer(http.RedirectHandler(dead, http.StatusSeeOther))
	defer srv.Close()
	for name, rt := range map[string]http.RoundTripper{
		"WitnessSend": httpclient.WitnessSend(httpclient.Transport()),
		"the retries": httpclient.NewRetryRoundTripper(nil, httpclient.TransportConfig{MaxAttempts: -1}),
	} {
		client := &http.Client{Transport: rt}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL, strings.NewReader("x"))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err == nil {
			resp.Body.Close()
		}
		if httpclient.CauseOf(err) != httpclient.CauseRefused || httpclient.Unsent(err) {
			t.Errorf("%s: %v, Unsent = %v; want the second hop's refusal and no proof", name, err, httpclient.Unsent(err))
		}
	}
}

// A redirect hook can hand in the error of another call, after a server has answered.
func TestUnsent_fromARedirectHook(t *testing.T) {
	t.Parallel()
	neighbour := post(t.Context(), t, httpclient.WitnessSend(nil), deadAddress(t))
	srv := httptest.NewServer(http.RedirectHandler("/next", http.StatusSeeOther))
	defer srv.Close()
	hook := func(*http.Request, []*http.Request) error { return neighbour }
	for name, call := range map[string]func() error{
		"GetBytes": func() error {
			_, err := httpclient.GetBytes(t.Context(), &http.Client{CheckRedirect: hook}, srv.URL)
			return err
		},
		"RedirectPolicy": func() error {
			client := &http.Client{Transport: httpclient.WitnessSend(nil), CheckRedirect: httpclient.RedirectPolicy(httpclient.WithNext(hook), httpclient.WithSameHost(true))}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL, strings.NewReader("x"))
			if err != nil {
				t.Fatal(err)
			}
			resp, err := client.Do(req)
			if err == nil {
				resp.Body.Close()
			}
			return err
		},
	} {
		if err := call(); httpclient.CauseOf(err) != httpclient.CauseRefused || httpclient.Unsent(err) {
			t.Errorf("%s: %v, Unsent %v; want the hook's error and no proof", name, err, httpclient.Unsent(err))
		}
	}
}

// writable is the body of an answer one can write to.
type writable struct {
	io.ReadCloser
	io.Writer
}

func TestWitnessSend_keepsABodyThatWrites(t *testing.T) {
	t.Parallel()
	rt := httpclient.WitnessSend(roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: writable{http.NoBody, io.Discard}}, nil
	}))
	req, err := http.NewRequestWithContext(t.Context(), http.MethodConnect, "http://app.example", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if _, ok := resp.Body.(io.Writer); !ok {
		t.Errorf("the body is a %T now, which nobody can write to", resp.Body)
	}
}

// A call that is cancelled while net/http writes its headers never counts as unsent
// when the server got it.
func TestUnsent_whileCancelled(t *testing.T) {
	t.Parallel()
	for name, http2 := range map[string]bool{"HTTP/1.1": false, "HTTP/2": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var ran sync.Map
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				ran.Store(r.Header.Get("X-Call"), true)
				_, _ = io.Copy(io.Discard, r.Body)
			}))
			srv.EnableHTTP2 = http2
			srv.StartTLS()
			t.Cleanup(srv.Close)
			rt := httpclient.WitnessSend(srv.Client().Transport)
			var unsent []string
			for i := range 1500 {
				ctx, cancel := context.WithCancel(t.Context())
				var once atomic.Bool
				ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) {
					if once.CompareAndSwap(false, true) {
						go cancel()
					}
				}})
				req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL, strings.NewReader("x"))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("X-Call", strconv.Itoa(i))
				resp, err := rt.RoundTrip(req) //nolint:bodyclose // DrainClose below closes it
				if err == nil {
					httpclient.DrainClose(resp.Body)
				}
				if httpclient.Unsent(err) {
					unsent = append(unsent, req.Header.Get("X-Call"))
				}
				cancel()
			}
			srv.Close() // waits for the handlers
			for _, call := range unsent {
				if _, ok := ran.Load(call); ok {
					t.Errorf("call %s ran, and its error says that it never left", call)
				}
			}
		})
	}
}
