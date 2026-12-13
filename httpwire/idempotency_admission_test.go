package httpwire_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/httpwire"
)

// storeGate blocks the store calls on one key until open is closed, counting
// the calls that reached it.
type storeGate struct {
	open chan struct{}
	key  string
	mu   sync.Mutex
	hits int
}

func newStoreGate(key string) *storeGate {
	return &storeGate{key: strings.Trim(testKey(key), `"`), open: make(chan struct{})}
}

func (g *storeGate) at(_ context.Context, key string) {
	if key != g.key {
		return
	}
	g.mu.Lock()
	g.hits++
	first := g.hits == 1
	g.mu.Unlock()
	if first {
		<-g.open
	}
}

func (g *storeGate) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.hits
}

// A failed or stalled lookup answers store_unavailable (503), runs nothing
// and releases the (row, key): the next request on it runs once the store
// answers (replay-record "Admission", the lookup).
func TestALookupTheStoreCannotAnswerRunsNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		load  error
		stall bool
	}{
		"Load fails":            {load: errors.New("disk gone")},
		"Load outlasts its 10s": {stall: true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := &faultStore{memStore: newMemStore(), load: tc.load}
				if tc.stall {
					s.setHook(func(ctx context.Context, _ string) { <-ctx.Done() })
				}
				kf := newKeyed(t, httpwire.IdempotencyOptions{Store: s}, nil)
				start := time.Now()
				rec := kf.quickJob(testKey("u"))
				if rec.Code != http.StatusServiceUnavailable || codeOf(t, rec) != "store_unavailable" || kf.runsOf("jobs.quick") != 0 {
					t.Errorf("answered %d %s after %d runs, want 503 store_unavailable and no run", rec.Code, rec.Body, kf.runsOf("jobs.quick"))
				}
				if tc.stall && time.Since(start) != 10*time.Second {
					t.Errorf("the stalled lookup answered after %v, want storeTimeout, 10s", time.Since(start))
				}
				if !kf.log.has("ERROR", "row=jobs.quick") {
					t.Errorf("log %q, want an ERROR line naming the row", kf.log.all())
				}
				s.load = nil
				s.setHook(nil)
				if rec := kf.quickJob(testKey("u")); rec.Code != http.StatusOK || kf.runsOf("jobs.quick") != 1 {
					t.Errorf("once the store answers, %d %s after %d runs, want the key's one run", rec.Code, rec.Body, kf.runsOf("jobs.quick"))
				}
			})
		})
	}
}

// A record under another credential answers idempotency_credential_changed
// (409) and runs nothing, while the holder's own resend replays; past its
// Expires the key runs as new (replay-record "Admission", "Tests"
// "Admission").
func TestAKeyHeldUnderAnotherCredential(t *testing.T) {
	a, b := asCredential("s:a"), asCredential("s:b")
	changed := func(t *testing.T, rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != http.StatusConflict || codeOf(t, rec) != "idempotency_credential_changed" {
			t.Errorf("another credential answered %d %s, want 409 idempotency_credential_changed", rec.Code, rec.Body)
		}
	}
	t.Run("a record", func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
		first := kf.quickJob(testKey("r"), a...)
		changed(t, kf.quickJob(testKey("r"), b...))
		if rec := kf.quickJob(testKey("r"), a...); rec.Code != http.StatusOK || rec.Body.String() != first.Body.String() {
			t.Errorf("the holder's resend answered %d %s, want its replay %s", rec.Code, rec.Body, first.Body)
		}
		if kf.runsOf("jobs.quick") != 1 {
			t.Errorf("%d runs, want one", kf.runsOf("jobs.quick"))
		}
	})
	t.Run("a record past Expires runs as new", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
			kf.quickJob(testKey("r"), a...)
			time.Sleep(time.Hour)
			if rec := kf.quickJob(testKey("r"), b...); rec.Code != http.StatusOK || kf.runsOf("jobs.quick") != 2 {
				t.Errorf("another credential past Expires answered %d %s after %d runs, want its own run", rec.Code, rec.Body, kf.runsOf("jobs.quick"))
			}
		})
	})
}
