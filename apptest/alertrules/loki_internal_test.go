package alertrules

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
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
