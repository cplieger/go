package httpwire_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
)

// A library fault before a row's handler is called answers internal_not_run
// (500, NoEffect), never internal_error (replay-record "No effect": "A
// failure before the run never answers internal_error, by mechanism").
func TestAFaultBeforeTheHandlerAnswersInternalNotRun(t *testing.T) {
	for name, send := range map[string]func(f *driveFixture) *httptest.ResponseRecorder{
		"WithCredential answers \"\"": func(f *driveFixture) *httptest.ResponseRecorder {
			return answer(f, request(http.MethodGet, "/api/jobs", "", hCred, "-"))
		},
		"WithOutage names another file": func(f *driveFixture) *httptest.ResponseRecorder {
			f.setOutage("bogus")
			return answer(f, request(http.MethodGet, "/api/jobs", ""))
		},
		"a mount row under an unknown outage": func(f *driveFixture) *httptest.ResponseRecorder {
			f.setOutage("bogus")
			return answer(f, request(http.MethodGet, "/api/auth/keys", ""))
		},
	} {
		t.Run(name, func(t *testing.T) {
			rec := send(newDrive(t))
			if rec.Code != http.StatusInternalServerError || codeOf(t, rec) != "internal_not_run" {
				t.Errorf("answered %d %s, want 500 internal_not_run", rec.Code, rec.Body)
			}
		})
	}
}

// After the handler is called, a fault answers internal_error, which says
// the request may have run: an unmatched error, a panic, a mount's own.
func TestAFaultAfterTheHandlerAnswersInternalError(t *testing.T) {
	for name, r := range map[string]*http.Request{
		"an unmatched error":       request(http.MethodGet, "/api/jobs", "", hHandler, "stray"),
		"a Raw handler's panic":    request(http.MethodPost, "/api/archive", "", hHandler, "panic"),
		"a stream handler's panic": request(http.MethodGet, "/api/stream", "", hHandler, "panic"),
		"a mount's own answer":     request(http.MethodGet, "/api/auth/keys", "", hMount, "internal_error"),
	} {
		t.Run(name, func(t *testing.T) {
			rec := answer(newDrive(t), r)
			if rec.Code != http.StatusInternalServerError || codeOf(t, rec) != "internal_error" {
				t.Errorf("answered %d %s, want 500 internal_error", rec.Code, rec.Body)
			}
		})
	}
}

// While the Guard runs, a code outside Guard.Codes for the row's Access
// answers internal_not_run and is logged at ERROR; a declared one passes
// (replay-record "No effect", owner ruling 4 on pass 5).
func TestAGuardAnswersOnlyItsDeclaredCodes(t *testing.T) {
	for code, want := range map[string]string{
		"maintenance":   "internal_not_run",
		"invalid_body":  "internal_not_run",
		"auth_required": "auth_required",
	} {
		t.Run(code, func(t *testing.T) {
			f := newDrive(t)
			rec := answer(f, request(http.MethodGet, "/api/jobs", "", hGuard, code))
			if codeOf(t, rec) != httpserver.ErrorCode(want) {
				t.Errorf("a guard answering %s answered %d %s, want %s", code, rec.Code, rec.Body, want)
			}
			logged := f.log.has("ERROR", "guard", code)
			if logged != (want != code) {
				t.Errorf("logged at ERROR naming the guard and %s: %v, want %v; log %q", code, logged, want != code, f.log.all())
			}
		})
	}
}

// A Keyed row whose Load panics answers internal_not_run, to the arrival
// and every waiter on its lookup, and releases the claim, so a resend runs.
func TestALookupThatPanicsRunsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newStoreGate("p")
		s := newMemStore()
		var once sync.Once
		s.setHooks(g.at, func(_ context.Context, key string) {
			if key == g.key {
				once.Do(func() { panic("load failed") })
			}
		})
		kf := newKeyed(t, httpwire.IdempotencyOptions{Store: s}, nil)
		recs := make([]*httptest.ResponseRecorder, 2)
		var wg sync.WaitGroup
		wg.Go(func() { recs[0] = kf.quickJob(testKey("p")) })
		synctest.Wait()
		wg.Go(func() { recs[1] = kf.quickJob(testKey("p")) })
		synctest.Wait()
		close(g.open)
		wg.Wait()
		for i, rec := range recs {
			if rec.Code != http.StatusInternalServerError || codeOf(t, rec) != "internal_not_run" {
				t.Errorf("request %d answered %d %s, want 500 internal_not_run", i, rec.Code, rec.Body)
			}
		}
		if kf.runsOf("jobs.quick") != 0 {
			t.Errorf("%d runs, want none", kf.runsOf("jobs.quick"))
		}
		if rec := kf.quickJob(testKey("p")); rec.Code != http.StatusOK || kf.runsOf("jobs.quick") != 1 {
			t.Errorf("the resend answered %d %s after %d runs, want one run", rec.Code, rec.Body, kf.runsOf("jobs.quick"))
		}
	})
}

// A sweep that panics ends, so the next lookup is not left waiting on it.
func TestASweepThatPanicsEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &panicStore{memStore: newMemStore()}
		kf := newKeyed(t, httpwire.IdempotencyOptions{Store: s}, nil)
		s.sweep = true
		time.Sleep(2 * time.Hour)
		if rec := kf.quickJob(testKey("s1")); rec.Code != http.StatusInternalServerError || codeOf(t, rec) != "internal_not_run" {
			t.Errorf("the request whose sweep panicked answered %d %s, want 500 internal_not_run", rec.Code, rec.Body)
		}
		s.sweep = false
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- kf.quickJob(testKey("s2")) }()
		synctest.Wait()
		select {
		case rec := <-done:
			if rec.Code != http.StatusOK {
				t.Errorf("the next request answered %d %s, want its run", rec.Code, rec.Body)
			}
		default:
			t.Fatal("the next request waits on a sweep that panicked")
		}
	})
}

// A Confirm that panics after the handler committed settles the run as
// outcome_unknown, and a resend replays the committed record.
func TestAConfirmThatPanicsAnswersOutcomeUnknown(t *testing.T) {
	s := &panicStore{memStore: newMemStore(), confirm: true}
	kf := newKeyed(t, httpwire.IdempotencyOptions{Store: s}, nil)
	first := kf.quickJob(testKey("c"))
	if first.Code != http.StatusBadGateway || codeOf(t, first) != "outcome_unknown" {
		t.Errorf("the run answered %d %s, want 502 outcome_unknown", first.Code, first.Body)
	}
	if rec := kf.quickJob(testKey("c")); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "outcome_unknown") || kf.runsOf("jobs.quick") != 1 {
		t.Errorf("the resend answered %d %s after %d runs, want the committed record and one run", rec.Code, rec.Body, kf.runsOf("jobs.quick"))
	}
}

// panicStore panics in the calls it names.
type panicStore struct {
	*memStore
	sweep, confirm bool
}

func (s *panicStore) Sweep(ctx context.Context, now time.Time) error {
	if s.sweep {
		panic("sweep failed")
	}
	return s.memStore.Sweep(ctx, now)
}

func (s *panicStore) Confirm(ctx context.Context, k httpwire.IdempotencyKey, a httpwire.KeptAnswer, insert bool, now time.Time) (httpwire.KeptAnswer, bool, error) {
	if s.confirm {
		panic("confirm failed")
	}
	return s.memStore.Confirm(ctx, k, a, insert, now)
}
