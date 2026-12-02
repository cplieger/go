package httpwire_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cplieger/go/httpwire"
)

// sharedStore keeps answers across binders, as one store does across a
// release.
type sharedStore struct {
	kept map[httpwire.IdempotencyKey]httpwire.KeptAnswer
	mu   sync.Mutex
}

func (s *sharedStore) Load(_ context.Context, k httpwire.IdempotencyKey) (httpwire.KeptAnswer, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.kept[k]
	return a, ok, nil
}

func (s *sharedStore) Save(_ context.Context, k httpwire.IdempotencyKey, a httpwire.KeptAnswer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.kept[k] = a
	return nil
}

// tightKeyed builds the Keyed fixture over a document whose JobBody caps
// size at 5, as a later release tightening a range would.
func tightKeyed(t *testing.T, store httpwire.IdempotencyStore) *keyedFixture {
	t.Helper()
	raw, err := os.ReadFile("testdata/openapi/keyed.json")
	if err != nil {
		t.Fatal(err)
	}
	var d map[string]any
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	size := d["components"].(map[string]any)["schemas"].(map[string]any)["JobBody"].(map[string]any)["properties"].(map[string]any)["size"].(map[string]any)
	size["maximum"] = 5
	doc, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	api, kf, err := buildKeyedDoc(t, httpwire.IdempotencyOptions{Store: store}, nil, doc)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	kf.api = api
	return kf
}

// A live record replays on a matching fingerprint even when this release's
// typed reader refuses its body; under a fresh key the typed refusal is
// invalid_body, kept, so its resend replays it and the handler never runs.
func TestTypedStageAfterTheComparison(t *testing.T) {
	const body = `{"kind":"a","size":9}`
	store := &sharedStore{kept: map[httpwire.IdempotencyKey]httpwire.KeptAnswer{}}
	before := newKeyed(t, httpwire.IdempotencyOptions{Store: store}, nil)
	first := before.do(http.MethodPost, "/api/jobs/quick", body, testKey("kept"))
	if first.Code != http.StatusOK {
		t.Fatalf("the first release answered %d %s", first.Code, first.Body)
	}
	after := tightKeyed(t, store)
	t.Run("the live record replays", func(t *testing.T) {
		rec := after.do(http.MethodPost, "/api/jobs/quick", body, testKey("kept"))
		if rec.Code != http.StatusOK || rec.Body.String() != first.Body.String() || after.runsOf("jobs.quick") != 0 {
			t.Errorf("answer %d %s, %d runs; want the first answer %s replayed", rec.Code, rec.Body, after.runsOf("jobs.quick"), first.Body)
		}
	})
	t.Run("a fresh key meets the typed stage", func(t *testing.T) {
		rec := after.do(http.MethodPost, "/api/jobs/quick", body, testKey("fresh"))
		env := envelopeOf(t, rec)
		if rec.Code != http.StatusBadRequest || env.Code != "invalid_body" || !slices.Equal(fieldCodes(env), []string{"size=range"}) {
			t.Fatalf("answer %d %s %v, want 400 invalid_body [size=range]", rec.Code, env.Code, fieldCodes(env))
		}
		again := after.do(http.MethodPost, "/api/jobs/quick", body, testKey("fresh"))
		if again.Code != http.StatusBadRequest || codeOf(t, again) != "invalid_body" || after.runsOf("jobs.quick") != 0 {
			t.Errorf("the resend answered %d %s, %d runs; want the kept invalid_body", again.Code, again.Body, after.runsOf("jobs.quick"))
		}
		if !slices.Contains(after.outcomes(), httpwire.IdempotencyEvent{Row: "jobs.quick", Outcome: httpwire.OutcomeReplayed}) {
			t.Errorf("outcomes %v, want the resend replayed", after.outcomes())
		}
	})
}

// On a Keyed row the typed stage runs only for a run admitted over an empty
// slot: its refusals come after the fingerprint comparison and are kept,
// while the wire stage refuses before any claim.
func TestTypedStageRefusalsAreKept(t *testing.T) {
	retry := func(kf *keyedFixture, path, body, key string) (int, string) {
		rec := kf.do(http.MethodPost, path, body, key)
		if rec.Code < http.StatusBadRequest {
			return rec.Code, ""
		}
		return rec.Code, string(codeOf(t, rec))
	}
	const valid = `{"kind":"a","size":1}`
	for name, tc := range map[string]struct {
		path, body string
		status     int
		code       string
	}{
		"a path value its type refuses":  {"/api/jobs/" + strings.Repeat("i", 65) + "/retry", valid, http.StatusNotFound, "invalid_path"},
		"a query value its type refuses": {"/api/jobs/j/retry?mode=" + strings.Repeat("m", 17), valid, http.StatusBadRequest, "bad_query"},
		"an unknown query parameter":     {"/api/jobs/j/retry?zz=1", valid, http.StatusBadRequest, "bad_query"},
		"a body its type refuses":        {"/api/jobs/j/retry", `{"kind":1,"size":1}`, http.StatusBadRequest, "invalid_body"},
	} {
		t.Run(name, func(t *testing.T) {
			kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
			key := testKey("typed")
			if status, code := retry(kf, tc.path, tc.body, key); status != tc.status || code != tc.code {
				t.Fatalf("answer %d %s, want %d %s", status, code, tc.status, tc.code)
			}
			if status, code := retry(kf, tc.path, tc.body, key); status != tc.status || code != tc.code {
				t.Errorf("the resend answered %d %s, want the kept %d %s", status, code, tc.status, tc.code)
			}
			if !slices.Contains(kf.outcomes(), httpwire.IdempotencyEvent{Row: "jobs.retry", Outcome: httpwire.OutcomeReplayed}) {
				t.Errorf("outcomes %v, want the resend replayed", kf.outcomes())
			}
			if kf.runsOf("jobs.retry") != 0 {
				t.Error("the handler ran")
			}
		})
	}
	t.Run("a typed fault under a used key is a different request", func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
		key := testKey("used")
		if status, _ := retry(kf, "/api/jobs/j/retry", valid, key); status != http.StatusOK {
			t.Fatalf("the first run answered %d", status)
		}
		if status, code := retry(kf, "/api/jobs/j/retry", `{"kind":1,"size":1}`, key); status != http.StatusUnprocessableEntity || code != "idempotency_key_reused" {
			t.Errorf("answer %d %s, want 422 idempotency_key_reused", status, code)
		}
	})
	t.Run("a wire refusal claims nothing", func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
		key := testKey("wire")
		if status, code := retry(kf, "/api/jobs/j/retry", `{`, key); status != http.StatusBadRequest || code != "bad_body" {
			t.Fatalf("answer %d %s, want 400 bad_body", status, code)
		}
		if status, _ := retry(kf, "/api/jobs/j/retry", valid, key); status != http.StatusOK || kf.runsOf("jobs.retry") != 1 {
			t.Errorf("the corrected request answered %d with %d runs, want one run", status, kf.runsOf("jobs.retry"))
		}
	})
}
