package httpwire_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/cplieger/go/httpwire"
)

// A counting hold on a Held Keyed row sees one entry for the first run and
// one for a resend answered idempotency_in_flight, and releases each once
// (al8-holds-upgrade "The hold" test 4).
func TestAHeldKeyedRowEntersTheHoldOncePerRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, func(tb *httpwire.Table) {
			row(tb, "jobs.quick").Held = true
		})
		var mu sync.Mutex
		entries, releases := 0, 0
		kf.hold = func(*http.Request) (func(), *httpwire.Error) {
			mu.Lock()
			defer mu.Unlock()
			entries++
			return func() { mu.Lock(); releases++; mu.Unlock() }, nil
		}
		release := make(chan struct{})
		kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
			<-release
			return jobAnswer{ID: "one"}, nil
		}
		first := httptest.NewRecorder()
		var wg sync.WaitGroup
		wg.Go(func() {
			kf.api.ServeHTTP(first, kf.request(http.MethodPost, "/api/jobs/quick", `{"kind":"a","size":1}`, testKey("h")))
		})
		synctest.Wait()
		if rec := kf.quickJob(testKey("h")); codeOf(t, rec) != "idempotency_in_flight" {
			t.Errorf("the resend answered %d %s, want idempotency_in_flight", rec.Code, rec.Body)
		}
		close(release)
		wg.Wait()
		mu.Lock()
		defer mu.Unlock()
		if first.Code != http.StatusOK || entries != 2 || releases != 2 {
			t.Errorf("the run answered %d; the hold saw %d entries and %d releases, want 200, 2 and 2", first.Code, entries, releases)
		}
	})
}

// A Keyed 201 replays the first run's Location and ETag, and one whose
// Location is refused answers outcome_unknown and keeps no record
// (response-ownership test 8, its Keyed cases).
func TestAKeyedCreatedAnswerKeepsLocationAndETag(t *testing.T) {
	register := func(kf *keyedFixture) *httptest.ResponseRecorder {
		return kf.do(http.MethodPost, "/api/users/register", `{"name":"ann"}`, testKey("c"))
	}
	t.Run("replayed", func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
		kf.location, kf.etag = "/api/users/ann", `"r1"`
		first := register(kf)
		kf.location, kf.etag = "/api/users/other", `"r2"`
		again := register(kf)
		for name, rec := range map[string]*httptest.ResponseRecorder{"the run": first, "the replay": again} {
			if rec.Code != http.StatusCreated || rec.Header().Get("Location") != "/api/users/ann" || rec.Header().Get("ETag") != `"r1"` {
				t.Errorf("%s answered %d Location %q ETag %q, want 201 with the first run's", name, rec.Code, rec.Header().Get("Location"), rec.Header().Get("ETag"))
			}
		}
		if n := kf.runsOf("users.register"); n != 1 {
			t.Errorf("%d runs, want 1", n)
		}
	})
	t.Run("a refused Location", func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
		kf.location = "//evil.example"
		if rec := register(kf); codeOf(t, rec) != "outcome_unknown" {
			t.Errorf("the run answered %d %s, want outcome_unknown", rec.Code, rec.Body)
		}
		kf.location = "/api/users/ann"
		if rec := register(kf); rec.Code != http.StatusOK || kf.runsOf("users.register") != 2 {
			t.Errorf("a resend answered %d after %d runs, want a second run, since nothing was kept", rec.Code, kf.runsOf("users.register"))
		}
	})
}
