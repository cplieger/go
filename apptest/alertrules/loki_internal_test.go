package alertrules

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestLokiClientGoesStraightToTheURL(t *testing.T) {
	tr, ok := lokiClient.Transport.(*http.Transport)
	if !ok || tr.Proxy != nil || !tr.DisableKeepAlives {
		t.Error("lokiClient's transport may use a proxy or keep a connection idle")
	}
	if err := lokiClient.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Errorf("lokiClient follows redirects: CheckRedirect returns %v", err)
	}
	if lokiClient.Timeout <= lokiRequestTimeout {
		t.Errorf("the client's timeout %s is no backstop to the request timeout %s", lokiClient.Timeout, lokiRequestTimeout)
	}
}

// setVar sets *p to v for the test.
func setVar[T any](t *testing.T, p *T, v T) {
	saved := *p
	*p = v
	t.Cleanup(func() { *p = saved })
}

// A Loki that sends its headers and then stalls fails the request once
// the request's timeout passes.
func TestLokiTimeoutCoversTheBody(t *testing.T) {
	flushed := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":`))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		close(flushed)
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	setVar(t, &lokiRequestTimeout, 2*time.Second)

	base, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	tn := &Tenant{base: base, id: "apptest-stall"}
	start := time.Now()
	_, err = tn.query(t.Context(), "vector(1)", time.Now(), true)
	if took := time.Since(start); took > lokiClient.Timeout/2 {
		t.Errorf("the request took %s: the client's backstop, not the request timeout, ended it", took)
	}
	select {
	case <-flushed:
	default:
		t.Fatal("the request ended before the server sent its headers")
	}
	if err == nil || err.Error() != "the request timed out" {
		t.Errorf("query: %v, want the request timed out", err)
	}
}

// Cancelling the test's context ends a request Loki is still answering,
// and the server sees it end.
func TestLokiCancelEndsAnInFlightRequest(t *testing.T) {
	entered, observed := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
		close(observed)
	}))
	t.Cleanup(srv.Close)
	base, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	errc := make(chan error, 1)
	go func() {
		_, err := (&Tenant{base: base, id: "apptest-inflight"}).query(ctx, "vector(1)", time.Now(), true)
		errc <- err
	}()
	select {
	case <-entered:
	case err := <-errc:
		t.Fatalf("query ended before the server saw it: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the request did not reach the server within 10s")
	}
	cancel()
	if err := <-errc; err == nil || err.Error() != "the test's context ended" {
		t.Errorf("query: %v, want the test's context ended", err)
	}
	select {
	case <-observed:
	case <-time.After(10 * time.Second):
		t.Error("the server's request did not end within 10s of the cancel")
	}
}

// An answer that breaks off after its headers is named as one, not as a
// request that failed before Loki answered.
func TestLokiAnswerThatBreaksOff(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = io.WriteString(w, "{")
	}))
	t.Cleanup(srv.Close)
	base, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	_, err = (&Tenant{base: base, id: "apptest-broken"}).query(t.Context(), "vector(1)", time.Now(), true)
	if err == nil || err.Error() != "Loki's answer broke off" {
		t.Errorf("query: %v, want Loki's answer broke off", err)
	}
}

func TestLokiCancelledTestContext(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	base, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = (&Tenant{base: base, id: "apptest-cancel"}).query(ctx, "vector(1)", time.Now(), true)
	if err == nil || err.Error() != "the test's context ended" {
		t.Errorf("query: %v, want the test's context ended", err)
	}
}

// fatalTB keeps the message of the Fatalf that ends its goroutine.
type fatalTB struct {
	testing.TB
	fatal string
}

func (f *fatalTB) Helper() {}

func (f *fatalTB) Fatalf(format string, args ...any) {
	f.fatal = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func runPush(tb testing.TB, l Loki, streams ...Stream) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		l.Push(tb, streams...)
	}()
	<-done
}

// The budget spans the whole Push: the probe and the push pass, and the
// read-back, held open past the budget, fails on the budget, not on its
// own timeout.
func TestLokiPushBudgetCoversEveryRequest(t *testing.T) {
	var once sync.Once
	reached := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusNoContent)
		case r.Header.Get("X-Scope-OrgID") == "":
			w.WriteHeader(http.StatusUnauthorized)
		default:
			once.Do(func() { close(reached) })
			<-r.Context().Done()
		}
	}))
	t.Cleanup(srv.Close)
	setVar(t, &lokiPushBudget, 3*time.Second)

	f := &fatalTB{TB: t}
	runPush(f, Loki{URL: srv.URL}, Stream{Labels: map[string]string{"c": "x"}, Entries: []Entry{{Time: time.Unix(1, 0), Line: "one"}}})
	select {
	case <-reached:
	default:
		t.Fatal("the read-back never reached the server: the budget ended an earlier step")
	}
	if want := "alertrules: Loki push: stream 0 read-back: the Push ran past its time budget"; f.fatal != want {
		t.Errorf("fatal: got %q, want %q", f.fatal, want)
	}
}

// closeWaits holds the Close of a read-back's answer until the request's
// context ends, so that the Push budget runs out after the last answer
// arrived whole.
type closeWaits struct {
	http.RoundTripper
	closing chan struct{}
}

func (c closeWaits) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := c.RoundTripper.RoundTrip(r)
	if err == nil && r.Method == http.MethodGet && r.Header.Get("X-Scope-OrgID") != "" {
		resp.Body = waitClose{ReadCloser: resp.Body, ctx: r.Context(), closing: c.closing}
	}
	return resp, err
}

type waitClose struct {
	io.ReadCloser
	ctx     context.Context
	closing chan struct{}
}

func (w waitClose) Close() error {
	close(w.closing)
	<-w.ctx.Done()
	return w.ReadCloser.Close()
}

// A Push whose budget runs out after its last answer fails on the budget
// instead of returning the tenant.
func TestLokiPushBudgetCoversTheReturn(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusNoContent)
		case r.Header.Get("X-Scope-OrgID") == "":
			w.WriteHeader(http.StatusUnauthorized)
		default:
			_, _ = io.WriteString(w, `{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1,"1"]}]}}`)
		}
	}))
	t.Cleanup(srv.Close)
	closing := make(chan struct{})
	client := *lokiClient
	client.Transport = closeWaits{RoundTripper: lokiClient.Transport, closing: closing}
	setVar(t, &lokiClient, &client)
	setVar(t, &lokiPushBudget, 3*time.Second)

	f := &fatalTB{TB: t}
	runPush(f, Loki{URL: srv.URL}, Stream{Labels: map[string]string{"c": "x"}, Entries: []Entry{{Time: time.Unix(1, 0), Line: "one"}}})
	select {
	case <-closing:
	default:
		t.Fatal("the read-back answer never arrived: the budget ended an earlier step")
	}
	if want := "alertrules: Loki push: the Push ran past its time budget"; f.fatal != want {
		t.Errorf("fatal: got %q, want %q", f.fatal, want)
	}
}

// merge sends each entry at its wire time: the same Unix nanoseconds, in
// UTC, with no monotonic reading.
func TestLokiMergeKeepsTheWireTime(t *testing.T) {
	now := time.Now()
	out, err := merge([]Stream{{Labels: map[string]string{"c": "x"}, Entries: []Entry{{Time: now, Line: "a"}}}})
	if err != nil {
		t.Fatal(err)
	}
	got := out[0].entries[0].Time
	if got.UnixNano() != now.UnixNano() || got.Location() != time.UTC || strings.Contains(got.String(), " m=") {
		t.Errorf("merge sends %v for %v, want the same nanoseconds in UTC with no monotonic reading", got, now)
	}
}

// Bytes a server sends after its answer never reach the log: the client
// keeps no connection idle, where Go's transport logs what arrives.
func TestLokiBytesAfterTheAnswerStayOutOfTheLog(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		rd := bufio.NewReader(conn)
		for {
			line, err := rd.ReadString('\n')
			if err != nil || line == "\r\n" {
				break
			}
		}
		_, _ = conn.Write([]byte("HTTP/1.1 401 Unauthorized\r\nContent-Length: 0\r\n\r\nsentinel-4f1c after the answer"))
		// The client closing its side is the proof that no idle reader is
		// left to log the extra bytes.
		_, _ = rd.ReadString('\n')
	}()

	var buf bytes.Buffer
	saved := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(saved) })

	base, err := url.Parse("http://" + ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if err := (&Tenant{base: base}).probe(t.Context()); err != nil {
		t.Errorf("probe: %v", err)
	}
	<-closed
	if strings.Contains(buf.String(), "sentinel") {
		t.Errorf("the log holds the server's bytes: %q", buf.String())
	}
}
