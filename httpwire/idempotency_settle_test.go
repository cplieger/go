package httpwire_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
)

func TestASuccessWithNoRecordIsAnUnknownOutcome(t *testing.T) {
	kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
	kf.noCommit = true
	first := kf.quickJob(testKey("n"))
	again := kf.quickJob(testKey("n"))
	if first.Code != http.StatusBadGateway || codeOf(t, first) != "outcome_unknown" {
		t.Errorf("the run answered %d %q, want 502 outcome_unknown", first.Code, first.Body)
	}
	if codeOf(t, again) != "outcome_unknown" || kf.runsOf("jobs.quick") != 2 {
		t.Errorf("a resend answered %q after %d runs, want it run once more, committing nothing again", codeOf(t, again), kf.runsOf("jobs.quick"))
	}
	if !kf.log.has("ERROR", "httpwire.idempotency.success_unrecorded") {
		t.Errorf("logs %q lack the success without a record", kf.log.all())
	}
}

func TestACommittedSuccessAnswersTheRecord(t *testing.T) {
	kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
	kf.quick = func(ctx context.Context, _ httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
		keepJSON(ctx, kf.commit, jobAnswer{ID: "kept"}, nil)
		return jobAnswer{ID: "returned"}, nil
	}
	kf.noCommit = true
	const want = "{\"id\":\"kept\",\"pad\":\"\"}\n"
	first := kf.quickJob(testKey("c"))
	again := kf.quickJob(testKey("c"))
	if first.Code != http.StatusOK || first.Body.String() != want {
		t.Errorf("the run answered %d %q, want the committed record %q", first.Code, first.Body, want)
	}
	if again.Body.String() != want || kf.runsOf("jobs.quick") != 1 {
		t.Errorf("a resend answered %q after %d runs, want the record replayed after 1", again.Body, kf.runsOf("jobs.quick"))
	}
	if !kf.log.has("ERROR", "httpwire.idempotency.record_differs") {
		t.Errorf("logs %q lack the record differing from the handler's answer", kf.log.all())
	}
}

func TestAKeptRefusalIsConfirmedBeforeItIsSent(t *testing.T) {
	s := newMemStore()
	kf := newKeyed(t, httpwire.IdempotencyOptions{Store: s}, nil)
	kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
		return jobAnswer{}, &httpwire.Error{Code: "queue_full", Message: "the queue is full"}
	}
	first := kf.quickJob(testKey("f"))
	if codeOf(t, first) != "queue_full" {
		t.Fatalf("the run answered %q, want queue_full", first.Body)
	}
	if ans, ok := s.lastConfirm(); !ok || ans.Code != "queue_full" {
		t.Errorf("Confirm was handed %+v, want the queue_full refusal to insert", ans)
	}
	restarted := newKeyed(t, httpwire.IdempotencyOptions{Store: s.again()}, nil)
	rec := restarted.quickJob(testKey("f"))
	if rec.Body.String() != first.Body.String() || restarted.runsOf("jobs.quick") != 0 {
		t.Errorf("after a restart a resend answered %q after %d runs, want %q replayed with no run", rec.Body, restarted.runsOf("jobs.quick"), first.Body)
	}
}

// Each case settles with no record this run wrote, so the run answers
// outcome_unknown, and a resend is an ordinary arrival: it meets the record
// the store holds, or runs once more (replay-record "Admission and
// settlement").
func TestSettlementWithNoOwnRecordIsAnUnknownOutcome(t *testing.T) {
	committed := func(edit func(*httpwire.KeptAnswer)) func(*keyedFixture) {
		return func(kf *keyedFixture) {
			kf.noCommit = true
			kf.quick = func(ctx context.Context, _ httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
				c, _ := httpwire.Idempotency(ctx)
				ans, _, _ := httpwire.KeepAnswer(ctx, jobAnswer{ID: "kept"}, nil)
				edit(&ans)
				kf.store.put(c.Key, ans)
				return jobAnswer{ID: "kept"}, nil
			}
		}
	}
	for name, tc := range map[string]struct {
		opts  httpwire.IdempotencyOptions
		edit  func(*keyedFixture)
		again errcode.Code // what the resend answers, "" for a success
		runs  int          // the runs after the resend
	}{
		"Confirm fails": {opts: httpwire.IdempotencyOptions{Store: &faultStore{memStore: newMemStore(), confirm: errors.New("disk full")}}, edit: func(kf *keyedFixture) {
			kf.noCommit = true
		}, again: "outcome_unknown", runs: 2},
		"an error matching no code": {edit: func(kf *keyedFixture) {
			kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
				return jobAnswer{}, errors.New("the queue's file is locked")
			}
		}, again: "outcome_unknown", runs: 2},
		"a returned library code": {edit: func(kf *keyedFixture) {
			kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
				return jobAnswer{}, &httpwire.Error{Code: "idempotency_in_flight", Message: "another job runs"}
			}
		}, again: "outcome_unknown", runs: 2},
		"a returned guard code": {edit: func(kf *keyedFixture) {
			kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
				return jobAnswer{}, &httpwire.Error{Code: "auth_required", Message: "the session ended"}
			}
		}, again: "outcome_unknown", runs: 2},
		"a panic before commit": {edit: func(kf *keyedFixture) {
			kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) { panic("boom") }
		}, again: "outcome_unknown", runs: 2},
		"a capture past MaxAnswer": {opts: httpwire.IdempotencyOptions{MaxAnswer: kib}, edit: func(kf *keyedFixture) {
			kf.noCommit = true
			padded(kf, 2*kib)
		}, again: "outcome_unknown", runs: 2},
		"a second KeepAnswer": {edit: func(kf *keyedFixture) {
			kf.quick = func(ctx context.Context, _ httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
				httpwire.KeepAnswer(ctx, jobAnswer{ID: "one"}, nil)
				httpwire.KeepAnswer(ctx, jobAnswer{ID: "two"}, nil)
				return jobAnswer{ID: "two"}, nil
			}
		}, again: "outcome_unknown", runs: 2},
		"a record past its Expires":      {edit: committed(func(a *httpwire.KeptAnswer) { a.Expires = time.Now().Add(-time.Second) }), again: "outcome_unknown", runs: 2},
		"a record of another request":    {edit: committed(func(a *httpwire.KeptAnswer) { a.Fingerprint = [32]byte{9} }), again: "idempotency_key_reused", runs: 1},
		"a record of another credential": {edit: committed(func(a *httpwire.KeptAnswer) { a.Credential = [32]byte{9} }), again: "idempotency_credential_changed", runs: 1},
	} {
		t.Run(name, func(t *testing.T) {
			kf := newKeyed(t, tc.opts, nil)
			tc.edit(kf)
			first := kf.quickJob(testKey("h"))
			again := kf.quickJob(testKey("h"))
			if first.Code != http.StatusBadGateway || codeOf(t, first) != "outcome_unknown" || strings.Contains(first.Body.String(), "kept") {
				t.Errorf("the run answered %d %q, want 502 outcome_unknown with no kept content", first.Code, first.Body)
			}
			if codeOf(t, again) != tc.again || kf.runsOf("jobs.quick") != tc.runs {
				t.Errorf("a resend answered %d %q after %d runs, want %q after %d", again.Code, again.Body, kf.runsOf("jobs.quick"), tc.again, tc.runs)
			}
		})
	}
}

// A Confirm failing after the handler committed answers outcome_unknown,
// and the next same-key request replays the record with one effect; while
// the store fails, a resend's lookup answers store_unavailable and runs
// nothing (replay-record "Tests" "Settlement").
func TestAResendAfterAFailedConfirm(t *testing.T) {
	for name, tc := range map[string]struct {
		load error
		want errcode.Code
	}{
		"the store reads again": {want: ""},
		"the store still fails": {load: errors.New("disk gone"), want: "store_unavailable"},
	} {
		t.Run(name, func(t *testing.T) {
			s := &faultStore{memStore: newMemStore(), confirm: errors.New("disk full")}
			kf := newKeyed(t, httpwire.IdempotencyOptions{Store: s}, nil)
			kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
				return jobAnswer{ID: "one"}, nil
			}
			first := kf.quickJob(testKey("r"))
			s.confirm, s.load = nil, tc.load
			again := kf.quickJob(testKey("r"))
			if codeOf(t, first) != "outcome_unknown" {
				t.Errorf("the run answered %d %q, want outcome_unknown from the failed Confirm", first.Code, first.Body)
			}
			if codeOf(t, again) != tc.want || kf.runsOf("jobs.quick") != 1 {
				t.Errorf("a resend answered %d %q after %d runs, want %q after 1", again.Code, again.Body, kf.runsOf("jobs.quick"), tc.want)
			}
			if tc.want == "" && again.Body.String() != quickOne {
				t.Errorf("a resend answered %q, want the committed record %q", again.Body, quickOne)
			}
		})
	}
}

func TestAPanicAfterCommitAnswersTheRecord(t *testing.T) {
	kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
	kf.quick = func(ctx context.Context, _ httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
		keepJSON(ctx, kf.commit, jobAnswer{ID: "one"}, nil)
		panic("after the commit")
	}
	first := kf.quickJob(testKey("p"))
	again := kf.quickJob(testKey("p"))
	if first.Code != http.StatusOK || first.Body.String() != quickOne || again.Body.String() != quickOne || kf.runsOf("jobs.quick") != 1 {
		t.Errorf("the run answered %d %q and a resend %q after %d runs, want the record both times after 1", first.Code, first.Body, again.Body, kf.runsOf("jobs.quick"))
	}
}

func TestAnArrivalWhoseContextEndedRunsNothing(t *testing.T) {
	kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	rec := httptest.NewRecorder()
	kf.api.ServeHTTP(rec, gated(kf.request(http.MethodPost, "/api/jobs/quick", `{"kind":"a","size":1}`, testKey("e")).WithContext(ctx)))
	if codeOf(t, rec) != "internal_not_run" || kf.runsOf("jobs.quick") != 0 {
		t.Errorf("answered %q after %d runs, want internal_not_run with no run", codeOf(t, rec), kf.runsOf("jobs.quick"))
	}
	if again := kf.quickJob(testKey("e")); again.Code != http.StatusOK || kf.runsOf("jobs.quick") != 1 {
		t.Errorf("a resend answered %d %q after %d runs, want a first run", again.Code, again.Body, kf.runsOf("jobs.quick"))
	}
}

// outcome_unknown is in a row's union exactly when the row can answer it:
// the binder on a Keyed row, or an owner the row lists mapping an error to
// it.
func TestOutcomeUnknownUnion(t *testing.T) {
	errLost := errors.New("the queue did not answer")
	lost := &httpwire.Owner{Name: "queue", Sentinels: map[string]error{"ErrLost": errLost}, Codes: []httpwire.OwnerCode{{Err: errLost, Code: "outcome_unknown"}}}
	for _, tc := range []struct {
		name   string
		keyed  bool
		owners []*httpwire.Owner
		want   bool
	}{
		{"a Keyed row", true, nil, true},
		{"an unkeyed write whose owner maps an error to it", false, []*httpwire.Owner{lost}, true},
		{"an unkeyed write with no such owner", false, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ep := httpwire.Endpoint{Name: "jobs.go", Method: http.MethodPost, Path: "/jobs/go", Keyed: tc.keyed, Owners: tc.owners, Access: session}
			if u := httpwire.Union(&httpwire.Table{Catalog: newCatalog(t)}, &ep, nil); slices.Contains(u, "outcome_unknown") != tc.want {
				t.Errorf("outcome_unknown in the union %q is %v, want %v", u, !tc.want, tc.want)
			}
		})
	}
}

// stale_version is the one library code a Keyed handler's refusal is kept
// with: the handler finds the precondition failed before any effect.
func TestAReturnedStaleVersionIsKept(t *testing.T) {
	s := newMemStore()
	kf := newKeyed(t, httpwire.IdempotencyOptions{Store: s}, nil)
	kf.saveErr = &httpwire.Error{Code: "stale_version", Message: "the note changed since it was read"}
	save := func(kf *keyedFixture) *httptest.ResponseRecorder {
		return kf.do(http.MethodPut, "/api/notes", `{"text":"x"}`, testKey("s"), "If-Match", `"00000000000000aa.1"`)
	}
	first := save(kf)
	if first.Code != http.StatusPreconditionFailed || codeOf(t, first) != "stale_version" {
		t.Fatalf("the run answered %d %q, want 412 stale_version", first.Code, first.Body)
	}
	if ans, ok := s.lastConfirm(); !ok || ans.Code != "stale_version" {
		t.Errorf("Confirm was handed %+v, want the stale_version refusal to insert", ans)
	}
	restarted := newKeyed(t, httpwire.IdempotencyOptions{Store: s.again()}, nil)
	if rec := save(restarted); rec.Body.String() != first.Body.String() || restarted.runsOf("notes.save") != 0 {
		t.Errorf("after a restart a resend answered %q after %d runs, want %q replayed with no run", rec.Body, restarted.runsOf("notes.save"), first.Body)
	}
}

// An answer past MaxAnswer commits nothing: KeepAnswer answers
// ErrAnswerTooLarge, latched whatever the handler returns, and the run
// answers internal_not_run; the next same-key request runs (replay-record
// "Tests" "Overflow").
func TestAnAnswerPastMaxAnswerCommitsNothing(t *testing.T) {
	for name, ret := range map[string]func(error) error{
		"the handler returns the error": func(err error) error { return err },
		"the handler returns success":   func(error) error { return nil },
	} {
		t.Run(name, func(t *testing.T) {
			kf := newKeyed(t, httpwire.IdempotencyOptions{MaxAnswer: kib}, nil)
			var got error
			kf.quick = func(ctx context.Context, _ httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
				resp := jobAnswer{ID: "big", Pad: strings.Repeat("p", 2*kib)}
				ans, kept, tooLarge := httpwire.KeepAnswer(ctx, resp, nil)
				got = tooLarge
				if kept || ans.Body != nil {
					t.Errorf("KeepAnswer answered kept %v and %d body bytes, want nothing kept", kept, len(ans.Body))
				}
				return resp, ret(tooLarge)
			}
			kf.noCommit = true
			first := kf.quickJob(testKey("t"))
			again := kf.quickJob(testKey("t"))
			if !errors.Is(got, httpwire.ErrAnswerTooLarge) {
				t.Errorf("KeepAnswer's error is %v, want ErrAnswerTooLarge", got)
			}
			if first.Code != http.StatusInternalServerError || codeOf(t, first) != "internal_not_run" {
				t.Errorf("the run answered %d %q, want 500 internal_not_run", first.Code, first.Body)
			}
			if codeOf(t, again) != "internal_not_run" || kf.runsOf("jobs.quick") != 2 {
				t.Errorf("a resend answered %q after %d runs, want it run once more", codeOf(t, again), kf.runsOf("jobs.quick"))
			}
			if !kf.log.has("ERROR", "httpwire.idempotency.answer_too_large") {
				t.Errorf("logs %q lack the answer past MaxAnswer", kf.log.all())
			}
		})
	}
}

// partialJobs adds job_partial, a code whose refusal follows an effect, to
// jobs.quick's union.
func partialJobs(tb *httpwire.Table) {
	tb.Catalog = mustCatalog(fixtureSpecs(), keyedSpecs, map[errcode.Code]httpwire.Spec{
		"job_partial": {Status: http.StatusConflict, Remediation: "Read the job first."},
	})
	q := row(tb, "jobs.quick")
	q.Codes = append(q.Codes, "job_partial")
}

func TestAnEffectfulRefusalIsKeptOnlyAsItsHandlerCommits(t *testing.T) {
	partial := &httpwire.Error{Code: "job_partial", Message: "half the job ran"}
	t.Run("an uncommitted one is an unknown outcome", func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, partialJobs)
		kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
			return jobAnswer{}, partial
		}
		first := kf.quickJob(testKey("p"))
		again := kf.quickJob(testKey("p"))
		if codeOf(t, first) != "outcome_unknown" || codeOf(t, again) != "outcome_unknown" || kf.runsOf("jobs.quick") != 2 {
			t.Errorf("the run and a resend answered %q and %q after %d runs, want outcome_unknown twice, the resend run once more", first.Body, again.Body, kf.runsOf("jobs.quick"))
		}
		if ans, ok := kf.store.lastConfirm(); !ok || ans.Code != "job_partial" {
			t.Errorf("Confirm was handed %+v, want the job_partial refusal", ans)
		}
		if !kf.log.has("ERROR", "httpwire.idempotency.refusal_unrecorded") {
			t.Errorf("logs %q lack the effectful refusal without a record", kf.log.all())
		}
	})
	t.Run("a committed one replays after a restart", func(t *testing.T) {
		s := newMemStore()
		kf := newKeyed(t, httpwire.IdempotencyOptions{Store: s}, partialJobs)
		kf.quick = func(ctx context.Context, _ httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
			return jobAnswer{}, keepRefusal(ctx, s, partial)
		}
		first := kf.quickJob(testKey("q"))
		if codeOf(t, first) != "job_partial" {
			t.Fatalf("the run answered %q, want job_partial", first.Body)
		}
		restarted := newKeyed(t, httpwire.IdempotencyOptions{Store: s.again()}, partialJobs)
		rec := restarted.quickJob(testKey("q"))
		if rec.Body.String() != first.Body.String() || restarted.runsOf("jobs.quick") != 0 {
			t.Errorf("after a restart a resend answered %q after %d runs, want %q replayed with no run", rec.Body, restarted.runsOf("jobs.quick"), first.Body)
		}
	})
}

// milliStore keeps every time to the millisecond, as a SQL column does.
type milliStore struct{ *memStore }

func (s milliStore) commit(c httpwire.IdempotencyCall, a httpwire.KeptAnswer) bool {
	a.Expires = a.Expires.Truncate(time.Millisecond)
	return s.memStore.commit(c, a)
}

func (s milliStore) Confirm(ctx context.Context, k httpwire.IdempotencyKey, a httpwire.KeptAnswer, insert bool) (httpwire.KeptAnswer, bool, error) {
	a.Expires = a.Expires.Truncate(time.Millisecond)
	got, found, err := s.memStore.Confirm(ctx, k, a, insert)
	got.Expires = got.Expires.Truncate(time.Millisecond)
	return got, found, err
}

func TestAMillisecondStoreConfirmsItsOwnRun(t *testing.T) {
	s := &milliStore{newMemStore()}
	kf := newKeyed(t, httpwire.IdempotencyOptions{Store: s}, nil)
	var call httpwire.IdempotencyCall
	kf.quick = func(ctx context.Context, _ httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
		call, _ = httpwire.Idempotency(ctx)
		return jobAnswer{ID: "m"}, nil
	}
	first := kf.quickJob(testKey("m"))
	again := kf.quickJob(testKey("m"))
	if first.Code != http.StatusOK || again.Body.String() != first.Body.String() || kf.runsOf("jobs.quick") != 1 {
		t.Errorf("the run answered %d %q and a resend %q after %d runs, want the success replayed after 1", first.Code, first.Body, again.Body, kf.runsOf("jobs.quick"))
	}
	for name, at := range map[string]time.Time{"Now": call.Now, "Expires": call.Expires} {
		if !at.Equal(at.Truncate(time.Millisecond)) {
			t.Errorf("the call's %s %v is not a whole millisecond", name, at)
		}
	}
}

// A record Confirm finds under the run's credential and fingerprint is the
// run's answer as the store holds it: the binder checks neither its run id
// nor its Expires against the run.
func TestAFoundRecordIsTheAnswer(t *testing.T) {
	for name, edit := range map[string]func(*httpwire.KeptAnswer){
		"another run id":  func(a *httpwire.KeptAnswer) { a.RunID = "another-run" },
		"another Expires": func(a *httpwire.KeptAnswer) { a.Expires = a.Expires.Add(time.Hour) },
	} {
		t.Run(name, func(t *testing.T) {
			kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
			kf.noCommit = true
			kf.quick = func(ctx context.Context, _ httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
				c, _ := httpwire.Idempotency(ctx)
				ans, _, _ := httpwire.KeepAnswer(ctx, jobAnswer{ID: "one"}, nil)
				edit(&ans)
				kf.store.put(c.Key, ans)
				return jobAnswer{ID: "one"}, nil
			}
			if rec := kf.quickJob(testKey("f")); rec.Code != http.StatusOK || rec.Body.String() != quickOne || kf.runsOf("jobs.quick") != 1 {
				t.Errorf("the run answered %d %q after %d runs, want the found record %q after 1", rec.Code, rec.Body, kf.runsOf("jobs.quick"), quickOne)
			}
		})
	}
}

// A Keyed handler's store_unavailable says its first transaction could not
// begin, so nothing committed: it answers as written, NoEffect, with no
// record, and a Confirm failing on the same closed store leaves it so; a
// same-key resend then runs (RULINGS addendum of 5 Dec 16:5x).
func TestAHandlersStoreUnavailableKeepsNoRecord(t *testing.T) {
	for name, tc := range map[string]struct {
		confirm error
		code    errcode.Code
		status  int
		wait    int64
	}{
		"Confirm reads":                 {nil, "store_unavailable", http.StatusServiceUnavailable, 5000},
		"Confirm fails":                 {errors.New("store closed"), "store_unavailable", http.StatusServiceUnavailable, 5000},
		"no room, and Confirm fails":    {errors.New("disk full"), "store_full", http.StatusInsufficientStorage, 0},
		"no room, and Confirm reads":    {nil, "store_full", http.StatusInsufficientStorage, 0},
		"damage, and Confirm fails too": {errors.New("damaged"), "store_damaged", http.StatusServiceUnavailable, 0},
		"a disk that can only be read":  {errors.New("read-only"), "store_saves_failing", http.StatusServiceUnavailable, 0},
	} {
		confirm := tc.confirm
		t.Run(name, func(t *testing.T) {
			s := &faultStore{memStore: newMemStore(), confirm: confirm}
			kf := newKeyed(t, httpwire.IdempotencyOptions{Store: s}, func(tb *httpwire.Table) {
				i := slices.IndexFunc(tb.Endpoints, func(ep httpwire.Endpoint) bool { return ep.Name == "jobs.quick" })
				full, damaged, refused := errors.New("full"), errors.New("damaged"), errors.New("read-only")
				tb.Endpoints[i].Owners = append(tb.Endpoints[i].Owners, &httpwire.Owner{
					Name: "disk", Sentinels: map[string]error{"ErrFull": full, "ErrDamaged": damaged, "ErrDisk": refused},
					Codes: []httpwire.OwnerCode{{Err: full, Code: "store_full"}, {Err: damaged, Code: "store_damaged"}, {Err: refused, Code: "store_saves_failing"}},
				})
			})
			closed := true
			kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
				if closed {
					return jobAnswer{}, &httpwire.Error{Code: tc.code, Message: "nothing was saved"}
				}
				return jobAnswer{ID: "one"}, nil
			}
			first := kf.quickJob(testKey("d"))
			if env := envelopeOf(t, first); first.Code != tc.status || env.Code != tc.code || env.RetryAfterMS != tc.wait {
				t.Errorf("the run answered %d %q, want %d %s with its catalog delay", first.Code, first.Body, tc.status, tc.code)
			}
			if ans, ok := s.lastConfirm(); confirm == nil && (!ok || ans.Code != tc.code) {
				t.Errorf("Confirm was handed %+v, want the run's %s read", ans, tc.code)
			}
			closed, s.confirm = false, nil
			if again := kf.quickJob(testKey("d")); again.Body.String() != quickOne || kf.runsOf("jobs.quick") != 2 {
				t.Errorf("a resend answered %d %q after %d runs, want a run once the store opens", again.Code, again.Body, kf.runsOf("jobs.quick"))
			}
		})
	}
}

// An answer of another type would go out in place of the handler's own.
func TestKeepAnswerOfAnotherType(t *testing.T) {
	for name, resp := range map[string]any{"another": struct{ Name string }{"x"}, "a pointer": &jobAnswer{ID: "x"}, "nothing": nil} {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
		var said any
		kf.quick = func(ctx context.Context, _ httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
			defer func() { said = recover(); panic(said) }()
			httpwire.KeepAnswer(ctx, resp, nil)
			return jobAnswer{ID: "x"}, nil
		}
		rec := kf.quickJob(testKey("t"))
		if text, _ := said.(string); rec.Code < http.StatusInternalServerError || !strings.Contains(text, `in row "jobs.quick", whose handler answers httpwire_test.jobAnswer`) {
			t.Errorf("%s: %d, and it panicked with %v", name, rec.Code, said)
		}
	}
}

// A kept refusal says the wait it was kept with, however long.
func TestAKeptWaitIsTheWholeOne(t *testing.T) {
	kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
	kf.quick = func(ctx context.Context, _ httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
		return jobAnswer{}, keepRefusal(ctx, kf.commit, &httpwire.Error{Code: "queue_full", Message: "full", RetryAfter: 1 << 32 * time.Second})
	}
	first, again := kf.quickJob(testKey("w")), kf.quickJob(testKey("w"))
	if want := "4294967296"; first.Header().Get("Retry-After") != want || again.Header().Get("Retry-After") != want {
		t.Errorf("Retry-After %q and then %q, want %s", first.Header().Get("Retry-After"), again.Header().Get("Retry-After"), want)
	}
}

// A refusal that says when to come back would be wrong if it were kept: who
// obeys it, with the same key, would get it again for the whole window.
func TestARefusalThatSaysWhenToComeBackIsNotKept(t *testing.T) {
	for name, tc := range map[string]struct {
		code  errcode.Code
		after time.Duration
		runs  int
	}{
		"come back in 7 seconds": {"queue_full", 7 * time.Second, 2},
		"nothing said":           {"queue_full", 0, 1},
	} {
		t.Run(name, func(t *testing.T) {
			kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
			full := true
			kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
				if full {
					return jobAnswer{}, &httpwire.Error{Code: tc.code, Message: "no room", RetryAfter: tc.after}
				}
				return jobAnswer{ID: "one"}, nil
			}
			first := kf.quickJob(testKey("w"))
			full = false
			again := kf.quickJob(testKey("w"))
			if codeOf(t, first) != tc.code || kf.runsOf("jobs.quick") != tc.runs || (tc.runs == 2) != (again.Body.String() == quickOne) {
				t.Errorf("the first %d %q, the second %d %q after %d runs, want %d runs", first.Code, first.Body, again.Code, again.Body, kf.runsOf("jobs.quick"), tc.runs)
			}
		})
	}
}

// The server's half of a client that resends a keyed write on a lost
// answer until window_s/2 (reactive v2.5.0-dev.9): every resend under the
// key inside the window answers the record the handler committed, after a
// 5xx and across a restart, and the handler never runs twice.
func TestAResendAfterALostAnswerReplaysAcrossARestart(t *testing.T) {
	for name, after := range map[string]error{"a success": nil, "internal_error after the commit": errors.New("lost after the commit")} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newMemStore()
				kf := newKeyed(t, httpwire.IdempotencyOptions{Store: s}, nil)
				kf.quick = func(ctx context.Context, _ httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
					keepJSON(ctx, kf.commit, jobAnswer{ID: "one"}, nil)
					return jobAnswer{ID: "one"}, after
				}
				kf.quickJob(testKey("l"))
				restarted := newKeyed(t, httpwire.IdempotencyOptions{Store: s.again()}, nil)
				time.Sleep(5 * time.Minute)
				rec := restarted.quickJob(testKey("l"))
				if rec.Code != http.StatusOK || rec.Body.String() != quickOne || kf.runsOf("jobs.quick")+restarted.runsOf("jobs.quick") != 1 {
					t.Errorf("a resend at window_s/2 after a restart answered %d %q after %d runs, want the record after 1", rec.Code, rec.Body, kf.runsOf("jobs.quick")+restarted.runsOf("jobs.quick"))
				}
			})
		})
	}
}
