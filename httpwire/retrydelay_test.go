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

	"github.com/cplieger/go/core/errcode"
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

// Every writer writes an Error's own positive wait, else its code's
// catalog default; a code without one carries the Error's alone.
func TestWriteErrorRetryDelay(t *testing.T) {
	c := newCatalog(t)
	for _, tc := range []struct {
		name   string
		code   errcode.Code
		given  time.Duration
		header string
		ms     int64
	}{
		{"store_unavailable carries 5 s", "store_unavailable", 0, "5", 5000},
		{"accounts_unavailable carries 5 s", "accounts_unavailable", 0, "5", 5000},
		{"idempotency_store_full carries a minute", "idempotency_store_full", 0, "60", 60000},
		{"sealing_key_unavailable carries 5 s", "sealing_key_unavailable", 0, "5", 5000},
		{"held_limit carries a second", "held_limit", 0, "1", 1000},
		{"rate_limited carries a second", "rate_limited", 0, "1", 1000},
		{"too_many_auth_failures carries a minute", "too_many_auth_failures", 0, "60", 60000},
		{"an Error's own wait takes the default's place", "store_unavailable", 30 * time.Second, "30", 30000},
		{"an Error's own wait on a 429", "rate_limited", 3 * time.Second, "3", 3000},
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
type unknownGuard struct{ fixtureGuard }

func (unknownGuard) Admit(*http.Request, string, httpwire.Access, bool) httpwire.Admission {
	return httpwire.Unknown()
}

func (unknownGuard) Codes(a httpwire.Access) []errcode.Code {
	return append(guardCodes(a), "accounts_unavailable")
}

// A store's outage reaches the wire through its owner, and a Guard's
// through its refusal, each with the catalog's delay.
func TestStoreCodesReachTheWireWithTheirDelay(t *testing.T) {
	t.Run("an owner's store_unavailable is NoEffect without PreLookup", func(t *testing.T) {
		c := newCase(t)
		row(c.tb, "job.get").Owners = append(row(c.tb, "job.get").Owners, storeOwner())
		c.binds["job.get"] = httpwire.Bind("job.get", func(context.Context, httpwire.Call[jobParams, noQ, noB, noH]) (job, error) {
			return job{}, errStoreClosed
		})
		api, err := c.build()
		if err != nil {
			t.Fatalf("New refused a row whose owner maps its store's could-not-begin error to store_unavailable: %v", err)
		}
		got := row(api.Table(), "job.get")
		if !slices.Contains(got.Errors, "store_unavailable") {
			t.Errorf("job.get's union %q lacks store_unavailable", got.Errors)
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
		c.opts["guard"] = httpwire.WithGuard(unknownGuard{})
		rec := serve(c.mustBuild(t), http.MethodGet, "/api/jobs/abc", "")
		if env := envelopeOf(t, rec); rec.Code != http.StatusServiceUnavailable || env.Code != "accounts_unavailable" || env.RetryAfterMS != 5000 || rec.Header().Get("Retry-After") != "5" {
			t.Errorf("answer %d %s retry_after_ms %d Retry-After %q; want 503 accounts_unavailable, 5000 and 5", rec.Code, env.Code, env.RetryAfterMS, rec.Header().Get("Retry-After"))
		}
	})
}

// A Spec's default wait marks an app's or library's own NoEffect 503
// retryable and gives its 429 a wait, written by every writer when the
// Error gives none; a NoEffect 503 without one is not retryable and keeps
// its writer's.
func TestSpecRetryDelay(t *testing.T) {
	c := newCatalog(t, map[errcode.Code]httpwire.Spec{
		"queue_down":        {Status: http.StatusServiceUnavailable, Remediation: "Wait for the queue to open, then retry.", NoEffect: true, RetryAfter: 10 * time.Second},
		"not_set_up":        {Status: http.StatusServiceUnavailable, Remediation: "Set the media root in Settings.", NoEffect: true},
		"store_unavailable": {Status: http.StatusServiceUnavailable, Remediation: "Wait for the notes file to open, then retry.", NoEffect: true},
		"queue_full":        {Status: http.StatusTooManyRequests, Remediation: "Wait for the queue to drain, then retry.", NoEffect: true, RetryAfter: 2 * time.Second},
	})
	for _, tc := range []struct {
		name   string
		code   errcode.Code
		given  time.Duration
		header string
		ms     int64
	}{
		{"a library code's delay", "queue_down", 0, "10", 10000},
		{"the Error's wait replaces a library code's default", "queue_down", 3 * time.Second, "3", 3000},
		{"a library 429's default", "queue_full", 0, "2", 2000},
		{"the Error's wait replaces a library 429's default", "queue_full", 7 * time.Second, "7", 7000},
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
	for name, tc := range map[string]struct {
		given  time.Duration
		header string
		ms     int64
	}{
		"a handler's answer carries the default": {0, "10", 10000},
		"a handler's own wait wins":              {time.Second, "1", 1000},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			c.tb.Catalog = fixtureCatalog(t, map[errcode.Code]httpwire.Spec{"jobs_down": {Status: http.StatusServiceUnavailable, Remediation: "Retry later.", NoEffect: true, RetryAfter: 10 * time.Second}})
			row(c.tb, "job.get").Owners = append(row(c.tb, "job.get").Owners, &httpwire.Owner{
				Name: "runner", Sentinels: map[string]error{"ErrJobsDown": errJobsDown},
				Codes: []httpwire.OwnerCode{{Err: errJobsDown, Code: "jobs_down"}},
			})
			c.binds["job.get"] = httpwire.Bind("job.get", func(context.Context, httpwire.Call[jobParams, noQ, noB, noH]) (job, error) {
				return job{}, &httpwire.Error{Code: "jobs_down", Message: "down", RetryAfter: tc.given}
			})
			rec := serve(c.mustBuild(t), http.MethodGet, "/api/jobs/abc", "")
			if env := envelopeOf(t, rec); env.Code != "jobs_down" || env.RetryAfterMS != tc.ms || rec.Header().Get("Retry-After") != tc.header {
				t.Errorf("answer %d %s retry_after_ms %d Retry-After %q; want jobs_down, %d and %s", rec.Code, env.Code, env.RetryAfterMS, rec.Header().Get("Retry-After"), tc.ms, tc.header)
			}
		})
	}
}

// NewCatalog refuses a default wait where the wire reads none: on a code
// that is neither a 429 nor a NoEffect 503, under a second, or on
// httpwire's or httpserver's own codes, whose defaults are fixed (RFC 9110
// section 10.2.3: Retry-After counts whole seconds); and it refuses an
// app's 429 without one.
func TestNewCatalogRefusesADelay(t *testing.T) {
	good := httpwire.Spec{Status: http.StatusServiceUnavailable, Remediation: "Retry later.", NoEffect: true, RetryAfter: 10 * time.Second}
	with := func(f func(*httpwire.Spec)) httpwire.Spec {
		s := good
		f(&s)
		return s
	}
	for _, tc := range []struct {
		name string
		code errcode.Code
		spec httpwire.Spec
	}{
		{"a 409", "queue_held", with(func(s *httpwire.Spec) { s.Status = http.StatusConflict })},
		{"a 429 with none", "queue_full", httpwire.Spec{Status: http.StatusTooManyRequests, Remediation: "Retry later.", NoEffect: true}},
		{"not NoEffect", "queue_down", with(func(s *httpwire.Spec) { s.NoEffect = false })},
		{"under a second", "queue_down", with(func(s *httpwire.Spec) { s.RetryAfter = 999 * time.Millisecond })},
		{"negative", "queue_down", with(func(s *httpwire.Spec) { s.RetryAfter = -time.Second })},
		{"httpwire's own code", "store_unavailable", with(func(s *httpwire.Spec) { s.Remediation = "Wait." })},
		{"httpserver's own code", "rate_limited", httpwire.Spec{Status: http.StatusTooManyRequests, Remediation: "Retry later.", NoEffect: true, PreLookup: true, RetryAfter: 10 * time.Second}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := httpwire.NewCatalog(map[errcode.Code]httpwire.Spec{tc.code: tc.spec})
			if err == nil || c != nil || !strings.Contains(err.Error(), strconv.Quote(string(tc.code))) {
				t.Errorf("NewCatalog = %v, %v; want a refusal naming %q", c, err, tc.code)
			}
		})
	}
}
