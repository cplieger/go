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
	for _, http2 := range []bool{false, true} {
		var asked atomic.Int32
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if http2 != (r.ProtoMajor == 2) {
				t.Errorf("the request came over %s, want HTTP/2 %v", r.Proto, http2)
			}
			w.Header().Set("Content-Length", "10")
			if asked.Add(1) == 1 {
				_, _ = io.WriteString(w, "01234")
				_ = http.NewResponseController(w).Flush()
				<-r.Context().Done()
				return
			}
			_, _ = io.WriteString(w, "0123456789")
		}))
		srv.EnableHTTP2 = http2
		srv.StartTLS()
		t.Cleanup(srv.Close)
		// Without the bound the read would wait for this deadline.
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		client := &http.Client{Transport: httpclient.StallTimeout(srv.Client().Transport, 100*time.Millisecond)}
		got, err := httpclient.GetBytes(ctx, client, srv.URL, httpclient.WithBaseDelay(time.Millisecond))
		if err != nil || string(got) != "0123456789" || asked.Load() != 2 {
			t.Errorf("HTTP/2 %v: GetBytes = %q, %v after %d requests, want the whole answer from the second", http2, got, err, asked.Load())
		}
	}
}

// lateBody answers its error only after both ends have passed.
type lateBody struct{ io.Closer }

func (lateBody) Read([]byte) (int, error) {
	time.Sleep(time.Minute)
	return 0, errors.New("gone")
}

// What the caller ended is no stall, also when both came while the read waited,
// and an answer without a body holds nothing of the request.
func TestStallTimeoutKnowsWhoEndedIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
		defer cancel()
		late := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: lateBody{io.NopCloser(nil)}, Request: r}, nil
		})
		resp := stallGet(t, ctx, httpclient.StallTimeout(late, 30*time.Second))
		defer resp.Body.Close()
		if _, err := io.ReadAll(resp.Body); httpclient.IsTransient(err) || err == nil {
			t.Errorf("a read that both ended = %v, want it not called a stall", err)
		}
	})
	for _, body := range []io.ReadCloser{nil, http.NoBody} {
		var sent context.Context
		empty := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			sent = r.Context()
			return &http.Response{StatusCode: http.StatusNoContent, Body: body, Request: r}, nil
		})
		resp := stallGet(t, t.Context(), httpclient.StallTimeout(empty, time.Second)) //nolint:bodyclose // it has none
		if resp.Body != body || sent.Err() == nil {
			t.Errorf("an answer with body %v came with %v, its request over: %v", body, resp.Body, sent.Err())
		}
	}
}

// A caller that reads to the end and forgets to close holds nothing either.
func TestStallTimeoutLetsGoAtTheEnd(t *testing.T) {
	var sent context.Context
	next := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		sent = r.Context()
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("x")), Request: r}, nil
	})
	resp := stallGet(t, t.Context(), httpclient.StallTimeout(next, time.Second)) //nolint:bodyclose // the case
	if got, err := io.ReadAll(resp.Body); string(got) != "x" || err != nil || sent.Err() == nil {
		t.Errorf("read %q, %v, the request over: %v, want x and the request over", got, err, sent.Err())
	}
}

// lastPiece answers the end of the body only after d.
type lastPiece struct{ io.Closer }

func (lastPiece) Read(p []byte) (int, error) {
	time.Sleep(time.Minute)
	return copy(p, "x"), io.EOF
}

// An answer that is whole is no stalled one, however late its end came.
func TestStallTimeoutTakesALateEnd(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		next := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: lastPiece{io.NopCloser(nil)}, Request: r}, nil
		})
		resp := stallGet(t, t.Context(), httpclient.StallTimeout(next, 30*time.Second))
		defer resp.Body.Close()
		if got, err := io.ReadAll(resp.Body); string(got) != "x" || err != nil {
			t.Errorf("a whole answer with a late end = %q, %v, want it taken", got, err)
		}
	})
}

func TestStallTimeoutOfZeroAddsNothing(t *testing.T) {
	next := httpclient.Transport()
	if got := httpclient.StallTimeout(next, 0); got != http.RoundTripper(next) {
		t.Errorf("StallTimeout(next, 0) = %T, want next itself", got)
	}
}

// An upgraded connection is the caller's to write to, and quiet by nature.
func TestStallTimeoutLeavesAnUpgradeAlone(t *testing.T) {
	r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://server.example/", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Upgrade", "websocket")
	next := roundTripFunc(func(got *http.Request) (*http.Response, error) {
		if got != r {
			t.Error("a request that asks for an upgrade is changed")
		}
		return nil, errors.New("not asked for more")
	})
	if _, err := httpclient.StallTimeout(next, time.Second).RoundTrip(r); err == nil { //nolint:bodyclose // it has none
		t.Error("want next's own answer")
	}
}
