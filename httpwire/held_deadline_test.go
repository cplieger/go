package httpwire_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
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
	serve := func(t *testing.T, protocols *http.Protocols) *pipes {
		c := newCase(t)
		c.binds["events.wait"] = httpwire.Bind("events.wait", func(context.Context, httpwire.Call[noP, noQ, noB, noH]) (httpwire.Status[nudge], error) {
			time.Sleep(wait)
			return httpwire.Answer(http.StatusOK, nudge{At: 7}), nil
		})
		c.opts["hold"] = httpwire.WithHold(func(*http.Request) (func(), *httpwire.Error) { return func() {}, nil })
		l := &pipes{conns: make(chan net.Conn), closed: make(chan struct{})}
		srv := &http.Server{Handler: c.mustBuild(t), WriteTimeout: limit, ReadHeaderTimeout: limit, Protocols: protocols}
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
	t.Run("nobody reads the answer", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			conn, _ := serve(t, nil).dial(t.Context(), "", "")
			defer func() { _ = conn.Close() }()
			if _, err := io.WriteString(conn, "GET /api/events/wait HTTP/1.1\r\nHost: example.com\r\nCookie: sid=s1\r\n\r\n"); err != nil {
				t.Fatal(err)
			}
			time.Sleep(wait + limit + time.Second)
			if got, err := io.ReadAll(conn); err != nil || len(got) != 0 {
				t.Errorf("after the answer's time the connection still gave %q, %v", got, err)
			}
		})
	})
}
