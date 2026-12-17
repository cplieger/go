package alertrules

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"testing"
	"time"
)

func TestLokiClientGoesStraightToTheURL(t *testing.T) {
	tr, ok := lokiClient.Transport.(*http.Transport)
	if !ok || tr.Proxy != nil {
		t.Error("lokiClient's transport may use a proxy")
	}
	if err := lokiClient.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Errorf("lokiClient follows redirects: CheckRedirect returns %v", err)
	}
}

// A Loki that sends its headers and then stalls fails the request once the
// client's timeout passes.
func TestLokiTimeoutCoversTheBody(t *testing.T) {
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":`))
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case <-stop:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(stop) })

	saved := lokiClient
	short := *lokiClient
	short.Timeout = 100 * time.Millisecond
	lokiClient = &short
	t.Cleanup(func() { lokiClient = saved })

	base, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	tn := &Tenant{base: base, id: "apptest-stall"}
	start := time.Now()
	_, err = tn.query(t.Context(), "vector(1)", time.Now())
	if err == nil || err.Error() != "the request timed out" {
		t.Errorf("query: %v, want the request timed out", err)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("query took %s", took)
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

// The budget spans the whole Push: each answer comes well inside the
// client's timeout, and together they outlast the budget.
func TestLokiPushBudgetCoversEveryRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(80 * time.Millisecond):
		case <-r.Context().Done():
			return
		}
		if r.Method == http.MethodGet {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	saved := lokiPushBudget
	lokiPushBudget = 120 * time.Millisecond
	t.Cleanup(func() { lokiPushBudget = saved })

	f := &fatalTB{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		Loki{URL: srv.URL}.Push(f, Stream{Labels: map[string]string{"c": "x"}, Entries: []Entry{{Time: time.Unix(1, 0), Line: "one"}}})
	}()
	<-done
	if want := "alertrules: Loki push: the request timed out"; f.fatal != want {
		t.Errorf("fatal: got %q, want %q", f.fatal, want)
	}
}
