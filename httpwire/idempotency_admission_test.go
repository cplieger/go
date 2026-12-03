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
		holder, load error
		stall        bool
	}{
		"Holder fails":          {holder: errors.New("disk gone")},
		"Load fails":            {load: errors.New("disk gone")},
		"Load outlasts its 10s": {stall: true},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := &faultStore{memStore: newMemStore(), holder: tc.holder, load: tc.load}
				if tc.stall {
					s.setHooks(nil, func(ctx context.Context, _ string) { <-ctx.Done() })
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
				s.holder, s.load = nil, nil
				s.setHooks(nil, nil)
				if rec := kf.quickJob(testKey("u")); rec.Code != http.StatusOK || kf.runsOf("jobs.quick") != 1 {
					t.Errorf("once the store answers, %d %s after %d runs, want the key's one run", rec.Code, rec.Body, kf.runsOf("jobs.quick"))
				}
			})
		})
	}
}

// An arrival waiting on a lookup gets that lookup's answer: a failed one
// answers it store_unavailable too, and neither runs.
func TestAWaiterOnAFailedLookupGetsItsAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newStoreGate("w")
		s := &faultStore{memStore: newMemStore(), holder: errors.New("disk gone")}
		s.setHooks(g.at, nil)
		kf := newKeyed(t, httpwire.IdempotencyOptions{Store: s}, nil)
		recs := make([]*httptest.ResponseRecorder, 2)
		var wg sync.WaitGroup
		wg.Go(func() { recs[0] = kf.quickJob(testKey("w")) })
		synctest.Wait()
		wg.Go(func() { recs[1] = kf.quickJob(testKey("w")) })
		synctest.Wait()
		close(g.open)
		wg.Wait()
		for i, rec := range recs {
			if codeOf(t, rec) != "store_unavailable" {
				t.Errorf("request %d answered %d %s, want store_unavailable", i, rec.Code, rec.Body)
			}
		}
		if g.count() != 1 || kf.runsOf("jobs.quick") != 0 {
			t.Errorf("%d lookups and %d runs, want the installer's one lookup and no run", g.count(), kf.runsOf("jobs.quick"))
		}
	})
}

// One claim per (row, key): a key another credential holds answers
// idempotency_credential_changed (409) and runs nothing, whether its slot
// holds a record or a run in flight, while the holder's own resend replays
// or joins (replay-record "Admission", "Tests" "Admission").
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
	t.Run("a record past Expires", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
			kf.quickJob(testKey("r"), a...)
			time.Sleep(time.Hour)
			changed(t, kf.quickJob(testKey("r"), b...))
			if kf.runsOf("jobs.quick") != 1 {
				t.Errorf("%d runs, want one", kf.runsOf("jobs.quick"))
			}
		})
	})
	t.Run("a run in flight", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
			release := make(chan struct{})
			kf.quick = func(_ context.Context, c httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
				<-release
				return jobAnswer{ID: c.Body.Kind}, nil
			}
			recs := make([]*httptest.ResponseRecorder, 2)
			var wg sync.WaitGroup
			wg.Go(func() { recs[0] = kf.quickJob(testKey("f"), a...) })
			synctest.Wait()
			changed(t, kf.quickJob(testKey("f"), b...))
			wg.Go(func() { recs[1] = kf.quickJob(testKey("f"), a...) })
			synctest.Wait()
			close(release)
			wg.Wait()
			for i, rec := range recs {
				if rec.Code != http.StatusOK {
					t.Errorf("the holder's request %d answered %d %s, want the run's answer", i, rec.Code, rec.Body)
				}
			}
			if kf.runsOf("jobs.quick") != 1 {
				t.Errorf("%d runs, want one", kf.runsOf("jobs.quick"))
			}
		})
	})
	t.Run("a lookup in flight", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
			first := kf.quickJob(testKey("l"), a...)
			g := newStoreGate("l")
			kf.store.setHooks(g.at, nil)
			var other, mine *httptest.ResponseRecorder
			var wg sync.WaitGroup
			wg.Go(func() { other = kf.quickJob(testKey("l"), b...) })
			synctest.Wait()
			wg.Go(func() { mine = kf.quickJob(testKey("l"), a...) })
			synctest.Wait()
			close(g.open)
			wg.Wait()
			changed(t, other)
			if mine.Code != http.StatusOK || mine.Body.String() != first.Body.String() {
				t.Errorf("the holder's resend waiting on another's lookup answered %d %s, want its replay %s", mine.Code, mine.Body, first.Body)
			}
			if g.count() != 1 || kf.runsOf("jobs.quick") != 1 {
				t.Errorf("%d lookups and %d runs, want one of each", g.count(), kf.runsOf("jobs.quick"))
			}
		})
	})
}

// Past MaxPerCredential a credential's arrival takes a lookup-only claim
// from a reserve of 16: an existing key replays, a new key answers
// idempotency_store_full after its lookup, and past the reserve an
// arrival answers idempotency_store_full before any read.
func TestTheReserveAnswersFromTheLookup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{MaxPerCredential: 1}, nil)
		done := kf.quickJob(testKey("done"))
		release := make(chan struct{})
		kf.quick = func(_ context.Context, c httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
			<-release
			return jobAnswer{ID: c.Body.Kind}, nil
		}
		var wg sync.WaitGroup
		wg.Go(func() { kf.quickJob(testKey("held")) })
		synctest.Wait()
		if rec := kf.quickJob(testKey("done")); rec.Code != http.StatusOK || rec.Body.String() != done.Body.String() {
			t.Errorf("an existing key at MaxPerCredential answered %d %s, want its replay", rec.Code, rec.Body)
		}
		_, loads := kf.store.counts()
		if rec := kf.quickJob(testKey("new")); codeOf(t, rec) != "idempotency_store_full" {
			t.Errorf("a new key at MaxPerCredential answered %d %s, want idempotency_store_full", rec.Code, rec.Body)
		}
		if _, l := kf.store.counts(); l != loads+1 {
			t.Errorf("a new key at MaxPerCredential made %d Loads, want its lookup's one", l-loads)
		}
		block := make(chan struct{})
		kf.store.setHooks(func(_ context.Context, key string) {
			if strings.Contains(key, "spare") {
				<-block
			}
		}, nil)
		for i := range 16 {
			wg.Go(func() { kf.quickJob(testKey("spare" + strconv.Itoa(i))) })
		}
		synctest.Wait()
		lookups, loads := kf.store.counts()
		if rec := kf.quickJob(testKey("over")); rec.Code != http.StatusServiceUnavailable || codeOf(t, rec) != "idempotency_store_full" {
			t.Errorf("past the reserve answered %d %s, want 503 idempotency_store_full", rec.Code, rec.Body)
		}
		if h, l := kf.store.counts(); h != lookups || l != loads {
			t.Errorf("past the reserve made %d Holder and %d Load calls, want none", h-lookups, l-loads)
		}
		close(block)
		close(release)
		wg.Wait()
		if rec := kf.quickJob(testKey("other"), asCredential("s:b")...); rec.Code != http.StatusOK {
			t.Errorf("another credential answered %d %s, want its run", rec.Code, rec.Body)
		}
		if kf.runsOf("jobs.quick") != 3 {
			t.Errorf("%d runs, want done's, held's and other's", kf.runsOf("jobs.quick"))
		}
	})
}

// A sweep that commits during a lookup starts it again with a fresh
// binder time, so no lookup judges an end by a time a sweep passed.
func TestASweepDuringALookupStartsItAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
		g := newStoreGate("a")
		kf.store.setHooks(nil, g.at)
		time.Sleep(time.Hour - time.Second)
		var wg sync.WaitGroup
		wg.Go(func() { kf.quickJob(testKey("a")) })
		synctest.Wait()
		time.Sleep(time.Second)
		kf.quickJob(testKey("b"))
		kf.store.mu.Lock()
		sweeps := len(kf.store.sweeps)
		kf.store.mu.Unlock()
		if sweeps != 2 {
			t.Fatalf("%d sweeps, want New's and the hourly one", sweeps)
		}
		close(g.open)
		wg.Wait()
		if g.count() != 2 {
			t.Errorf("the lookup across the sweep made %d Loads, want 2: it starts again", g.count())
		}
		if kf.runsOf("jobs.quick") != 2 {
			t.Errorf("%d runs, want a and b once each", kf.runsOf("jobs.quick"))
		}
	})
}
