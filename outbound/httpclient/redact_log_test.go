package httpclient_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cplieger/go/outbound/httpclient"
)

func TestStatusError_ErrorRedactsURL(t *testing.T) {
	se := httpclient.NewStatusErrorForURL("https://user:pw@host.example/api?apikey=supersecret", 429)
	msg := se.Error()
	for _, s := range []string{"supersecret", "pw"} {
		if strings.Contains(msg, s) {
			t.Errorf("StatusError.Error() = %q, leaked %q", msg, s)
		}
	}
	if !strings.Contains(msg, "HTTP 429") {
		t.Errorf("StatusError.Error() = %q, want status code", msg)
	}
	// The URL is redacted when the error is built, so no rendering of it,
	// reflection over the pointer or a copy of the value, can reach the raw
	// one.
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%d", "%t", "%x"} {
		for _, v := range []any{se, *se} {
			if got := fmt.Sprintf(verb, v); strings.Contains(got, "supersecret") || strings.Contains(got, "pw@") {
				t.Errorf("Sprintf(%q, %T) = %q, leaked the raw URL", verb, v, got)
			}
		}
	}
}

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
	// errors.Is must still resolve through the (redacted) StatusError chain.
	if !errors.Is(err, httpclient.ErrServerError) {
		t.Errorf("errors.Is(err, ErrServerError) = false; chain not preserved: %v", err)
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

// The failure lines ask the failed attempt's error nothing of their own: each
// attempt is read by one walk, which the retry verdict, the record and the
// line share, so a logger that writes the lines asks no more than one that
// drops them.
func TestDoAsksNothingOfAnErrorItDoesNotLog(t *testing.T) {
	t.Parallel()
	probe := &countingTimeout{}
	logger := slog.New(slog.NewJSONHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError + 1}))
	_, _ = httpclient.Do(t.Context(), func(context.Context) (struct{}, error) {
		return struct{}{}, httpclient.MarkTransient(probe)
	}, httpclient.WithMaxAttempts(2), httpclient.WithBaseDelay(time.Microsecond), httpclient.WithLogger(logger))
	before := probe.n
	_, _ = httpclient.Do(t.Context(), func(context.Context) (struct{}, error) {
		return struct{}{}, httpclient.MarkTransient(probe)
	}, httpclient.WithMaxAttempts(2), httpclient.WithBaseDelay(time.Microsecond),
		httpclient.WithLogger(slog.New(slog.NewJSONHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelDebug}))))
	if written := probe.n - before; before != 2 || written != before {
		t.Errorf("Timeout asked %d times with the lines dropped and %d with them written, want once per attempt in both", before, written)
	}
}

// countingTimeout counts the calls to its Timeout.
type countingTimeout struct{ n int }

func (*countingTimeout) Error() string   { return "slow" }
func (c *countingTimeout) Timeout() bool { c.n++; return false }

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
	checkFailureLine(t, recs[1], "http retries exhausted", []string{"url", "attempts", "elapsed", "cause", "status"}, "unknown", 503)
}

// normalizeForTest reproduces the one behavior the ordering contract needs from
// a normalizing transform: an invalid UTF-8 byte becomes U+FFFD, exactly as
// textsafe's strings.Map and encoding/json both render it. It is built on
// strings.ToValidUTF8 rather than importing textsafe because httpclient carries no
// runtime dependencies.
func normalizeForTest(s string) string {
	return strings.ToValidUTF8(s, "\uFFFD")
}

// TestRedactSecretStringOrderingContract pins the composition documented on
// RedactSecretString: redact, normalize, redact, cap. Legs (a) and (b)
// reproduce the two single-sided failures, and leg (c) shows the canonical
// order clean, asserting at both redaction boundaries so dropping either call
// fails here rather than silently reopening the trap.
func TestRedactSecretStringOrderingContract(t *testing.T) {
	// An invalid UTF-8 byte is the cheapest value whose raw and normalized forms
	// differ, and it is the shape of the seed case this contract came from.
	secret := "tok" + "\xff" + "en"
	normalized := normalizeForTest(secret)
	if secret == normalized {
		t.Fatalf("fixture is vacuous: raw and normalized secret are both %q", secret)
	}

	// The haystack carries the value twice: once as the exact bytes the caller
	// holds, and once with a different invalid byte, which no byte-exact needle
	// matches and which the transform maps onto the secret's normalized form.
	variant := "tok" + "\xfe" + "en"
	if strings.Contains(variant, secret) || normalizeForTest(variant) != normalized {
		t.Fatalf("fixture is vacuous: variant %q must miss the raw needle and normalize onto it", variant)
	}
	haystack := "upstream rejected token=" + secret + " retried token=" + variant + " (401)"

	// (a) Shape A: redaction before the transform and none after. The transform
	// builds the secret's normalized form out of text the needle never matched,
	// so the value shows up after the mask already ran.
	beforeOnly := normalizeForTest(httpclient.RedactSecretString(haystack, httpclient.Secret(secret)))
	if !strings.Contains(beforeOnly, normalized) {
		t.Errorf("shape A no longer reproduces, fixture is stale: %q", beforeOnly)
	}

	// (b) Shape D: redaction only after the transform, with the needle in the raw
	// representation. The transform rewrote the byte inside the value, so the
	// byte-exact needle matches nothing and the normalized value survives.
	afterOnly := httpclient.RedactSecretString(normalizeForTest(haystack), httpclient.Secret(secret))
	if !strings.Contains(afterOnly, normalized) {
		t.Errorf("shape D no longer reproduces, fixture is stale: %q", afterOnly)
	}

	// (c) The canonical composition: redact, normalize, redact. Each side passes
	// the needle in the representation that side carries.
	redacted := httpclient.RedactSecretString(haystack, httpclient.Secret(secret))
	if strings.Contains(redacted, secret) {
		t.Errorf("redaction before the transform left the raw value in place: %q", redacted)
	}
	safe := httpclient.RedactSecretString(normalizeForTest(redacted), httpclient.Secret(normalized))
	if strings.Contains(safe, secret) || strings.Contains(safe, normalized) {
		t.Errorf("canonical composition leaked the secret: %q", safe)
	}
	if strings.Count(safe, "REDACTED") != 2 {
		t.Errorf("canonical composition redacted %d of 2 occurrences: %q", strings.Count(safe, "REDACTED"), safe)
	}
}

// TestStatusErrorRendersTheOriginAlone pins that a *StatusError keeps nothing
// of the request URL but its scheme and host, behind an accessor and out of
// every representation, so a credential in the path, the query or the
// userinfo needs no caller redaction.
func TestStatusErrorRendersTheOriginAlone(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		raw    string
		secret string
	}{
		{"unencoded path secret", "https://example.com/hooks/plainToken123/deliver", "plainToken123"},
		{"path secret with a space", "https://example.com/hooks/tok en/deliver", "tok"},
		{"non-ASCII path secret", "https://example.com/hooks/tokén/deliver", "tok"},
		{"path secret cut by a fragment", "https://example.com/hooks/tok#en", "tok"},
		{"query value and userinfo", "https://tokenABC:pw@example.com/p?apikey=tokenABC&sig=tokenABC", "tokenABC"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			se := httpclient.NewStatusErrorForURL(tc.raw, 500)
			if msg := se.Error(); msg != "HTTP 500" {
				t.Errorf("StatusError.Error() = %q, want the status alone", msg)
			}
			if origin := se.RequestOrigin(); origin != "https://example.com" {
				t.Errorf("StatusError.RequestOrigin() = %q, want the scheme and host only", origin)
			}
			for _, rendered := range []string{se.Error(), fmt.Sprintf("%+v", *se), fmt.Sprintf("%#v", *se)} {
				if strings.Contains(rendered, tc.secret) {
					t.Errorf("StatusError rendering %q holds %q", rendered, tc.secret)
				}
				if strings.Contains(rendered, "example.com") {
					t.Errorf("StatusError rendering %q holds the request's host", rendered)
				}
			}
		})
	}

	// A stray '%' makes the URL unparseable, and the accessor fails closed on a
	// contentless placeholder rather than echoing the raw string.
	t.Run("unparseable url fails closed", func(t *testing.T) {
		t.Parallel()
		se := httpclient.NewStatusErrorForURL("https://example.com/hooks/tok%en/deliver", 500)
		if origin := se.RequestOrigin(); origin != "[unparseable url]" {
			t.Errorf("StatusError.RequestOrigin() = %q, want the fixed placeholder", origin)
		}
		for _, rendered := range []string{se.Error(), fmt.Sprintf("%+v", *se)} {
			if strings.Contains(rendered, "tok") {
				t.Errorf("StatusError rendering %q, want no fragment of the path", rendered)
			}
		}
	})
}

// TestSchemeDowngradeFoldsASCIIOnly pins that only an ASCII spelling of https
// makes an http hop a downgrade: U+017F folds with 's' under strings.EqualFold.
// url.Parse never emits that scheme, so the case sets the field directly.
func TestSchemeDowngradeFoldsASCIIOnly(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		from      string
		downgrade bool
	}{
		{"https", true},
		{"HTTPS", true},
		{"HtTpS", true},
		{"http\u017f", false},
		{"HTTP\u017f", false},
	} {
		t.Run(tc.from, func(t *testing.T) {
			t.Parallel()
			policy := httpclient.RedirectPolicy(httpclient.WithAllowedHosts("example.com"))
			orig := httptest.NewRequest(http.MethodGet, "https://example.com/a", http.NoBody)
			orig.URL.Scheme = tc.from
			next := httptest.NewRequest(http.MethodGet, "http://example.com/b", http.NoBody)
			err := policy(next, []*http.Request{orig})
			refusal, refused := errors.AsType[*httpclient.RedirectRefusedError](err)
			switch {
			case tc.downgrade && (!refused || refusal.Reason != httpclient.RedirectDowngrade):
				t.Errorf("policy(from=%q -> http) = %v, want a downgrade refusal", tc.from, err)
			case !tc.downgrade && err != nil:
				t.Errorf("policy(from=%q -> http) = %v, want nil: the scheme is not https", tc.from, err)
			}
		})
	}
}

// nestURLErrors wraps cause in depth *url.Error layers whose URL carries
// secret as its password, each under a wrapper that re-renders the text below.
func nestURLErrors(cause error, depth int, secret string) error {
	err := cause
	for i := range depth {
		err = fmt.Errorf("hop %d: %w", i, &url.Error{
			Op:  "Get",
			URL: fmt.Sprintf("https://user:%s@hop%d.example/", secret, i),
			Err: err,
		})
	}
	return err
}

func TestLogSafeErrorFixpoint(t *testing.T) {
	t.Parallel()
	const secret = "test-key-nested"
	reductions := map[string]func(error) error{
		"LogSafeError":         httpclient.LogSafeError,
		"RedactTransportError": func(err error) error { return httpclient.RedactTransportError(err, "", "") },
	}
	for name, reduce := range reductions {
		t.Run(name+"_five_deep", func(t *testing.T) {
			t.Parallel()
			cause := errors.New("connection refused")
			in := nestURLErrors(cause, 5, secret)
			if !strings.Contains(in.Error(), secret) {
				t.Fatal("setup: the input does not carry the secret")
			}
			got := reduce(in)
			if strings.Contains(got.Error(), secret) || strings.Contains(got.Error(), "hop") {
				t.Errorf("%s(five nested *url.Error) = %q, kept URL text", name, got)
			}
			if !errors.Is(got, cause) {
				t.Errorf("%s(five nested *url.Error) = %v, want the innermost cause", name, got)
			}
		})
		t.Run(name+"_past_the_bound", func(t *testing.T) {
			t.Parallel()
			got := reduce(nestURLErrors(syscall.ECONNREFUSED, 40, secret))
			if got == nil || got.Error() != "transport failure" {
				t.Errorf("%s(nested *url.Error past the budget) = %v, want the opaque class", name, got)
			}
		})
		t.Run(name+"_self_referencing", func(t *testing.T) {
			t.Parallel()
			self := &url.Error{Op: "Get", URL: "https://user:" + secret + "@loop.example/"}
			self.Err = self
			done := make(chan error, 1)
			go func() { done <- reduce(self) }()
			select {
			case got := <-done:
				if _, ok := errors.AsType[*url.Error](got); ok {
					t.Fatalf("%s(self-referencing *url.Error) returned a *url.Error, whose text recurses forever", name)
				}
				if got == nil || got.Error() != "transport failure" {
					t.Errorf("%s(self-referencing *url.Error) = %v, want the opaque class", name, got)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("%s(self-referencing *url.Error) did not return", name)
			}
		})
	}
}

// The cause attribute is a string value, so a handler that reads string
// attributes finds it.
func TestFailureLineCauseIsAString(t *testing.T) {
	t.Parallel()
	h := &kindRecorder{kinds: map[string]slog.Kind{}}
	_, _ = httpclient.Do(t.Context(), func(context.Context) (struct{}, error) {
		return struct{}{}, httpclient.MarkTransient(errTimeout{})
	}, httpclient.WithMaxAttempts(2), httpclient.WithBaseDelay(time.Microsecond), httpclient.WithLogger(slog.New(h)))
	if got := h.kinds["cause"]; got != slog.KindString {
		t.Errorf("cause attribute kind = %s, want %s", got, slog.KindString)
	}
}

// kindRecorder records the kind of each attribute the lines carry.
type kindRecorder struct{ kinds map[string]slog.Kind }

func (*kindRecorder) Enabled(context.Context, slog.Level) bool { return true }
func (h *kindRecorder) Handle(_ context.Context, r slog.Record) error {
	r.Attrs(func(a slog.Attr) bool { h.kinds[a.Key] = a.Value.Kind(); return true })
	return nil
}
func (h *kindRecorder) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *kindRecorder) WithGroup(string) slog.Handler      { return h }
