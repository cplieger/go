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

	"github.com/cplieger/go/httpserver/v2"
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
	if codeOf(t, again) != "outcome_unknown" || kf.runsOf("jobs.quick") != 1 {
		t.Errorf("a resend answered %q after %d runs, want outcome_unknown from the hold after 1", codeOf(t, again), kf.runsOf("jobs.quick"))
	}
	if !kf.log.has("ERROR", "handler returned success without a confirmed replay record") {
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
	if !kf.log.has("ERROR", "differs from the handler's") {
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

// Each case settles with no record this run wrote, so the leader and every
// later request on the key answer outcome_unknown and the handler runs once.
func TestSettlementHoldsTheSlot(t *testing.T) {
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
		opts httpwire.IdempotencyOptions
		edit func(*keyedFixture)
	}{
		"Confirm fails": {opts: httpwire.IdempotencyOptions{Store: &faultStore{memStore: newMemStore(), confirm: errors.New("disk full")}}, edit: func(kf *keyedFixture) {
			kf.noCommit = true
		}},
		"an error matching no code": {edit: func(kf *keyedFixture) {
			kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
				return jobAnswer{}, errors.New("the queue's file is locked")
			}
		}},
		"a returned library code": {edit: func(kf *keyedFixture) {
			kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
				return jobAnswer{}, &httpwire.Error{Code: "store_unavailable", Message: "the queue's store did not answer"}
			}
		}},
		"a panic before commit": {edit: func(kf *keyedFixture) {
			kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) { panic("boom") }
		}},
		"a capture past MaxAnswer": {opts: httpwire.IdempotencyOptions{MaxAnswer: kib}, edit: func(kf *keyedFixture) {
			kf.noCommit = true
			padded(kf, 2*kib)
		}},
		"a second KeepAnswer": {edit: func(kf *keyedFixture) {
			kf.quick = func(ctx context.Context, _ httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
				httpwire.KeepAnswer(ctx, jobAnswer{ID: "one"}, nil)
				httpwire.KeepAnswer(ctx, jobAnswer{ID: "two"}, nil)
				return jobAnswer{ID: "two"}, nil
			}
		}},
		"an Unconfirmed record":      {edit: committed(func(a *httpwire.KeptAnswer) { a.Unconfirmed, a.Body = true, nil })},
		"a record another run wrote": {edit: committed(func(a *httpwire.KeptAnswer) { a.RunID = "another-run" })},
		"an expiry tombstone":        {edit: committed(func(a *httpwire.KeptAnswer) { a.Expires = a.Expires.Add(-httpwire.SlotGrace) })},
	} {
		t.Run(name, func(t *testing.T) {
			kf := newKeyed(t, tc.opts, nil)
			tc.edit(kf)
			first := kf.quickJob(testKey("h"))
			again := kf.quickJob(testKey("h"))
			if first.Code != http.StatusBadGateway || codeOf(t, first) != "outcome_unknown" || strings.Contains(first.Body.String(), "kept") {
				t.Errorf("the run answered %d %q, want 502 outcome_unknown with no kept content", first.Code, first.Body)
			}
			if codeOf(t, again) != "outcome_unknown" || kf.runsOf("jobs.quick") != 1 {
				t.Errorf("a resend answered %q after %d runs, want outcome_unknown after 1", codeOf(t, again), kf.runsOf("jobs.quick"))
			}
		})
	}
}

func TestAHeldKeyReplaysTheRecordItsRunCommitted(t *testing.T) {
	s := &faultStore{memStore: newMemStore(), confirm: errors.New("disk full")}
	kf := newKeyed(t, httpwire.IdempotencyOptions{Store: s}, nil)
	kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
		return jobAnswer{ID: "one"}, nil
	}
	first := kf.quickJob(testKey("r"))
	s.confirm = nil
	again := kf.quickJob(testKey("r"))
	if codeOf(t, first) != "outcome_unknown" {
		t.Errorf("the run answered %d %q, want outcome_unknown from the failed Confirm", first.Code, first.Body)
	}
	if again.Code != http.StatusOK || again.Body.String() != quickOne || kf.runsOf("jobs.quick") != 1 {
		t.Errorf("a resend answered %d %q after %d runs, want the committed record %q after 1", again.Code, again.Body, kf.runsOf("jobs.quick"), quickOne)
	}
}

// With MaxPerCredential 1, a second key runs only once the replay has
// released the first key's hold.
func TestAHeldKeysReplayReleasesTheHold(t *testing.T) {
	s := &faultStore{memStore: newMemStore(), confirm: errors.New("disk full")}
	kf := newKeyed(t, httpwire.IdempotencyOptions{Store: s, MaxPerCredential: 1}, nil)
	kf.quickJob(testKey("a"))
	s.confirm = nil
	if full := kf.quickJob(testKey("b")); codeOf(t, full) != "idempotency_store_full" {
		t.Fatalf("a second key under the hold answered %q, want idempotency_store_full", full.Body)
	}
	kf.quickJob(testKey("a"))
	if rec := kf.quickJob(testKey("b")); rec.Code != http.StatusOK || kf.runsOf("jobs.quick") != 2 {
		t.Errorf("the second key answered %d %q after %d runs, want its run once the hold was released", rec.Code, rec.Body, kf.runsOf("jobs.quick"))
	}
}

func TestAHeldKeyWhoseLoadFailsIsAnUnknownOutcome(t *testing.T) {
	s := &faultStore{memStore: newMemStore(), confirm: errors.New("disk full")}
	kf := newKeyed(t, httpwire.IdempotencyOptions{Store: s}, nil)
	kf.quickJob(testKey("u"))
	s.load = errors.New("disk gone")
	again := kf.quickJob(testKey("u"))
	if codeOf(t, again) != "outcome_unknown" || kf.runsOf("jobs.quick") != 1 || !kf.log.has("ERROR", "held key", "error_type=") {
		t.Errorf("a resend answered %q after %d runs, log %q; want outcome_unknown after 1 and an ERROR line", again.Body, kf.runsOf("jobs.quick"), kf.log.all())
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

func TestAWaiterGetsTheLeadersUnknownOutcome(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
		release := make(chan struct{})
		kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
			<-release
			panic("boom")
		}
		answers := make(chan *httptest.ResponseRecorder, 2)
		for range 2 {
			go func() { answers <- kf.quickJob(testKey("w")) }()
			synctest.Wait()
		}
		close(release)
		for range 2 {
			if rec := <-answers; codeOf(t, rec) != "outcome_unknown" {
				t.Errorf("answered %d %q, want outcome_unknown", rec.Code, rec.Body)
			}
		}
		if kf.runsOf("jobs.quick") != 1 {
			t.Errorf("%d runs, want the waiter never to claim again", kf.runsOf("jobs.quick"))
		}
	})
}

func TestAnArrivalWhoseContextEndedRunsNothing(t *testing.T) {
	kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	rec := httptest.NewRecorder()
	kf.api.ServeHTTP(rec, kf.request(http.MethodPost, "/api/jobs/quick", `{"kind":"a","size":1}`, testKey("e")).WithContext(ctx))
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
			ep := httpwire.Endpoint{Name: "jobs.go", Method: http.MethodPost, Path: "/jobs", Keyed: tc.keyed, Owners: tc.owners, Access: session}
			if u := httpwire.Union(&httpwire.Table{Catalog: newCatalog(t, nil)}, &ep, nil); slices.Contains(u, "outcome_unknown") != tc.want {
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
// ErrAnswerTooLarge, latched whatever the handler returns, and the leader
// answers internal_not_run while the slot holds.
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
			if codeOf(t, again) != "outcome_unknown" || kf.runsOf("jobs.quick") != 1 {
				t.Errorf("a resend answered %q after %d runs, want outcome_unknown from the hold after 1", codeOf(t, again), kf.runsOf("jobs.quick"))
			}
			if !kf.log.has("ERROR", "MaxAnswer") {
				t.Errorf("logs %q lack the answer past MaxAnswer", kf.log.all())
			}
		})
	}
}

// partialJobs adds job_partial, a code whose refusal follows an effect, to
// jobs.quick's union.
func partialJobs(tb *httpwire.Table) {
	tb.Catalog = mustCatalog(merged(fixtureSpecs(), keyedSpecs, map[httpserver.ErrorCode]httpwire.Spec{
		"job_partial": {Status: http.StatusConflict, Remediation: "Read the job first."},
	}))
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
		if codeOf(t, first) != "outcome_unknown" || codeOf(t, again) != "outcome_unknown" || kf.runsOf("jobs.quick") != 1 {
			t.Errorf("the run and a resend answered %q and %q after %d runs, want outcome_unknown twice after 1", first.Body, again.Body, kf.runsOf("jobs.quick"))
		}
		if ans, ok := kf.store.lastConfirm(); !ok || ans.Code != "job_partial" {
			t.Errorf("Confirm was handed %+v, want the job_partial refusal", ans)
		}
		if !kf.log.has("ERROR", "handler returned an effectful refusal without a confirmed replay record") {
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

func (s milliStore) Confirm(ctx context.Context, k httpwire.IdempotencyKey, a httpwire.KeptAnswer, insert bool, now time.Time) (httpwire.KeptAnswer, bool, error) {
	a.Expires = a.Expires.Truncate(time.Millisecond)
	got, found, err := s.memStore.Confirm(ctx, k, a, insert, now)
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
