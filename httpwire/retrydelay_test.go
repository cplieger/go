package httpwire_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
)

// errStoreClosed is a store's could-not-begin error, as bolttable's
// ErrClosed, which its owner maps to store_unavailable.
var errStoreClosed = errors.New("store closed")

func storeOwner() *httpwire.Owner {
	return &httpwire.Owner{
		Name: "notes", Sentinels: map[string]error{"ErrClosed": errStoreClosed},
		Codes: []httpwire.OwnerCode{{Err: errStoreClosed, Code: "store_unavailable"}},
	}
}

// A code is retryable exactly when its catalog entry has a delay, and every
// writer writes that delay, replacing the Error's own; a code without one
// keeps the Error's (al8-feed-outage-modes "A 503 is retryable exactly when
// its catalog entry has a delay"; the fixed delays are that section's:
// store_unavailable and accounts_unavailable 5 s, idempotency_store_full a
// minute, and the keyless sealer's 503 5 s).
func TestWriteErrorRetryDelay(t *testing.T) {
	c := newCatalog(t, nil)
	for _, tc := range []struct {
		name   string
		code   httpserver.ErrorCode
		given  time.Duration
		header string
		ms     int64
	}{
		{"store_unavailable carries 5 s", "store_unavailable", 0, "5", 5000},
		{"accounts_unavailable carries 5 s", "accounts_unavailable", 0, "5", 5000},
		{"idempotency_store_full carries a minute", "idempotency_store_full", 0, "60", 60000},
		{"sealing_key_unavailable carries 5 s", "sealing_key_unavailable", 0, "5", 5000},
		{"an Error's own delay on a delayed code is replaced", "store_unavailable", 30 * time.Second, "5", 5000},
		{"idempotency_in_flight keeps the Error's", "idempotency_in_flight", 1500 * time.Millisecond, "2", 1500},
		{"httpserver's timeout carries none", "timeout", 0, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, env := writeOne(t, c, requestWithID(t, "req-1"), &httpwire.Error{Code: tc.code, Message: "x", RetryAfter: tc.given})
			if got := rec.Header().Get("Retry-After"); got != tc.header || env.RetryAfterMS != tc.ms {
				t.Errorf("Retry-After %q, retry_after_ms %d; want %q and %d", got, env.RetryAfterMS, tc.header, tc.ms)
			}
		})
	}
}

// unknownGuard answers every request accounts_unavailable, as a Guard does
// when its account store cannot answer, naming no delay of its own.
type unknownGuard struct {
	fixtureGuard
	cat *httpwire.Catalog
}

func (g unknownGuard) Wrap(*httpwire.Endpoint, http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.cat.WriteError(w, r, &httpwire.Error{Code: "accounts_unavailable", Message: "the account store cannot answer"})
	})
}

func (unknownGuard) Codes(a httpwire.Access) []httpserver.ErrorCode {
	return append(guardCodes(a), "accounts_unavailable")
}

// A store's outage reaches the wire through its owner, and a Guard's
// through its refusal, each with the catalog's delay
// (al8-feed-outage-modes test 2).
func TestStoreCodesReachTheWireWithTheirDelay(t *testing.T) {
	t.Run("an owner's store_unavailable is NoEffect without PreLookup", func(t *testing.T) {
		c := newCase(t)
		row(c.tb, "jobs.get").Owners = append(row(c.tb, "jobs.get").Owners, storeOwner())
		c.binds["jobs.get"] = httpwire.Bind("jobs.get", func(context.Context, httpwire.Call[jobParams, noQ, noB, noH]) (job, error) {
			return job{}, errStoreClosed
		})
		api, err := c.build()
		if err != nil {
			t.Fatalf("New refused a row whose owner maps its store's could-not-begin error to store_unavailable: %v", err)
		}
		got := row(api.Table(), "jobs.get")
		if !slices.Contains(got.Errors, "store_unavailable") {
			t.Errorf("jobs.get's union %q lacks store_unavailable", got.Errors)
		}
		spec, _ := c.tb.Catalog.Lookup("store_unavailable")
		if !spec.NoEffect || c.tb.Catalog.PreLookup("store_unavailable") {
			t.Errorf("store_unavailable flags NoEffect %v PreLookup %v; want true and false", spec.NoEffect, c.tb.Catalog.PreLookup("store_unavailable"))
		}
		rec := serve(api, http.MethodGet, "/api/jobs/abc", "")
		if env := envelopeOf(t, rec); rec.Code != http.StatusServiceUnavailable || env.Code != "store_unavailable" || env.RetryAfterMS != 5000 || rec.Header().Get("Retry-After") != "5" {
			t.Errorf("answer %d %s retry_after_ms %d Retry-After %q; want 503 store_unavailable, 5000 and 5", rec.Code, env.Code, env.RetryAfterMS, rec.Header().Get("Retry-After"))
		}
	})
	t.Run("a Guard's accounts_unavailable carries the catalog's delay", func(t *testing.T) {
		c := newCase(t)
		c.opts["guard"] = httpwire.WithGuard(unknownGuard{cat: c.tb.Catalog})
		rec := serve(c.mustBuild(t), http.MethodGet, "/api/jobs/abc", "")
		if env := envelopeOf(t, rec); rec.Code != http.StatusServiceUnavailable || env.Code != "accounts_unavailable" || env.RetryAfterMS != 5000 || rec.Header().Get("Retry-After") != "5" {
			t.Errorf("answer %d %s retry_after_ms %d Retry-After %q; want 503 accounts_unavailable, 5000 and 5", rec.Code, env.Code, env.RetryAfterMS, rec.Header().Get("Retry-After"))
		}
	})
}

// A Spec's delay marks an app's or library's own 503 retryable, written by
// every writer in place of an Error's own; a NoEffect 503 without one is
// not retryable and keeps its writer's (al8-feed-outage-modes test 2).
func TestSpecRetryDelay(t *testing.T) {
	c := newCatalog(t, map[httpserver.ErrorCode]httpwire.Spec{
		"queue_down":        {Status: http.StatusServiceUnavailable, Remediation: "Wait for the queue to open, then retry.", NoEffect: true, RetryAfter: 10 * time.Second},
		"not_set_up":        {Status: http.StatusServiceUnavailable, Remediation: "Set the media root in Settings.", NoEffect: true},
		"store_unavailable": {Status: http.StatusServiceUnavailable, Remediation: "Wait for the notes file to open, then retry.", NoEffect: true},
	})
	for _, tc := range []struct {
		name   string
		code   httpserver.ErrorCode
		given  time.Duration
		header string
		ms     int64
	}{
		{"a library code's delay", "queue_down", 0, "10", 10000},
		{"a library code's delay replaces the Error's", "queue_down", 3 * time.Second, "10", 10000},
		{"a 503 without a delay carries none", "not_set_up", 0, "", 0},
		{"a 503 without a delay keeps its writer's", "not_set_up", 3 * time.Second, "3", 3000},
		{"new words on a built-in code keep its delay", "store_unavailable", 0, "5", 5000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec, env := writeOne(t, c, requestWithID(t, "req-1"), &httpwire.Error{Code: tc.code, Message: "x", RetryAfter: tc.given})
			if got := rec.Header().Get("Retry-After"); got != tc.header || env.RetryAfterMS != tc.ms {
				t.Errorf("Retry-After %q, retry_after_ms %d; want %q and %d", got, env.RetryAfterMS, tc.header, tc.ms)
			}
		})
	}
	t.Run("a handler's answer carries the delay", func(t *testing.T) {
		c := newCase(t)
		c.tb.Catalog = fixtureCatalog(t, map[httpserver.ErrorCode]httpwire.Spec{"jobs_down": {Status: http.StatusServiceUnavailable, Remediation: "Retry later.", NoEffect: true, RetryAfter: 10 * time.Second}})
		row(c.tb, "jobs.get").Owners = append(row(c.tb, "jobs.get").Owners, &httpwire.Owner{
			Name: "runner", Sentinels: map[string]error{"ErrJobsDown": errJobsDown},
			Codes: []httpwire.OwnerCode{{Err: errJobsDown, Code: "jobs_down"}},
		})
		c.binds["jobs.get"] = httpwire.Bind("jobs.get", func(context.Context, httpwire.Call[jobParams, noQ, noB, noH]) (job, error) {
			return job{}, &httpwire.Error{Code: "jobs_down", Message: "down", RetryAfter: time.Second}
		})
		rec := serve(c.mustBuild(t), http.MethodGet, "/api/jobs/abc", "")
		if env := envelopeOf(t, rec); env.Code != "jobs_down" || env.RetryAfterMS != 10000 || rec.Header().Get("Retry-After") != "10" {
			t.Errorf("answer %d %s retry_after_ms %d Retry-After %q; want jobs_down, 10000 and 10", rec.Code, env.Code, env.RetryAfterMS, rec.Header().Get("Retry-After"))
		}
	})
}

// NewCatalog refuses a delay where it would not make a code retryable as
// the wire reads one: on a code that is not a NoEffect 503, under a
// second, or on httpwire's or httpserver's own codes, whose delays are
// fixed (RFC 9110 section 10.2.3: Retry-After counts whole seconds).
func TestNewCatalogRefusesADelay(t *testing.T) {
	good := httpwire.Spec{Status: http.StatusServiceUnavailable, Remediation: "Retry later.", NoEffect: true, RetryAfter: 10 * time.Second}
	with := func(f func(*httpwire.Spec)) httpwire.Spec {
		s := good
		f(&s)
		return s
	}
	for _, tc := range []struct {
		name string
		code httpserver.ErrorCode
		spec httpwire.Spec
	}{
		{"not a 503", "queue_full", with(func(s *httpwire.Spec) { s.Status = http.StatusTooManyRequests })},
		{"not NoEffect", "queue_down", with(func(s *httpwire.Spec) { s.NoEffect = false })},
		{"under a second", "queue_down", with(func(s *httpwire.Spec) { s.RetryAfter = 999 * time.Millisecond })},
		{"negative", "queue_down", with(func(s *httpwire.Spec) { s.RetryAfter = -time.Second })},
		{"httpwire's own code", "store_unavailable", with(func(s *httpwire.Spec) { s.Remediation = "Wait." })},
		{"httpserver's own code", "timeout", httpwire.Spec{Status: http.StatusServiceUnavailable, Remediation: "Retry later.", RetryAfter: 10 * time.Second}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := httpwire.NewCatalog(map[httpserver.ErrorCode]httpwire.Spec{tc.code: tc.spec})
			if err == nil || c != nil || !strings.Contains(err.Error(), strconv.Quote(string(tc.code))) {
				t.Errorf("NewCatalog = %v, %v; want a refusal naming %q", c, err, tc.code)
			}
		})
	}
}
