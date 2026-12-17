package alertrules

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strings"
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
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusNoContent)
		case r.Header.Get("X-Scope-OrgID") == "":
			w.WriteHeader(http.StatusUnauthorized)
		default:
			<-r.Context().Done()
		}
	}))
	t.Cleanup(srv.Close)
	setVar(t, &lokiPushBudget, 500*time.Millisecond)

	f := &fatalTB{TB: t}
	runPush(f, Loki{URL: srv.URL}, Stream{Labels: map[string]string{"c": "x"}, Entries: []Entry{{Time: time.Unix(1, 0), Line: "one"}}})
	if want := "alertrules: Loki push: stream 0 read-back: the Push ran past its time budget"; f.fatal != want {
		t.Errorf("fatal: got %q, want %q", f.fatal, want)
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
