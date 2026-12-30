package httpwire_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/httpwire"
)

// pipes is a listener in memory, so a test's time is the bubble's own.
type pipes struct {
	conns  chan net.Conn
	closed chan struct{}
}

func (p *pipes) Accept() (net.Conn, error) {
	select {
	case c := <-p.conns:
		return c, nil
	case <-p.closed:
		return nil, net.ErrClosed
	}
}

func (p *pipes) Close() error   { close(p.closed); return nil }
func (p *pipes) Addr() net.Addr { return &net.TCPAddr{} }

func (p *pipes) dial(context.Context, string, string) (net.Conn, error) {
	here, there := net.Pipe()
	p.conns <- there
	return here, nil
}

// The server's WriteTimeout runs from the start of a request. A Held row waits
// longer than that and is still answered, and its answer has the time whole
// again, so whoever does not read it loses the connection.
func TestAHeldRowOutlivesTheServersWriteTimeout(t *testing.T) {
	const limit, wait = time.Minute, 5 * time.Minute
	var api *httpwire.API
	var srv *http.Server
	serve := func(t *testing.T, protocols *http.Protocols) *pipes {
		c := newCase(t)
		c.binds["job.get"] = httpwire.Bind("job.get", func(context.Context, httpwire.Call[jobParams, noQ, noB, noH]) (job, error) {
			time.Sleep(wait)
			return job{}, nil
		})
		c.binds["events.wait"] = httpwire.Bind("events.wait", func(ctx context.Context, _ httpwire.Call[noP, noQ, noB, noH]) (httpwire.Status[nudge], error) {
			select {
			case <-ctx.Done():
				return httpwire.Answer(http.StatusNoContent, nudge{}), nil
			case <-time.After(wait):
				return httpwire.Answer(http.StatusOK, nudge{At: 7}), nil
			}
		})
		c.opts["hold"] = httpwire.WithHold(func(*http.Request) (func(), *httpwire.Error) { return func() {}, nil })
		l := &pipes{conns: make(chan net.Conn), closed: make(chan struct{})}
		api = c.mustBuild(t)
		srv = &http.Server{Handler: api, WriteTimeout: limit, ReadHeaderTimeout: limit, Protocols: protocols}
		go func() { _ = srv.Serve(l) }()
		t.Cleanup(func() { _ = srv.Close() })
		return l
	}
	for name, h2 := range map[string]bool{"HTTP/1.1": false, "HTTP/2": true} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				protocols := &http.Protocols{}
				protocols.SetHTTP1(!h2)
				protocols.SetUnencryptedHTTP2(h2)
				l := serve(t, protocols)
				client := &http.Transport{DialContext: l.dial, Protocols: protocols}
				defer client.CloseIdleConnections()
				for range 2 { // the second one finds no limit of the first
					r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://example.com/api/events/wait", http.NoBody)
					if err != nil {
						t.Fatal(err)
					}
					r.Header.Set("Cookie", "sid=s1")
					resp, err := client.RoundTrip(r)
					if err != nil {
						t.Fatalf("a wait of %v under a WriteTimeout of %v: %v", wait, limit, err)
					}
					body, err := io.ReadAll(resp.Body)
					_ = resp.Body.Close()
					if err != nil || resp.StatusCode != http.StatusOK || strings.TrimSpace(string(body)) != `{"at":7}` || resp.ProtoMajor != map[bool]int{false: 1, true: 2}[h2] {
						t.Errorf("answered %s %d %s, %v", resp.Proto, resp.StatusCode, body, err)
					}
				}
			})
		})
	}
	get := func(ctx context.Context, l *pipes, path string) (*http.Response, error) {
		client := &http.Transport{DialContext: l.dial, DisableKeepAlives: true}
		r, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://example.com"+path, http.NoBody)
		if err != nil {
			return nil, err
		}
		r.Header.Set("Cookie", "sid=s1")
		return client.RoundTrip(r)
	}
	t.Run("a row that is not Held is cut", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			if resp, err := get(t.Context(), serve(t, nil), "/api/jobs/one"); err == nil {
				_ = resp.Body.Close()
				t.Errorf("answered %d after %v under a WriteTimeout of %v", resp.StatusCode, wait, limit)
			}
		})
	})
	t.Run("the end of the app ends the wait", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			l, began := serve(t, nil), time.Now()
			var end sync.WaitGroup
			defer end.Wait() // the bubble's time stands still once the test has returned
			end.Go(func() {
				time.Sleep(time.Second)
				_ = api.Shutdown(context.Background())
				_ = srv.Shutdown(context.Background())
			})
			resp, err := get(t.Context(), l, "/api/events/wait")
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if took := time.Since(began); resp.StatusCode != http.StatusNoContent || took != time.Second {
				t.Errorf("answered %d after %v, want the handler's word at once", resp.StatusCode, took)
			}
		})
	})
	for name, tc := range map[string]struct {
		after time.Duration // from the answer until somebody reads it
		whole bool
	}{
		"somebody reads the answer late":     {limit * 3 / 4, true},
		"somebody reads the answer too late": {limit + time.Second, false},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				conn, _ := serve(t, nil).dial(t.Context(), "", "")
				defer func() { _ = conn.Close() }()
				if _, err := io.WriteString(conn, "GET /api/events/wait HTTP/1.1\r\nHost: example.com\r\nCookie: sid=s1\r\nConnection: close\r\n\r\n"); err != nil {
					t.Fatal(err)
				}
				time.Sleep(wait + tc.after)
				if got, err := io.ReadAll(conn); err != nil || strings.Contains(string(got), `{"at":7}`) != tc.whole || !tc.whole && len(got) != 0 {
					t.Errorf("%v after the answer the connection gave %q, %v", tc.after, got, err)
				}
			})
		})
	}
}
