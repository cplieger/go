package httpwire_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/httpwire"
)

const quickOne = "{\"id\":\"one\",\"pad\":\"\"}\n"

// blockedClaimant starts a jobs.quick request under key "j" whose run
// waits for release, and answers once it is in flight.
func blockedClaimant(t *testing.T, kf *keyedFixture) (release chan struct{}, answer func() *httptest.ResponseRecorder) {
	t.Helper()
	release = make(chan struct{})
	kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
		<-release
		return jobAnswer{ID: "one"}, nil
	}
	var rec *httptest.ResponseRecorder
	done := make(chan struct{})
	go func() {
		defer close(done)
		rec = kf.quickJob(testKey("j"))
	}()
	synctest.Wait()
	if kf.runsOf("jobs.quick") != 1 {
		t.Fatalf("%d runs in flight, want 1", kf.runsOf("jobs.quick"))
	}
	return release, func() *httptest.ResponseRecorder { <-done; return rec }
}

func TestJoinWaitsForTheRunInFlight_Concurrent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
		release, first := blockedClaimant(t, kf)
		recs := make([]*httptest.ResponseRecorder, 5)
		var wg sync.WaitGroup
		for i := range recs {
			wg.Go(func() { recs[i] = kf.quickJob(testKey("j")) })
		}
		synctest.Wait()
		if kf.runsOf("jobs.quick") != 1 || kf.holdCount() != 5 {
			t.Fatalf("%d runs and %d held waiters, want one run and every waiter held", kf.runsOf("jobs.quick"), kf.holdCount())
		}
		if rec := kf.do(http.MethodPost, "/api/jobs/quick", `{"kind":"b","size":1}`, testKey("j")); codeOf(t, rec) != "idempotency_key_reused" {
			t.Errorf("another body under the key in flight answered %d %s, want idempotency_key_reused at once", rec.Code, rec.Body)
		}
		close(release)
		wg.Wait()
		for i, rec := range append(recs, first()) {
			if rec.Code != http.StatusOK || rec.Body.String() != quickOne {
				t.Errorf("request %d answered %d %q, want the run's answer", i, rec.Code, rec.Body)
			}
		}
		if kf.runsOf("jobs.quick") != 1 {
			t.Errorf("%d runs, want 1", kf.runsOf("jobs.quick"))
		}
		joined := 0
		for _, e := range kf.outcomes() {
			if e == (httpwire.IdempotencyEvent{Row: "jobs.quick", Outcome: httpwire.OutcomeJoined}) {
				joined++
			}
		}
		if joined != 5 {
			t.Errorf("observer saw %+v, want five joins", kf.outcomes())
		}
	})
}

func TestJoinWaiterPastItsDeadlineAnswersInFlight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
		release, first := blockedClaimant(t, kf)
		start := time.Now()
		rec := kf.quickJob(testKey("j"))
		if rec.Code != http.StatusConflict || codeOf(t, rec) != "idempotency_in_flight" || envelopeOf(t, rec).RetryAfterMS != 1 || rec.Header().Get("Retry-After") != "1" {
			t.Errorf("waiter answered %d %s Retry-After %q, want 409 idempotency_in_flight with retry_after_ms 1, the floor once the first run's deadline has passed", rec.Code, rec.Body, rec.Header().Get("Retry-After"))
		}
		if waited := time.Since(start); waited != 2*time.Minute {
			t.Errorf("the waiter waited %v, want the 2 minute row deadline", waited)
		}
		close(release)
		if got := first(); got.Code != http.StatusOK || kf.runsOf("jobs.quick") != 1 {
			t.Errorf("claimant answered %d after %d runs", got.Code, kf.runsOf("jobs.quick"))
		}
	})
}

func TestInFlightCarriesRetryAfter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
		release := make(chan struct{})
		kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
			<-release
			return jobAnswer{ID: "one"}, nil
		}
		ctx := context.WithValue(t.Context(), http.ServerContextKey, &http.Server{WriteTimeout: 4 * time.Minute})
		first := httptest.NewRecorder()
		var wg sync.WaitGroup
		wg.Go(func() {
			kf.api.ServeHTTP(first, kf.request(http.MethodPost, "/api/jobs/quick", `{"kind":"a","size":1}`, testKey("j")).WithContext(ctx))
		})
		defer wg.Wait()
		defer close(release)
		time.Sleep(20 * time.Second)
		// The first run's budget is its server's 4 minute WriteTimeout, ending
		// at 240 s; the waiter's 2 minute default ends at 140 s.
		rec := kf.quickJob(testKey("j"))
		if rec.Code != http.StatusConflict || codeOf(t, rec) != "idempotency_in_flight" || envelopeOf(t, rec).RetryAfterMS != 100_000 || rec.Header().Get("Retry-After") != "100" {
			t.Errorf("waiter answered %d %s Retry-After %q, want idempotency_in_flight with retry_after_ms 100000", rec.Code, rec.Body, rec.Header().Get("Retry-After"))
		}
	})
}

func TestJoinWaiterOverTheHoldCapAnswersHeldLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
		release, first := blockedClaimant(t, kf)
		kf.mu.Lock()
		kf.refuse = true
		kf.mu.Unlock()
		rec := kf.quickJob(testKey("j"))
		if rec.Code != http.StatusTooManyRequests || codeOf(t, rec) != "held_limit" {
			t.Errorf("waiter answered %d %s, want held_limit at once", rec.Code, rec.Body)
		}
		close(release)
		if got := first(); got.Code != http.StatusOK || kf.runsOf("jobs.quick") != 1 {
			t.Errorf("claimant answered %d after %d runs", got.Code, kf.runsOf("jobs.quick"))
		}
	})
}

func TestJoinPastTheHoldCapAnswersHeldLimitAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
		kf.mu.Lock()
		kf.holdCap = 8
		kf.mu.Unlock()
		release, first := blockedClaimant(t, kf)
		recs := make([]*httptest.ResponseRecorder, 8)
		var wg sync.WaitGroup
		for i := range recs {
			wg.Go(func() { recs[i] = kf.quickJob(testKey("j")) })
		}
		synctest.Wait()
		start := time.Now()
		rec := kf.quickJob(testKey("j"))
		if rec.Code != http.StatusTooManyRequests || codeOf(t, rec) != "held_limit" || rec.Header().Get("Retry-After") != "5" {
			t.Errorf("the ninth waiter answered %d %s Retry-After %q, want 429 held_limit with Retry-After 5", rec.Code, rec.Body, rec.Header().Get("Retry-After"))
		}
		if waited := time.Since(start); waited != 0 {
			t.Errorf("the ninth waiter waited %v, want an answer at once", waited)
		}
		close(release)
		wg.Wait()
		for i, rec := range append(recs, first()) {
			if rec.Code != http.StatusOK || rec.Body.String() != quickOne {
				t.Errorf("request %d answered %d %q, want the run's answer", i, rec.Code, rec.Body)
			}
		}
		if kf.runsOf("jobs.quick") != 1 {
			t.Errorf("%d runs, want 1", kf.runsOf("jobs.quick"))
		}
	})
}

func TestJoinWaiterWhoseClientLeftAnswersNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
		release, first := blockedClaimant(t, kf)
		ctx, cancel := context.WithCancel(t.Context())
		rec := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			defer close(done)
			kf.api.ServeHTTP(rec, kf.request(http.MethodPost, "/api/jobs/quick", `{"kind":"a","size":1}`, testKey("j")).WithContext(ctx))
		}()
		synctest.Wait()
		cancel()
		<-done
		if rec.Body.Len() != 0 || rec.Header().Get("Content-Type") != "" {
			t.Errorf("a waiter whose client left wrote %q", rec.Body)
		}
		close(release)
		if got := first(); got.Code != http.StatusOK || kf.runsOf("jobs.quick") != 1 {
			t.Errorf("claimant answered %d after %d runs", got.Code, kf.runsOf("jobs.quick"))
		}
	})
}

// A claimant whose client left settles with no record, so its waiter gets
// outcome_unknown and never runs the handler again.
func TestJoinAfterADroppedClaimantGetsItsOutcome(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
		kf.quick = func(ctx context.Context, _ httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
			if kf.runsOf("jobs.quick") == 1 {
				<-ctx.Done()
				return jobAnswer{}, ctx.Err()
			}
			return jobAnswer{ID: "one"}, nil
		}
		ctx, cancel := context.WithCancel(t.Context())
		go kf.api.ServeHTTP(httptest.NewRecorder(), kf.request(http.MethodPost, "/api/jobs/quick", `{"kind":"a","size":1}`, testKey("j")).WithContext(ctx))
		synctest.Wait()
		var waiter *httptest.ResponseRecorder
		done := make(chan struct{})
		go func() {
			defer close(done)
			waiter = kf.quickJob(testKey("j"))
		}()
		synctest.Wait()
		if kf.runsOf("jobs.quick") != 1 || kf.holdCount() != 1 {
			t.Fatalf("%d runs and %d held, want the second request waiting on the first", kf.runsOf("jobs.quick"), kf.holdCount())
		}
		cancel()
		<-done
		if codeOf(t, waiter) != "outcome_unknown" || kf.runsOf("jobs.quick") != 1 {
			t.Errorf("waiter answered %d %q after %d runs, want outcome_unknown after 1", waiter.Code, waiter.Body, kf.runsOf("jobs.quick"))
		}
	})
}

func TestKeyedHandlerContextEndsAtTheRowDeadline(t *testing.T) {
	for name, tc := range map[string]struct {
		ctx  func(context.Context) (context.Context, context.CancelFunc)
		want time.Duration
	}{
		"by default": {func(ctx context.Context) (context.Context, context.CancelFunc) { return ctx, func() {} }, 2 * time.Minute},
		"the server's WriteTimeout": {func(ctx context.Context) (context.Context, context.CancelFunc) {
			return context.WithValue(ctx, http.ServerContextKey, &http.Server{WriteTimeout: 30 * time.Second}), func() {}
		}, 30 * time.Second},
		"a route deadline": {func(ctx context.Context) (context.Context, context.CancelFunc) {
			return context.WithTimeout(ctx, 10*time.Second)
		}, 10 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
				var left time.Duration
				kf.quick = func(ctx context.Context, _ httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
					start := time.Now()
					<-ctx.Done()
					left = time.Since(start)
					return jobAnswer{ID: "late"}, nil
				}
				ctx, cancel := tc.ctx(t.Context())
				defer cancel()
				rec := httptest.NewRecorder()
				kf.api.ServeHTTP(rec, kf.request(http.MethodPost, "/api/jobs/quick", `{"kind":"a","size":1}`, testKey("d")).WithContext(ctx))
				if left != tc.want {
					t.Errorf("the handler's context ended after %v, want %v", left, tc.want)
				}
			})
		})
	}
}

func TestCommitAfterTheDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
		kf.quick = func(ctx context.Context, c httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
			<-ctx.Done()
			if c.Body.Kind == "rollback" {
				return jobAnswer{}, ctx.Err()
			}
			return jobAnswer{ID: "late"}, nil
		}
		job := func(kind string) *httptest.ResponseRecorder {
			return kf.do(http.MethodPost, "/api/jobs/quick", `{"kind":"`+kind+`","size":1}`, testKey(kind))
		}
		first := job("commit")
		if rec := job("commit"); first.Code != http.StatusOK || rec.Body.String() != first.Body.String() || kf.runsOf("jobs.quick") != 1 {
			t.Errorf("a success: first %d, resend %d %q after %d runs, want the committed answer replayed", first.Code, rec.Code, rec.Body, kf.runsOf("jobs.quick"))
		}
		job("rollback")
		if rec := job("rollback"); codeOf(t, rec) != "outcome_unknown" || kf.runsOf("jobs.quick") != 2 {
			t.Errorf("an error after the context ended: resend %q after %d runs, want outcome_unknown and no second run", codeOf(t, rec), kf.runsOf("jobs.quick"))
		}
	})
}

// Once a run's client left, the binder cannot write the handler's answer
// into the capture, so whatever the handler returns, with no record of its
// own the run holds the slot and a resend answers outcome_unknown.
func TestARunWhoseClientLeftHoldsTheSlot(t *testing.T) {
	cases := map[string]func(ctx context.Context) error{
		"a library code": func(context.Context) error {
			return &httpwire.Error{Code: "outcome_unknown", Message: "the write was sent"}
		},
		"a union code of its own":  func(context.Context) error { return &httpwire.Error{Code: "queue_full", Message: "the queue is full"} },
		"the context's own error":  func(ctx context.Context) error { return ctx.Err() },
		"a success with no record": func(context.Context) error { return nil },
	}
	for name, answer := range cases {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
				kf.noCommit = true
				leave := make(chan struct{})
				kf.quick = func(ctx context.Context, _ httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
					close(leave)
					<-ctx.Done()
					return jobAnswer{ID: "late"}, answer(ctx)
				}
				ctx, cancel := context.WithCancel(t.Context())
				go func() {
					<-leave
					cancel()
				}()
				kf.api.ServeHTTP(httptest.NewRecorder(), kf.request(http.MethodPost, "/api/jobs/quick", `{"kind":"a","size":1}`, testKey("k")).WithContext(ctx))
				rec := kf.quickJob(testKey("k"))
				if got := codeOf(t, rec); got != "outcome_unknown" || kf.runsOf("jobs.quick") != 1 {
					t.Errorf("resend answered %d %q after %d runs, want outcome_unknown after 1", rec.Code, got, kf.runsOf("jobs.quick"))
				}
			})
		})
	}
}
