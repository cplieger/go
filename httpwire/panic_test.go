package httpwire_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// panicking binds name to a handler that panics with v before it writes
// anything, a Raw or Stream one after setting a header and overwriting
// an outer one.
func panicking(name string, v any) httpwire.Binding {
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "/api/jobs/half")
		w.Header().Set("Cache-Control", "max-age=60")
		panic(v)
	})
	switch name {
	case "archive.export":
		return bindHandler(name, h)
	case "live.stream":
		return httpwire.BindStream(name, h)
	}
	return httpwire.Bind(name, func(context.Context, httpwire.Call[jobParams, noQ, noB, noH]) (job, error) {
		panic(v)
	})
}

func TestPanicAnswersInternalError(t *testing.T) {
	for name, tc := range map[string]struct{ row, method, target string }{
		"a JSON row":   {"jobs.get", http.MethodGet, "/api/jobs/abc"},
		"a Raw write":  {"archive.export", http.MethodPost, "/api/archive"},
		"a Stream row": {"live.stream", http.MethodGet, "/api/stream"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			sink := &logSink{}
			c.opts["logger"] = httpwire.WithLogger(slog.New(sink))
			c.binds[tc.row] = panicking(tc.row, "the handler failed")
			api := c.mustBuild(t)
			var rec *httptest.ResponseRecorder
			func() {
				defer func() {
					if v := recover(); v != nil {
						t.Errorf("the handler's panic reached the caller as %v", v)
					}
				}()
				rec = serveSession(outerHeaders(api), tc.method, tc.target, "")
			}()
			if rec == nil {
				return
			}
			if rec.Code != http.StatusInternalServerError || envelopeOf(t, rec).Code != "internal_error" {
				t.Errorf("answer = %d %q, want 500 internal_error", rec.Code, rec.Body)
			}
			if got := rec.Header().Get("Location"); got != "" {
				t.Errorf("the handler's Location %q is on the refusal", got)
			}
			checkOuterHeaders(t, rec.Header())
			if rec.Header().Get("Wire-Version") == "" || rec.Header().Get("X-Request-Id") == "" {
				t.Errorf("headers = %v, want Wire-Version and X-Request-Id", rec.Header())
			}
			if !sink.has("ERROR", "panicked", "row="+tc.row, "code=internal_error", "panic_type=string") || strings.Contains(strings.Join(sink.all(), "\n"), "the handler failed") {
				t.Errorf("log = %q, want the panic logged at ERROR with its row, code and type, never its value", sink.all())
			}
			// The stack reaches the panicking handler and carries no
			// argument words, which debug.Stack prints as 0x values.
			if !sink.has("ERROR", "panicked", "stack=", "httpwire_test.panicking") || strings.Contains(strings.Join(sink.all(), "\n"), "0x") {
				t.Errorf("log = %q, want a stack naming the handler's frame and no argument words", sink.all())
			}
		})
	}
}

func TestPanicAfterTheAnswerStartedAbortsIt(t *testing.T) {
	c := newCase(t)
	sink := &logSink{}
	c.opts["logger"] = httpwire.WithLogger(slog.New(sink))
	c.binds["live.stream"] = httpwire.BindStream("live.stream", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: changed\ndata: {}\n\n"))
		panic("the stream failed")
	}))
	api := c.mustBuild(t)
	rec := httptest.NewRecorder()
	var got any
	func() {
		defer func() { got = recover() }()
		api.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/stream", nil))
	}()
	if got != http.ErrAbortHandler {
		t.Errorf("the caller saw %v, want http.ErrAbortHandler so the cut answer reads as cut", got)
	}
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "internal_error") {
		t.Errorf("answer = %d %q, want the stream as written and nothing after it", rec.Code, rec.Body)
	}
	if !sink.has("ERROR", "panicked", "row=live.stream", "aborted=true", "panic_type=string") || strings.Contains(strings.Join(sink.all(), "\n"), "the stream failed") {
		t.Errorf("log = %q, want the panic logged at ERROR with its row and type, never its value", sink.all())
	}
}

func TestPanicErrAbortHandlerPassesThrough(t *testing.T) {
	c := newCase(t)
	sink := &logSink{}
	c.opts["logger"] = httpwire.WithLogger(slog.New(sink))
	c.binds["archive.export"] = panicking("archive.export", http.ErrAbortHandler)
	api := c.mustBuild(t)
	rec := httptest.NewRecorder()
	var got any
	func() {
		defer func() { got = recover() }()
		r := httptest.NewRequest(http.MethodPost, "/api/archive", nil)
		expectSession(r)
		api.ServeHTTP(rec, r)
	}()
	if got != http.ErrAbortHandler {
		t.Errorf("the caller saw %v, want http.ErrAbortHandler untouched", got)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("answer body = %q, want nothing written", rec.Body)
	}
	if sink.has("ERROR", "panic") {
		t.Errorf("log = %q, want an abort logged as no panic", sink.all())
	}
}

// A producer's own refusal saying nothing ran, written once a write's
// producer ran, answers internal_error, whatever request it hands the
// catalog; once a row's answer started, the refusal aborts it, so nothing
// is appended to the stream (response-ownership.md, "Codes only the binder
// answers").
func TestARefusalAfterEntryCannotSayNothingRan(t *testing.T) {
	for name, tc := range map[string]struct {
		row, method, target string
		started, nilRequest bool
	}{
		"a Raw write":                  {row: "archive.export", method: http.MethodPost, target: "/api/archive"},
		"a Raw write, a nil request":   {row: "archive.export", method: http.MethodPost, target: "/api/archive", nilRequest: true},
		"a stream after an event":      {row: "live.stream", method: http.MethodGet, target: "/api/stream", started: true},
		"a stream after an event, nil": {row: "live.stream", method: http.MethodGet, target: "/api/stream", started: true, nilRequest: true},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			cat := c.tb.Catalog
			h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.started {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = w.Write([]byte("event: changed\ndata: {}\n\n"))
					_ = http.NewResponseController(w).Flush()
				}
				if tc.nilRequest {
					r = nil
				}
				cat.WriteError(w, r, &httpwire.Error{Code: "accounts_unavailable"})
			})
			if tc.started {
				c.binds[tc.row] = httpwire.BindStream(tc.row, h)
			} else {
				c.binds[tc.row] = bindHandler(tc.row, h)
			}
			api := c.mustBuild(t)
			rec := httptest.NewRecorder()
			var got any
			func() {
				defer func() { got = recover() }()
				r := httptest.NewRequest(tc.method, tc.target, nil)
				expectSession(r)
				api.ServeHTTP(rec, r)
			}()
			if tc.started {
				if got != http.ErrAbortHandler || rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "accounts_unavailable") || strings.Contains(rec.Body.String(), "internal_error") {
					t.Errorf("caller saw %v, answer %d %q; want the stream aborted as written", got, rec.Code, rec.Body)
				}
				return
			}
			if got != nil || rec.Code != http.StatusInternalServerError || envelopeOf(t, rec).Code != "internal_error" {
				t.Errorf("caller saw %v, answer %d %q; want 500 internal_error", got, rec.Code, rec.Body)
			}
		})
	}
}
