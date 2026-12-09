package sse

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// probeWriter is an in-process ResponseWriter that records what it was asked
// to do; its deadline setters answer writeErr and readErr, and FlushError
// answers flushErr once a header was written.
type probeWriter struct {
	writeErr, readErr, flushErr error
	header                      http.Header
	body                        bytes.Buffer
	statuses                    []int
}

func newProbeWriter() *probeWriter { return &probeWriter{header: http.Header{}} }

func (p *probeWriter) Header() http.Header { return p.header }
func (p *probeWriter) WriteHeader(code int) {
	p.statuses = append(p.statuses, code)
}

func (p *probeWriter) Write(b []byte) (int, error) {
	if len(p.statuses) == 0 {
		p.WriteHeader(http.StatusOK)
	}
	return p.body.Write(b)
}

// Flush makes probeWriter an http.Flusher; ResponseController calls
// FlushError instead.
func (*probeWriter) Flush() {}

func (p *probeWriter) FlushError() error {
	if len(p.statuses) > 0 {
		return p.flushErr
	}
	return nil
}

func (p *probeWriter) SetWriteDeadline(time.Time) error { return p.writeErr }
func (p *probeWriter) SetReadDeadline(time.Time) error  { return p.readErr }

// untouched reports whether w saw no header, no WriteHeader and no byte.
func (p *probeWriter) untouched() bool {
	return len(p.header) == 0 && len(p.statuses) == 0 && p.body.Len() == 0
}

func liveRequest(t *testing.T) *http.Request {
	t.Helper()
	return httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/events", http.NoBody)
}

// deadlineRows are writers that flush but cannot bound a write: the shape
// of a wrapper exposing Flush without Unwrap, with each setter failing alone
// and both together.
var deadlineRows = []struct {
	name              string
	writeErr, readErr error
}{
	{name: "both_unsupported", writeErr: http.ErrNotSupported, readErr: http.ErrNotSupported},
	{name: "read_unsupported", readErr: http.ErrNotSupported},
	{name: "write_unsupported", writeErr: http.ErrNotSupported},
}

func TestNewWriter_noFlusherRefusedUntouched(t *testing.T) {
	rec := &noFlushRecorder{header: make(http.Header)}
	_, err := NewWriter(rec, liveRequest(t), time.Second)
	if !errors.Is(err, ErrStreamingUnsupported) {
		t.Errorf("NewWriter(no flusher) error = %v, want ErrStreamingUnsupported", err)
	}
	if len(rec.header) != 0 || rec.status != 0 {
		t.Errorf("writer saw header %v and status %d, want neither", rec.header, rec.status)
	}
}

func TestNewWriter_noDeadlineRefusedUntouched(t *testing.T) {
	for _, row := range deadlineRows {
		t.Run(row.name, func(t *testing.T) {
			w := newProbeWriter()
			w.writeErr, w.readErr = row.writeErr, row.readErr
			_, err := NewWriter(w, liveRequest(t), time.Second)
			if !errors.Is(err, ErrStreamingUnsupported) {
				t.Errorf("NewWriter error = %v, want ErrStreamingUnsupported", err)
			}
			if !w.untouched() {
				t.Errorf("writer saw header %v, statuses %v, body %q, want nothing", w.header, w.statuses, w.body.String())
			}
		})
	}
}

func TestNewWriter_writeTimeoutNotPositiveRefused(t *testing.T) {
	for _, d := range []time.Duration{0, -1} {
		w := newProbeWriter()
		if _, err := NewWriter(w, liveRequest(t), d); !errors.Is(err, ErrConfig) {
			t.Errorf("NewWriter(writeTimeout %v) error = %v, want ErrConfig", d, err)
		}
		if !w.untouched() {
			t.Errorf("writeTimeout %v: writer was touched", d)
		}
	}
}

func TestNewWriter_headersLeaveInTheirOwnFlush(t *testing.T) {
	opened := make(chan error, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := NewWriter(w, r, time.Second)
		opened <- err
		<-r.Context().Done()
	}))
	t.Cleanup(func() {
		srv.CloseClientConnections()
		srv.Close()
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("Do with no event written = %v, want the response", err)
	}
	defer resp.Body.Close()
	if err := <-opened; err != nil {
		t.Fatalf("NewWriter = %v, want nil", err)
	}
	want := map[string]string{"Content-Type": "text/event-stream", "Cache-Control": "no-cache, no-transform", "X-Accel-Buffering": "no"}
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want 200", resp.StatusCode)
	}
	for k, v := range want {
		if got := resp.Header.Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
}

func TestWriterEvent_refusalsWriteNothing(t *testing.T) {
	w := newProbeWriter()
	sw, err := NewWriter(w, liveRequest(t), time.Second)
	if err != nil {
		t.Fatalf("NewWriter = %v", err)
	}
	before := w.body.Len()
	rows := []struct {
		name, event string
		data        []byte
		want        error
	}{
		{name: "reserved_prefix", event: "sse:x", want: ErrEventName},
		{name: "name_with_lf", event: "a\nb", want: ErrEventName},
		{name: "name_invalid_utf8", event: "a\xffb", want: ErrInvalidUTF8},
		{name: "data_invalid_utf8", data: []byte("ok\xffbad"), want: ErrInvalidUTF8},
		{name: "data_over_cap", data: bytes.Repeat([]byte{'x'}, MaxFrameBytes-frameSize(0, [][]byte{nil}, 0)+1), want: ErrFrameTooLarge},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			if err := sw.Event(row.event, row.data); !errors.Is(err, row.want) {
				t.Errorf("Event error = %v, want %v", err, row.want)
			}
			if w.body.Len() != before {
				t.Errorf("a refused Event wrote %d bytes", w.body.Len()-before)
			}
		})
	}
	h := mustNew(t)
	if err := h.Publish(Event{Name: "a\xffb"}); !errors.Is(err, ErrInvalidUTF8) {
		t.Errorf("Publish(name with 0xFF) error = %v, want ErrInvalidUTF8", err)
	}
}

// realStream serves handler on a loopback listener and opens a stream to it;
// the body closes at cleanup.
func realStream(t *testing.T, handler http.HandlerFunc) io.Reader {
	t.Helper()
	return realStreamOn(t, httptest.NewServer(handler))
}

// realH2Stream serves handler over TLS HTTP/2, where a Write never refreshes
// a deadline the stream left armed.
func realH2Stream(t *testing.T, handler http.HandlerFunc) io.Reader {
	t.Helper()
	srv := httptest.NewUnstartedServer(handler)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	return realStreamOn(t, srv)
}

func realStreamOn(t *testing.T, srv *httptest.Server) io.Reader {
	t.Helper()
	t.Cleanup(func() {
		srv.CloseClientConnections()
		srv.Close()
	})
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if srv.EnableHTTP2 && resp.ProtoMajor != 2 {
		t.Fatalf("Setup: response protocol = %s, want HTTP/2", resp.Proto)
	}
	return resp.Body
}

func TestWriterEvent_stalledPeerTimesOut(t *testing.T) {
	type result struct {
		err  error
		took time.Duration
	}
	done := make(chan result, 1)
	payload := bytes.Repeat([]byte{'x'}, MaxFrameBytes-frameSize(0, [][]byte{nil}, 0))
	realStream(t, func(w http.ResponseWriter, r *http.Request) {
		sw, err := NewWriter(w, r, realWriteTimeout)
		if err != nil {
			done <- result{err: err}
			return
		}
		for {
			start := time.Now()
			if err := sw.Event("", payload); err != nil {
				done <- result{err: err, took: time.Since(start)}
				return
			}
		}
	})
	select {
	case got := <-done:
		if !errors.Is(got.err, os.ErrDeadlineExceeded) {
			t.Errorf("Event to a stalled peer = %v, want os.ErrDeadlineExceeded", got.err)
		}
		if got.took > realWriteTimeout+time.Second {
			t.Errorf("the failing Event took %v, want at most %v", got.took, realWriteTimeout+time.Second)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("no Event failed against a peer that stopped reading")
	}
}

func TestWriterEvent_idleGapKeepsTheStream(t *testing.T) {
	second := make(chan error, 1)
	body := realH2Stream(t, func(w http.ResponseWriter, r *http.Request) {
		sw, err := NewWriter(w, r, realWriteTimeout)
		if err != nil {
			second <- err
			return
		}
		if err := sw.Event("", []byte("one")); err != nil {
			second <- err
			return
		}
		time.Sleep(3 * realWriteTimeout)
		second <- sw.Event("", []byte("two"))
	})
	rd := NewReader(body)
	for _, want := range []string{"one", "two"} {
		f, err := rd.Next()
		if err != nil || string(f.Data) != want {
			t.Fatalf("Next = %q, %v, want %q", f.Data, err, want)
		}
	}
	if err := <-second; err != nil {
		t.Errorf("Event after an idle gap of %v = %v, want nil", 3*realWriteTimeout, err)
	}
}

func TestNewWriter_cancelledContextWritesNothing(t *testing.T) {
	errX := errors.New("hold ended")
	t.Run("before_NewWriter", func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(t.Context())
		cancel(errX)
		w := newProbeWriter()
		_, err := NewWriter(w, liveRequest(t).WithContext(ctx), time.Second)
		if !errors.Is(err, errX) {
			t.Errorf("NewWriter on a cancelled context = %v, want errX", err)
		}
		if !w.untouched() {
			t.Errorf("writer saw header %v, statuses %v, body %q, want nothing", w.header, w.statuses, w.body.String())
		}
	})
	t.Run("after_one_Event", func(t *testing.T) {
		ctx, cancel := context.WithCancelCause(t.Context())
		w := newProbeWriter()
		sw, err := NewWriter(w, liveRequest(t).WithContext(ctx), time.Second)
		if err != nil {
			t.Fatalf("NewWriter = %v", err)
		}
		if err := sw.Event("", []byte("one")); err != nil {
			t.Fatal(err)
		}
		cancel(errX)
		before := w.body.Len()
		if err := sw.Event("", []byte("two")); !errors.Is(err, errX) {
			t.Errorf("Event after cancel = %v, want errX", err)
		}
		if w.body.Len() != before {
			t.Errorf("Event after cancel wrote %d bytes, want none", w.body.Len()-before)
		}
	})
}

// unfinishedBody sends a request announcing 1000 body bytes, sends 10 and
// keeps reading the response.
func unfinishedBody(t *testing.T, url string) {
	t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(url, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if _, err := io.WriteString(conn, "POST / HTTP/1.1\r\nHost: x\r\nContent-Length: 1000\r\n\r\n0123456789"); err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = io.Copy(io.Discard, bufio.NewReader(conn)) }()
}

func TestStream_unfinishedRequestBodyIsBounded(t *testing.T) {
	h := mustNew(t, WithLogger(slog.New(slog.DiscardHandler)), WithKeepalive(realKeepalive), WithWriteTimeout(realWriteTimeout))
	t.Cleanup(func() { _ = h.Shutdown(context.Background()) })
	rows := map[string]func(w http.ResponseWriter, r *http.Request){
		"NewWriter": func(w http.ResponseWriter, r *http.Request) { _, _ = NewWriter(w, r, realWriteTimeout) },
		"Serve":     func(w http.ResponseWriter, r *http.Request) { h.Serve(w, r, All()) },
	}
	for name, handle := range rows {
		t.Run(name, func(t *testing.T) {
			returned := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(returned)
				handle(w, r)
			}))
			t.Cleanup(func() {
				srv.CloseClientConnections()
				srv.Close()
			})
			unfinishedBody(t, srv.URL)
			select {
			case <-returned:
			case <-time.After(realWriteTimeout + time.Second):
				t.Errorf("%s did not return within %v of a request body that never finished", name, realWriteTimeout+time.Second)
				srv.CloseClientConnections()
			}
		})
	}
}

func TestNewWriter_postcommitFailureIsTransport(t *testing.T) {
	errX := errors.New("flush failed")
	w := newProbeWriter()
	w.flushErr = errX
	_, err := NewWriter(w, liveRequest(t), time.Second)
	if !errors.Is(err, errX) {
		t.Errorf("NewWriter = %v, want errX", err)
	}
	if errors.Is(err, ErrStreamingUnsupported) || errors.Is(err, ErrConfig) {
		t.Errorf("NewWriter = %v, a postcommit failure wraps neither precommit sentinel", err)
	}
	if len(w.statuses) != 1 || w.statuses[0] != http.StatusOK {
		t.Errorf("WriteHeader calls = %v, want exactly one 200", w.statuses)
	}
}

func TestWithKeepaliveEvent_checkedAtNew(t *testing.T) {
	for _, name := range []string{"sse:x", "a\xffb", "a\nb"} {
		if _, err := New(WithKeepaliveEvent(name)); !errors.Is(err, ErrConfig) {
			t.Errorf("New(WithKeepaliveEvent(%q)) error = %v, want ErrConfig", name, err)
		}
	}
	for _, name := range []string{"", "sse:keepalive", "ping"} {
		if _, err := New(WithKeepaliveEvent(name)); err != nil {
			t.Errorf("New(WithKeepaliveEvent(%q)) error = %v, want nil", name, err)
		}
	}
}

func TestServe_noDeadline500(t *testing.T) {
	for _, row := range deadlineRows {
		t.Run(row.name, func(t *testing.T) {
			h := mustNew(t, quiet)
			w := newProbeWriter()
			w.writeErr, w.readErr = row.writeErr, row.readErr
			h.Serve(w, liveRequest(t), All())
			if len(w.statuses) != 1 || w.statuses[0] != http.StatusInternalServerError {
				t.Errorf("statuses = %v, want one 500", w.statuses)
			}
			if !strings.Contains(w.body.String(), `"streaming_unsupported"`) {
				t.Errorf("body = %q, want streaming_unsupported", w.body.String())
			}
			if n := h.ClientCount(); n != 0 {
				t.Errorf("ClientCount() = %d after the refusal, want 0", n)
			}
		})
	}
}
