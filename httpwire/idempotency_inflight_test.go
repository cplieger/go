package httpwire_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
)

const quickOne = "{\"id\":\"one\",\"pad\":\"\"}\n"

// inFlight checks rec is idempotency_in_flight, answered in the slot stage,
// carrying the remaining budget wantMS in retry_after_ms and Retry-After.
func inFlight(t *testing.T, rec *httptest.ResponseRecorder, wantMS int64) {
	t.Helper()
	ra := strconv.FormatInt((wantMS+999)/1000, 10)
	if rec.Code != http.StatusConflict || codeOf(t, rec) != "idempotency_in_flight" || envelopeOf(t, rec).RetryAfterMS != wantMS || rec.Header().Get("Retry-After") != ra {
		t.Errorf("answered %d %s Retry-After %q, want 409 idempotency_in_flight with retry_after_ms %d and Retry-After %s", rec.Code, rec.Body, rec.Header().Get("Retry-After"), wantMS, ra)
	}
}

// An arrival meeting a claim on its (row, key) answers idempotency_in_flight
// at once, with the claim's remaining budget, whatever its body or
// credential, and runs nothing; the claim's own run answers once
// (replay-record "Admission", "Tests" "Admission").
func TestAnArrivalOnAClaimAnswersInFlight_Concurrent(t *testing.T) {
	for name, tc := range map[string]struct {
		server *http.Server // the claimant's, setting its run's budget
		body   string
		header []string
		wantMS int64
	}{
		"the same request":            {body: `{"kind":"a","size":1}`, wantMS: 100_000},
		"another body":                {body: `{"kind":"b","size":1}`, wantMS: 100_000},
		"another credential":          {body: `{"kind":"a","size":1}`, header: asCredential("s:b"), wantMS: 100_000},
		"a claimant's WriteTimeout":   {server: &http.Server{WriteTimeout: 4 * time.Minute}, body: `{"kind":"a","size":1}`, wantMS: 220_000},
		"a claim past its own budget": {server: &http.Server{WriteTimeout: 10 * time.Second}, body: `{"kind":"a","size":1}`, wantMS: 1},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
				release := make(chan struct{})
				kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
					<-release
					return jobAnswer{ID: "one"}, nil
				}
				ctx := t.Context()
				if tc.server != nil {
					ctx = context.WithValue(ctx, http.ServerContextKey, tc.server)
				}
				first := httptest.NewRecorder()
				var wg sync.WaitGroup
				wg.Go(func() {
					kf.api.ServeHTTP(first, gated(kf.request(http.MethodPost, "/api/jobs/quick", `{"kind":"a","size":1}`, testKey("j")).WithContext(ctx)))
				})
				time.Sleep(20 * time.Second)
				start := time.Now()
				inFlight(t, kf.do(http.MethodPost, "/api/jobs/quick", tc.body, testKey("j"), tc.header...), tc.wantMS)
				if waited := time.Since(start); waited != 0 {
					t.Errorf("the arrival waited %v, want an answer at once", waited)
				}
				close(release)
				wg.Wait()
				if tc.server == nil {
					if rec := kf.quickJob(testKey("j")); first.Code != http.StatusOK || rec.Body.String() != first.Body.String() {
						t.Errorf("the claimant answered %d %q and a resend %q, want its run's answer replayed", first.Code, first.Body, rec.Body)
					}
				}
				if kf.runsOf("jobs.quick") != 1 {
					t.Errorf("%d runs, want 1", kf.runsOf("jobs.quick"))
				}
			})
		})
	}
}

// The claim spans the lookup: an arrival while the key's record is being
// read answers idempotency_in_flight and makes no read of its own.
func TestAnArrivalDuringALookupAnswersInFlight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newStoreGate("l")
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
		kf.store.setHook(g.at)
		var first *httptest.ResponseRecorder
		var wg sync.WaitGroup
		wg.Go(func() { first = kf.quickJob(testKey("l")) })
		synctest.Wait()
		inFlight(t, kf.quickJob(testKey("l")), 120_000)
		close(g.open)
		wg.Wait()
		if first.Code != http.StatusOK || g.count() != 1 || kf.runsOf("jobs.quick") != 1 {
			t.Errorf("the claimant answered %d after %d lookups and %d runs, want 200 after one of each", first.Code, g.count(), kf.runsOf("jobs.quick"))
		}
	})
}

// A Keyed request is counted from arrival until its answer's write
// returns, per credential and overall; an arrival past either cap answers
// idempotency_store_full before any read, and a request answered frees its
// count (replay-record "The kept answer", "Tests" "Admission" and "Count
// release").
func TestTheCountCapsKeyedRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
		httpwire.SetKeyedCaps(kf.api, 2, 3)
		release := make(chan struct{})
		var mu sync.Mutex
		gated := true
		kf.quick = func(_ context.Context, c httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
			mu.Lock()
			g := gated
			mu.Unlock()
			if g {
				<-release
			}
			return jobAnswer{ID: c.Body.Kind}, nil
		}
		full := func(name string, send func() *httptest.ResponseRecorder) {
			t.Helper()
			loads := kf.store.loadCount()
			rec := send()
			if rec.Code != http.StatusServiceUnavailable || codeOf(t, rec) != "idempotency_store_full" || rec.Header().Get("Retry-After") != "60" {
				t.Errorf("%s answered %d %s Retry-After %q, want 503 idempotency_store_full, Retry-After 60", name, rec.Code, rec.Body, rec.Header().Get("Retry-After"))
			}
			if l := kf.store.loadCount(); l != loads {
				t.Errorf("%s made %d Loads, want none", name, l-loads)
			}
		}
		a, b := asCredential("s:a"), asCredential("s:b")
		var wg sync.WaitGroup
		wg.Go(func() { kf.quickJob(testKey("a1"), a...) })
		synctest.Wait()
		inFlight(t, kf.quickJob(testKey("a1"), a...), 120_000)
		wg.Go(func() { kf.quickJob(testKey("a2"), a...) })
		synctest.Wait()
		full("a third key under one credential", func() *httptest.ResponseRecorder { return kf.quickJob(testKey("a3"), a...) })
		wg.Go(func() { kf.quickJob(testKey("b1"), b...) })
		synctest.Wait()
		full("a fourth request overall", func() *httptest.ResponseRecorder { return kf.quickJob(testKey("c1"), asCredential("s:c")...) })
		if kf.runsOf("jobs.quick") != 3 {
			t.Errorf("%d runs in flight, want 3", kf.runsOf("jobs.quick"))
		}
		mu.Lock()
		gated = false
		mu.Unlock()
		close(release)
		wg.Wait()
		for i := range 5 {
			if rec := kf.quickJob(testKey("seq"+strconv.Itoa(i)), a...); rec.Code != http.StatusOK {
				t.Errorf("sequential key %d answered %d %s, want its run", i, rec.Code, rec.Body)
			}
		}
	})
}

// Every exit returns its request's count once its answer is written: at a
// cap of one per credential, an unrelated key under the same credential
// then gets past the cap (replay-record "Tests" "Count release").
func TestEveryExitReturnsItsCount(t *testing.T) {
	queueFull := func(kf *keyedFixture) {
		kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
			return jobAnswer{}, &httpwire.Error{Code: "queue_full", Message: "the queue is full"}
		}
	}
	for name, tc := range map[string]struct {
		opts  func() httpwire.IdempotencyOptions
		edit  func(*httpwire.Table)
		setup func(*keyedFixture)
		send  func(*keyedFixture) *httptest.ResponseRecorder
		want  errcode.Code
	}{
		"a success": {want: ""},
		"a replay":  {setup: func(kf *keyedFixture) { kf.quickJob(testKey("x")) }, want: ""},
		"a reused key": {setup: func(kf *keyedFixture) { kf.quickJob(testKey("x")) }, send: func(kf *keyedFixture) *httptest.ResponseRecorder {
			return kf.do(http.MethodPost, "/api/jobs/quick", `{"kind":"b","size":1}`, testKey("x"))
		}, want: "idempotency_key_reused"},
		"another credential's record": {setup: func(kf *keyedFixture) { kf.quickJob(testKey("x"), asCredential("s:b")...) }, want: "idempotency_credential_changed"},
		"a store error": {opts: func() httpwire.IdempotencyOptions {
			return httpwire.IdempotencyOptions{Store: &faultStore{memStore: newMemStore(), load: errors.New("disk gone")}}
		}, want: "store_unavailable"},
		"a stalled lookup": {setup: func(kf *keyedFixture) {
			kf.store.setHook(func(ctx context.Context, key string) {
				if key == strings.Trim(testKey("x"), `"`) {
					<-ctx.Done()
				}
			})
		}, want: "store_unavailable"},
		"a kept refusal": {setup: queueFull, want: "queue_full"},
		"an effectful refusal": {edit: partialJobs, setup: func(kf *keyedFixture) {
			kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
				return jobAnswer{}, &httpwire.Error{Code: "job_partial", Message: "half the job ran"}
			}
		}, want: "outcome_unknown"},
		"a returned library code": {setup: func(kf *keyedFixture) {
			kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
				return jobAnswer{}, &httpwire.Error{Code: "idempotency_in_flight", Message: "another job runs"}
			}
		}, want: "outcome_unknown"},
		"a handler's store_unavailable": {setup: func(kf *keyedFixture) {
			kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
				return jobAnswer{}, &httpwire.Error{Code: "store_unavailable", Message: "the queue's store is closed"}
			}
		}, want: "store_unavailable"},
		"a panic": {setup: func(kf *keyedFixture) {
			kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) { panic("boom") }
		}, want: "outcome_unknown"},
		"a capture past MaxAnswer": {opts: func() httpwire.IdempotencyOptions { return httpwire.IdempotencyOptions{MaxAnswer: kib} }, setup: func(kf *keyedFixture) {
			kf.noCommit = true
			padded(kf, 2*kib)
		}, want: "outcome_unknown"},
		"a Confirm error": {opts: func() httpwire.IdempotencyOptions {
			return httpwire.IdempotencyOptions{Store: &faultStore{memStore: newMemStore(), confirm: errors.New("disk full")}}
		}, want: "outcome_unknown"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var opts httpwire.IdempotencyOptions
				if tc.opts != nil {
					opts = tc.opts()
				}
				kf := newKeyed(t, opts, tc.edit)
				if tc.setup != nil {
					tc.setup(kf)
				}
				httpwire.SetKeyedCaps(kf.api, 1, 10_000)
				send := tc.send
				if send == nil {
					send = func(kf *keyedFixture) *httptest.ResponseRecorder { return kf.quickJob(testKey("x")) }
				}
				if rec := send(kf); codeOf(t, rec) != tc.want {
					t.Errorf("the exit answered %d %s, want %q", rec.Code, rec.Body, tc.want)
				}
				if rec := kf.quickJob(testKey("y")); codeOf(t, rec) == "idempotency_store_full" {
					t.Errorf("an unrelated key then answered %s, want the exit's count returned", rec.Body)
				}
			})
		})
	}
	t.Run("an arrival on another credential's claim", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
			httpwire.SetKeyedCaps(kf.api, 1, 10_000)
			release := make(chan struct{})
			kf.quick = func(_ context.Context, c httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
				if c.Body.Kind == "a" {
					<-release
				}
				return jobAnswer{ID: c.Body.Kind}, nil
			}
			var wg sync.WaitGroup
			wg.Go(func() { kf.quickJob(testKey("x")) })
			synctest.Wait()
			b := asCredential("s:b")
			inFlight(t, kf.quickJob(testKey("x"), b...), 120_000)
			if rec := kf.do(http.MethodPost, "/api/jobs/quick", `{"kind":"b","size":1}`, testKey("y"), b...); rec.Code != http.StatusOK {
				t.Errorf("an unrelated key then answered %d %s, want its run", rec.Code, rec.Body)
			}
			close(release)
			wg.Wait()
		})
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
				kf.api.ServeHTTP(rec, gated(kf.request(http.MethodPost, "/api/jobs/quick", `{"kind":"a","size":1}`, testKey("d")).WithContext(ctx)))
				if left != tc.want {
					t.Errorf("the handler's context ended after %v, want %v", left, tc.want)
				}
			})
		})
	}
}

// A run that commits after its context ended replays its record; one that
// rolls back answers outcome_unknown, and its resend runs once more
// (replay-record "Admission and settlement", a resend after
// outcome_unknown).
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
		if rec := job("rollback"); codeOf(t, rec) != "outcome_unknown" {
			t.Errorf("an error after the context ended answered %q, want outcome_unknown", codeOf(t, rec))
		}
		if job("rollback"); kf.runsOf("jobs.quick") != 3 {
			t.Errorf("%d runs after a resend of the rolled-back run, want it run once more", kf.runsOf("jobs.quick"))
		}
	})
}

// Once a run's client left, the binder cannot write the handler's answer
// into the capture, so whatever the handler returns, with no record of its
// own the run commits nothing and a resend runs once more.
func TestARunWhoseClientLeftCommitsNothing(t *testing.T) {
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
					if kf.runsOf("jobs.quick") > 1 {
						return jobAnswer{ID: "again"}, nil
					}
					close(leave)
					<-ctx.Done()
					return jobAnswer{ID: "late"}, answer(ctx)
				}
				ctx, cancel := context.WithCancel(t.Context())
				go func() {
					<-leave
					cancel()
				}()
				left := httptest.NewRecorder()
				kf.api.ServeHTTP(left, gated(kf.request(http.MethodPost, "/api/jobs/quick", `{"kind":"a","size":1}`, testKey("k")).WithContext(ctx)))
				if strings.Contains(left.Body.String(), "late") {
					t.Errorf("the run whose client left answered %q", left.Body)
				}
				kf.quickJob(testKey("k"))
				if kf.store.loadCount() != 2 || kf.runsOf("jobs.quick") != 2 {
					t.Errorf("%d lookups and %d runs, want the resend to find no record and run", kf.store.loadCount(), kf.runsOf("jobs.quick"))
				}
			})
		})
	}
}
