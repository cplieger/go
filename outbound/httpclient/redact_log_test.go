package httpclient_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/outbound/httpclient"
)

func TestGetBytes_doesNotLeakSecretInLogsOrError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	_, err := httpclient.GetBytes(t.Context(), srv.Client(), srv.URL+"?apikey=supersecret",
		httpclient.WithMaxAttempts(2),
		httpclient.WithBaseDelay(time.Microsecond),
		httpclient.WithLogger(logger),
	)
	if err == nil {
		t.Fatal("expected error from exhausted retries")
	}
	if strings.Contains(err.Error(), "supersecret") {
		t.Errorf("returned error leaked secret: %v", err)
	}
	if se, ok := errors.AsType[*httpclient.StatusError](err); !ok || se.Code != http.StatusInternalServerError {
		t.Errorf("GetBytes = %v, want the 500 in its chain", err)
	}
	logged := buf.String()
	if strings.Contains(logged, "supersecret") {
		t.Errorf("retry logging leaked secret:\n%s", logged)
	}
	if !strings.Contains(logged, "retries exhausted") {
		t.Errorf("expected retry diagnostics in logs, got:\n%s", logged)
	}
}

// jsonLines decodes each JSON log record in buf.
func jsonLines(t *testing.T, buf *bytes.Buffer) []logLine {
	t.Helper()
	var out []logLine
	for line := range strings.Lines(buf.String()) {
		rec := logLine{fields: map[string]any{}}
		if err := json.Unmarshal([]byte(line), &rec.fields); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		dec := json.NewDecoder(strings.NewReader(line))
		if _, err := dec.Token(); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		for dec.More() {
			key, err := dec.Token()
			var value json.RawMessage
			if err != nil || dec.Decode(&value) != nil {
				t.Fatalf("log line %q: %v", line, err)
			}
			rec.keys = append(rec.keys, key.(string))
		}
		out = append(out, rec)
	}
	return out
}

// logLine is one JSON log line: its fields, and its keys in order with any
// duplicate a decode into the map merged.
type logLine struct {
	fields map[string]any
	keys   []string
}

// checkFailureLine asserts that rec is the line msg with exactly the
// attributes keys beside time, level and msg, and the cause and status given.
func checkFailureLine(t *testing.T, line logLine, msg string, keys []string, cause string, status float64) {
	t.Helper()
	rec := line.fields
	if rec["msg"] != msg {
		t.Errorf("msg = %v, want %q", rec["msg"], msg)
	}
	if want := append([]string{"time", "level", "msg"}, keys...); !slices.Equal(line.keys, want) {
		t.Errorf("%q has the keys %v, want exactly %v", msg, line.keys, want)
	}
	if rec["cause"] != cause || rec["status"] != status {
		t.Errorf("%q cause, status = %v, %v, want %s, %v", msg, rec["cause"], rec["status"], cause, status)
	}
}

// Do's lines name a failed attempt by its cause and status, never by the
// error's text or the wait a peer's Retry-After asked for.
func TestDoLogsTheFailureClassNotItsText(t *testing.T) {
	t.Parallel()
	const canary = "tok3n-abc123"
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	calls := 0
	_, err := httpclient.Do(t.Context(), func(context.Context) (struct{}, error) {
		calls++
		if calls == 1 {
			return struct{}{}, shortHint{httpclient.NewStatusError(http.StatusServiceUnavailable, 0)}
		}
		return struct{}{}, httpclient.MarkTransient(fmt.Errorf("upstream said %s: %w", canary, errTimeout{}))
	}, httpclient.WithMaxAttempts(2), httpclient.WithBaseDelay(time.Microsecond), httpclient.WithLogger(logger))
	if err == nil {
		t.Fatal("Do = nil, want the last attempt's error")
	}
	if strings.Contains(buf.String(), canary) {
		t.Errorf("Do's lines render the error's text:\n%s", buf.String())
	}
	recs := jsonLines(t, &buf)
	if len(recs) != 2 {
		t.Fatalf("Do logged %d lines, want 2:\n%s", len(recs), buf.String())
	}
	checkFailureLine(t, recs[0], "httpclient: request failed, retrying", []string{"attempt", "max", "cause", "status"}, "unknown", 503)
	checkFailureLine(t, recs[1], "httpclient: retries exhausted", []string{"attempts", "cause", "status"}, "timeout", 0)
}

// shortHint wraps a status error and asks for a wait through RetryAfterHint,
// as a peer's Retry-After would.
type shortHint struct{ err error }

func (e shortHint) Error() string               { return e.err.Error() }
func (e shortHint) Unwrap() error               { return e.err }
func (shortHint) RetryAfterHint() time.Duration { return time.Millisecond }

// GetBytes's lines name a failed attempt by its cause and status beside the
// URL's origin.
func TestGetBytesLogsTheFailureClass(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	if _, err := httpclient.GetBytes(t.Context(), srv.Client(), srv.URL, httpclient.WithMaxAttempts(2),
		httpclient.WithBaseDelay(time.Microsecond), httpclient.WithLogger(logger)); err == nil {
		t.Fatal("GetBytes = nil error, want the exhausted 503")
	}
	recs := jsonLines(t, &buf)
	if len(recs) != 2 {
		t.Fatalf("GetBytes logged %d lines, want 2:\n%s", len(recs), buf.String())
	}
	checkFailureLine(t, recs[0], "http request failed, will retry", []string{"url", "attempt", "max", "cause", "status"}, "unknown", 503)
	checkFailureLine(t, recs[1], "http retries exhausted", []string{"url", "attempts", "cause", "status"}, "unknown", 503)
}
