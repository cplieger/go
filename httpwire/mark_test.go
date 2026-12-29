package httpwire_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
)

// A library fault before a row's handler is called answers internal_not_run
// (500, NoEffect), never internal_error (replay-record "No effect": "A
// failure before the run never answers internal_error, by mechanism").
func TestAFaultBeforeTheHandlerAnswersInternalNotRun(t *testing.T) {
	for name, send := range map[string]func(f *driveFixture) *httptest.ResponseRecorder{
		"the guard admits a principal the row does not": func(f *driveFixture) *httptest.ResponseRecorder {
			return answer(f, request(http.MethodGet, "/api/jobs", "", hHint, "anon"))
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
// the request may have run: an unmatched error or a panic.
func TestAFaultAfterTheHandlerAnswersInternalError(t *testing.T) {
	for name, r := range map[string]*http.Request{
		"an unmatched error":       request(http.MethodGet, "/api/jobs", "", hHandler, "stray"),
		"a Raw handler's panic":    request(http.MethodPost, "/api/archive/export", "", hHandler, "panic"),
		"a stream handler's panic": request(http.MethodGet, "/api/stream", "", hHandler, "panic"),
	} {
		t.Run(name, func(t *testing.T) {
			rec := answer(newDrive(t), r)
			if rec.Code != http.StatusInternalServerError || codeOf(t, rec) != "internal_error" {
				t.Errorf("answered %d %s, want 500 internal_error", rec.Code, rec.Body)
			}
		})
	}
}

// A Keyed row whose Load panics answers internal_not_run and releases the
// claim, so a resend runs; an arrival during that lookup answers
// idempotency_in_flight.
func TestALookupThatPanicsRunsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newStoreGate("p")
		s := newMemStore()
		var once sync.Once
		s.setHook(func(ctx context.Context, key string) {
			g.at(ctx, key)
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
		for i, want := range []errcode.Code{"internal_not_run", "idempotency_in_flight"} {
			if codeOf(t, recs[i]) != want {
				t.Errorf("request %d answered %d %s, want %s", i, recs[i].Code, recs[i].Body, want)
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
	confirm bool
}

func (s *panicStore) Confirm(ctx context.Context, k httpwire.IdempotencyKey, a httpwire.KeptAnswer, insert bool) (httpwire.KeptAnswer, bool, error) {
	if s.confirm {
		panic("confirm failed")
	}
	return s.memStore.Confirm(ctx, k, a, insert)
}
