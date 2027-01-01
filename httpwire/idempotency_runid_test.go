package httpwire_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
)

func queueFull(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
	return jobAnswer{}, &httpwire.Error{Code: "queue_full", Message: "the queue is full"}
}

// freshRunID fails t unless id is one httpserver.NewRequestID writes (32
// lowercase hex characters) and none of not.
func freshRunID(t *testing.T, id string, not ...string) {
	t.Helper()
	if len(id) != 32 || strings.Trim(id, "0123456789abcdef") != "" || slices.Contains(not, id) {
		t.Errorf("request id %q, want a fresh 32-hex id other than %q", id, not)
	}
}

// A Keyed run's request id is minted by the binder before the claim and is
// never an inbound X-Request-Id, so a caller cannot place a value in a kept
// body or make two runs share an id (replay-record "The kept answer").
func TestAKeyedRunMintsItsRequestID(t *testing.T) {
	const inbound = "inbound-marker-0001"
	t.Run("a success", func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
		send := func() *httptest.ResponseRecorder {
			return kf.do(http.MethodPost, "/api/users/register", `{"name":"ada"}`, testKey("k"), httpserver.HeaderRequestID, inbound)
		}
		first := send()
		run := first.Header().Get(httpserver.HeaderRequestID)
		freshRunID(t, run, inbound)
		if ans, ok := kf.store.lastConfirm(); !ok || ans.RunID != run {
			t.Errorf("the kept RunID %q (confirmed %v), want the answer's X-Request-Id %q", ans.RunID, ok, run)
		}
		if !kf.log.has("INFO", "row=users.register", "request_id="+run, "client_request_id="+inbound) {
			t.Errorf("log %q, want an INFO line naming the run's id beside the inbound one", kf.log.all())
		}
		again := send()
		freshRunID(t, again.Header().Get(httpserver.HeaderRequestID), inbound, run)
		if again.Code != first.Code || again.Body.String() != first.Body.String() || kf.runsOf("users.register") != 1 {
			t.Errorf("the replay answered %d %q after %d runs, want the first answer after 1", again.Code, again.Body, kf.runsOf("users.register"))
		}
	})
	t.Run("a refusal", func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
		kf.quick = queueFull
		first := kf.quickJob(testKey("r"), httpserver.HeaderRequestID, inbound)
		run := first.Header().Get(httpserver.HeaderRequestID)
		freshRunID(t, run, inbound)
		if got := envelopeOf(t, first).RequestID; got != run {
			t.Errorf("the first refusal's request_id %q, want its run's %q", got, run)
		}
		replay := kf.quickJob(testKey("r"), httpserver.HeaderRequestID, inbound)
		freshRunID(t, replay.Header().Get(httpserver.HeaderRequestID), inbound, run)
		if got := envelopeOf(t, replay).RequestID; got != run {
			t.Errorf("the replayed request_id %q, want the first run's %q", got, run)
		}
	})
	t.Run("two runs sending one inbound id", func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
		kf.quick = queueFull
		var runs []string
		for _, key := range []string{"a", "b"} {
			rec := kf.quickJob(testKey(key), httpserver.HeaderRequestID, inbound)
			ans, _ := kf.store.lastConfirm()
			if ans.RunID != rec.Header().Get(httpserver.HeaderRequestID) {
				t.Errorf("key %s: the kept RunID %q, want the answer's %q", key, ans.RunID, rec.Header().Get(httpserver.HeaderRequestID))
			}
			runs = append(runs, ans.RunID)
		}
		freshRunID(t, runs[1], inbound, runs[0])
	})
	t.Run("behind httpserver.Logging", func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
		kf.quick = queueFull
		h := httpserver.Logging(httpserver.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))(kf.api)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, kf.request(http.MethodPost, "/api/jobs/quick", `{"kind":"a","size":1}`, testKey("l"), httpserver.HeaderRequestID, inbound))
		ans, ok := kf.store.lastConfirm()
		if !ok || strings.Contains(string(ans.Body), inbound) || strings.Contains(rec.Body.String(), inbound) {
			t.Errorf("kept %q (confirmed %v), answered %q; want neither to hold the inbound id", ans.Body, ok, rec.Body)
		}
		freshRunID(t, ans.RunID, inbound)
		if got := rec.Header().Get(httpserver.HeaderRequestID); got != ans.RunID {
			t.Errorf("X-Request-Id %q, want the run's %q", got, ans.RunID)
		}
	})
	t.Run("a row that is not Keyed", func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
		// The second has each sign that an id may have.
		for _, sent := range []string{inbound, "zyxwvutsrqponmlkjihgfedcba-9876543210_ZYXWVUTSRQPONMLKJIHGFEDCBA"} {
			rec := kf.do(http.MethodGet, "/api/users", "", "", httpserver.HeaderRequestID, sent)
			if got := rec.Header().Get(httpserver.HeaderRequestID); got != sent {
				t.Errorf("answered %d with X-Request-Id %q, want the inbound %q", rec.Code, got, sent)
			}
		}
	})
}

// hostileRequestID is an X-Request-Id built to break a log line: newlines,
// quotes and a forged record, padded past 4 KiB.
var hostileRequestID = "id\n\"forged\":\"yes\"}\r\n{\"level\":\"ERROR\",\"msg\":\"forged\"" + strings.Repeat(`"q`, 2048)

// A hostile X-Request-Id is never imported, since httpserver takes an
// inbound id only of 1 to 64 letters, digits, '-' and '_': a Keyed run's
// access line stays one JSON record naming a server-minted id, which
// httpwire's INFO line carries as client_request_id beside the run's own,
// and no line carries the hostile text; the auditor's context holds a
// server-minted id too.
func TestAHostileRequestIDIsNeverImported(t *testing.T) {
	if len(hostileRequestID) < 4096 || httpserver.ValidRequestID(hostileRequestID) {
		t.Fatalf("the fixture id (%d bytes) is not hostile", len(hostileRequestID))
	}
	t.Run("a Keyed run", func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
		var buf bytes.Buffer
		logged := httpserver.Logging(httpserver.WithLogger(slog.New(slog.NewJSONHandler(&buf, nil))))(kf.api)
		rec := httptest.NewRecorder()
		logged.ServeHTTP(rec, kf.request(http.MethodPost, "/api/users/register", `{"name":"ada"}`, testKey("h"), httpserver.HeaderRequestID, hostileRequestID))
		run := rec.Header().Get(httpserver.HeaderRequestID)
		freshRunID(t, run, hostileRequestID)
		var access string
		for l := range bytes.Lines(buf.Bytes()) {
			var m map[string]any
			if err := json.Unmarshal(l, &m); err != nil {
				t.Fatalf("a log line is no JSON record (%v): %q", err, l)
			}
			if id, ok := m["request_id"].(string); ok && m["status"] != nil {
				access = id
			}
		}
		freshRunID(t, access, hostileRequestID, run)
		if !kf.log.has("INFO", "row=users.register", "request_id="+run, "client_request_id="+access) {
			t.Errorf("log %q, want the run's id beside the access line's %s as client_request_id", kf.log.all(), access)
		}
		for _, l := range append(kf.log.all(), buf.String()) {
			if strings.Contains(l, "forged") || strings.Contains(l, `"q"q`) {
				t.Errorf("a log line carries the hostile id: %.200q", l)
			}
		}
	})
	t.Run("the auditor", func(t *testing.T) {
		c, calls, rec := auditCase(t, session, notOwned)
		var seen []string
		c.opts["guard"] = httpwire.WithGuard(auditingGuard{calls: calls, rec: rec, hook: func(r *http.Request, _ *httpwire.Error) {
			seen = append(seen, httpserver.RequestIDFromContext(r.Context()))
		}})
		row(c.tb, "archive.export").RequestTypes = []string{"application/zip"}
		r := parsedBefore(request(http.MethodPost, "/api/archive/export", "PK", "Content-Type", "application/zip",
			"Cookie", "sid=s1", "Scheme", "session", httpserver.HeaderRequestID, hostileRequestID))
		c.mustBuild(t).ServeHTTP(rec, r)
		if rec.Code != http.StatusForbidden || len(seen) != 1 {
			t.Fatalf("answered %d; the auditor saw %d requests, want a 403 handed once", rec.Code, len(seen))
		}
		freshRunID(t, seen[0], hostileRequestID)
		if got := rec.Header().Get(httpserver.HeaderRequestID); got != seen[0] {
			t.Errorf("the answer's X-Request-Id %q, want the auditor's %q", got, seen[0])
		}
	})
}
