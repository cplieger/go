package httpwire_test

import (
	"context"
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
			return kf.do(http.MethodPost, "/api/users", `{"name":"ada"}`, testKey("k"), httpserver.HeaderRequestID, inbound)
		}
		first := send()
		run := first.Header().Get(httpserver.HeaderRequestID)
		freshRunID(t, run, inbound)
		if ans, ok := kf.store.lastConfirm(); !ok || ans.RunID != run {
			t.Errorf("the kept RunID %q (confirmed %v), want the answer's X-Request-Id %q", ans.RunID, ok, run)
		}
		if !kf.log.has("INFO", "row=users.register", "request_id="+run, "inbound_request_id="+inbound) {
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
		rec := kf.do(http.MethodGet, "/api/users", "", "", httpserver.HeaderRequestID, inbound)
		if got := rec.Header().Get(httpserver.HeaderRequestID); got != inbound {
			t.Errorf("answered %d with X-Request-Id %q, want the inbound %q", rec.Code, got, inbound)
		}
	})
}
