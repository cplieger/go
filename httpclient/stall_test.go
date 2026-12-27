package httpclient_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/httpclient/v2"
)

// pipeAnswer is a round tripper whose answers have a body the test writes. Like
// net/http's transport it ends a read when the request's context ends.
type pipeAnswer struct{ bodies chan *io.PipeWriter }

func (p pipeAnswer) RoundTrip(r *http.Request) (*http.Response, error) {
	pr, pw := io.Pipe()
	context.AfterFunc(r.Context(), func() { pw.CloseWithError(r.Context().Err()) })
	p.bodies <- pw
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: pr, Request: r}, nil
}

func stallGet(t *testing.T, ctx context.Context, rt http.RoundTripper) *http.Response { //nolint:revive // t first, as every helper here
	t.Helper()
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://server.example/", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := rt.RoundTrip(r)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Request != r {
		t.Error("the answer names another request than the caller's")
	}
	return resp
}

// A body may take all day while it comes, and ends once nothing comes for d.
func TestStallTimeoutEndsABodyThatStopsComing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		wire := pipeAnswer{make(chan *io.PipeWriter, 1)}
		resp := stallGet(t, t.Context(), httpclient.StallTimeout(wire, 30*time.Second))
		defer resp.Body.Close()
		pw := <-wire.bodies
		go func() {
			for range 100 {
				time.Sleep(29 * time.Second)
				_, _ = pw.Write([]byte("x"))
			}
		}()
		start := time.Now()
		got, err := io.ReadAll(resp.Body)
		if len(got) != 100 || time.Since(start) != 100*29*time.Second+30*time.Second {
			t.Errorf("read %d bytes in %v, want all 100 and then 30 s of silence", len(got), time.Since(start))
		}
		if !httpclient.IsTransient(err) || httpclient.CauseOf(err) != httpclient.CauseTimeout {
			t.Errorf("a stalled body = %v (transient %v, cause %v), want a transient timeout", err, httpclient.IsTransient(err), httpclient.CauseOf(err))
		}
		if ne, ok := errors.AsType[net.Error](err); !ok || !ne.Timeout() {
			t.Errorf("%v does not report Timeout", err)
		}
	})
}

// A caller that stores each piece slowly is no stall of the server's.
func TestStallTimeoutDoesNotCountTheCallersOwnTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		wire := pipeAnswer{make(chan *io.PipeWriter, 1)}
		resp := stallGet(t, t.Context(), httpclient.StallTimeout(wire, time.Second))
		defer resp.Body.Close()
		pw := <-wire.bodies
		go func() {
			_, _ = pw.Write([]byte("ab"))
			pw.Close()
		}()
		one := make([]byte, 1)
		for range 2 {
			time.Sleep(time.Hour)
			if _, err := io.ReadFull(resp.Body, one); err != nil {
				t.Fatalf("a read after an hour of the caller's own work = %v", err)
			}
		}
		if _, err := resp.Body.Read(one); !errors.Is(err, io.EOF) {
			t.Errorf("the end of the body = %v, want io.EOF", err)
		}
	})
}

// The caller's own end stays the caller's: it is never tried again.
func TestStallTimeoutLeavesTheCallersEndAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		wire := pipeAnswer{make(chan *io.PipeWriter, 1)}
		resp := stallGet(t, ctx, httpclient.StallTimeout(wire, 30*time.Second))
		defer resp.Body.Close()
		<-wire.bodies
		if _, err := io.ReadAll(resp.Body); !errors.Is(err, context.DeadlineExceeded) || httpclient.IsTransient(err) {
			t.Errorf("a read past the caller's deadline = %v, transient %v, want the deadline itself", err, httpclient.IsTransient(err))
		}
	})
}

// Over a real connection the read ends, and GetBytes asks again.
func TestStallTimeoutOverTheWire(t *testing.T) {
	var asked atomic.Int32
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "10")
		if asked.Add(1) == 1 {
			_, _ = io.WriteString(w, "01234")
			_ = http.NewResponseController(w).Flush()
			select {
			case <-r.Context().Done():
			case <-release:
			}
			return
		}
		_, _ = io.WriteString(w, "0123456789")
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	client := &http.Client{Transport: httpclient.StallTimeout(nil, 50*time.Millisecond)}
	got, err := httpclient.GetBytes(t.Context(), client, srv.URL, httpclient.WithBaseDelay(time.Millisecond))
	if err != nil || string(got) != "0123456789" || asked.Load() != 2 {
		t.Errorf("GetBytes = %q, %v after %d requests, want the whole answer from the second", got, err, asked.Load())
	}
}

func TestStallTimeoutOfZeroAddsNothing(t *testing.T) {
	next := httpclient.Transport()
	if got := httpclient.StallTimeout(next, 0); got != http.RoundTripper(next) {
		t.Errorf("StallTimeout(next, 0) = %T, want next itself", got)
	}
}

// An upgraded connection is the caller's to write to, and quiet by nature.
func TestStallTimeoutLeavesAnUpgradeAlone(t *testing.T) {
	type conn struct {
		io.ReadCloser
		io.Writer
	}
	body := conn{io.NopCloser(strings.NewReader("")), io.Discard}
	next := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusSwitchingProtocols, Body: body, Request: r}, nil
	})
	resp := stallGet(t, t.Context(), httpclient.StallTimeout(next, time.Second))
	defer resp.Body.Close()
	if _, ok := resp.Body.(io.ReadWriteCloser); !ok {
		t.Errorf("the body of a 101 is a %T, want the connection", resp.Body)
	}
}
