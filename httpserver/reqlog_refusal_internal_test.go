package httpserver

import (
	"io"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
)

// refusalRun is what one request served under Logging left behind: its
// access lines and the metrics its hook received.
type refusalRun struct {
	lines   []slog.Record
	metrics []RequestMetric
	status  int
}

// serveUnderLogging serves h under Logging on a real listener, sends one GET
// and returns the access lines and metrics the request produced.
func serveUnderLogging(t *testing.T, h http.Handler) refusalRun {
	t.Helper()
	logs := &captureMessages{}
	var mu sync.Mutex
	var metrics []RequestMetric
	mux := http.NewServeMux()
	mux.Handle("GET /api/{id}", h)
	srv := &http.Server{Handler: Logging(
		WithLogger(slog.New(logs)),
		WithRecordRouteMetric(func(m RequestMetric) {
			mu.Lock()
			defer mu.Unlock()
			metrics = append(metrics, m)
		}),
	)(mux), ReadHeaderTimeout: 5 * time.Second}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	resp, err := http.Get("http://" + ln.Addr().String() + "/api/7")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	// The access line is written after the response; Shutdown waits for it.
	_ = srv.Shutdown(t.Context())

	mu.Lock()
	defer mu.Unlock()
	return refusalRun{lines: logs.snapshot(), metrics: metrics, status: resp.StatusCode}
}

// refusalOf returns the line's refusal attribute and whether it has one.
func refusalOf(r slog.Record) (string, bool) {
	var got string
	var found bool
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "refusal" {
			got, found = a.Value.String(), true
		}
		return true
	})
	return got, found
}

func TestLoggingRecordsARefusalSetBelowIt(t *testing.T) {
	cases := []struct {
		name   string
		code   errcode.Code
		status int
	}{
		// A surface's Refuse answers 200 with the protocol's own error body.
		{"a refusal answered 200", "auth_https_required", http.StatusOK},
		{"a refusal answered 403", "auth_https_required", http.StatusForbidden},
		{"a refusal answered 400", "forwarded_proto_required", http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			run := serveUnderLogging(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				setRefusal(r.Context(), tc.code)
				w.WriteHeader(tc.status)
			}))
			if run.status != tc.status {
				t.Fatalf("status = %d, want %d", run.status, tc.status)
			}
			if len(run.lines) != 1 {
				t.Fatalf("got %d access lines, want 1", len(run.lines))
			}
			if got, ok := refusalOf(run.lines[0]); !ok || got != string(tc.code) {
				t.Errorf("line refusal = %q (present %v), want %q", got, ok, tc.code)
			}
			want := RequestMetric{Method: http.MethodGet, Path: "/api/{id}", Status: tc.status, Refusal: tc.code}
			if len(run.metrics) != 1 {
				t.Fatalf("got %d metrics, want 1", len(run.metrics))
			}
			got := run.metrics[0]
			got.Latency = 0
			if got != want {
				t.Errorf("metric = %+v, want %+v", got, want)
			}
		})
	}
}

func TestLoggingRecordsNoRefusalForAServedRequest(t *testing.T) {
	run := serveUnderLogging(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	if len(run.lines) != 1 || len(run.metrics) != 1 {
		t.Fatalf("got %d lines and %d metrics, want 1 each", len(run.lines), len(run.metrics))
	}
	if got, ok := refusalOf(run.lines[0]); ok {
		t.Errorf("served request's line carries refusal %q", got)
	}
	if run.metrics[0].Refusal != "" {
		t.Errorf("served request's metric Refusal = %q, want empty", run.metrics[0].Refusal)
	}
}

func TestSetRefusalWithoutLoggingDoesNothing(t *testing.T) {
	// No Logging above: the call must neither panic nor record anywhere.
	setRefusal(t.Context(), "auth_https_required")
}
