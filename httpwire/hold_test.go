package httpwire_test

import (
	"context"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
)

// heldWrite is a Held write row beside the fixture's events.wait, so a
// request can meet a stale Wire-Version or a refused body after the hold.
func heldWrite() httpwire.Endpoint {
	return httpwire.Endpoint{
		Name: "events.nudge", Method: http.MethodPost, Path: "/events/nudge", Summary: "Nudge", Description: "Nudges the waits.",
		Request: reflect.TypeFor[otherBody](), Response: reflect.TypeFor[nudge](), Access: session, Held: true,
		Codes: []httpserver.ErrorCode{"job_busy"},
	}
}

// busyGuard is the fixture guard also listing app_busy, an app's
// retryable 503 whose catalog entry carries a 10-second delay.
type busyGuard struct{ fixtureGuard }

func (busyGuard) Codes(a httpwire.Access) []httpserver.ErrorCode {
	return append(guardCodes(a), "app_busy")
}

// holdFixture counts what the hold sees and releases and what the
// handlers run; refusal is the hold's answer, nil admitting the request.
type holdFixture struct {
	api      *httpwire.API
	log      *logSink
	refusal  *httpwire.Error
	answer   func(context.Context) error // events.nudge's returned error
	seen     []httpwire.Principal
	releases int
	runs     int
}

func newHoldFixture(t *testing.T) *holdFixture {
	t.Helper()
	f := &holdFixture{log: &logSink{}, answer: func(context.Context) error { return nil }}
	c := newCase(t)
	c.tb.Catalog = fixtureCatalog(t, map[httpserver.ErrorCode]httpwire.Spec{
		"app_busy": {Status: http.StatusServiceUnavailable, Remediation: "Wait.", NoEffect: true, PreLookup: true, RetryAfter: 10 * time.Second},
	})
	c.tb.Endpoints = append(c.tb.Endpoints, heldWrite())
	c.binds["events.wait"] = httpwire.Bind("events.wait", func(context.Context, httpwire.Call[noP, noQ, noB, noH]) (httpwire.Status[nudge], error) {
		f.runs++
		return httpwire.Answer(http.StatusNoContent, nudge{}), nil
	})
	c.binds["events.nudge"] = httpwire.Bind("events.nudge", func(ctx context.Context, _ httpwire.Call[noP, noQ, otherBody, noH]) (nudge, error) {
		f.runs++
		return nudge{At: 1}, f.answer(ctx)
	})
	c.opts["guard"] = httpwire.WithGuard(busyGuard{})
	c.opts["hold"] = httpwire.WithHold(func(r *http.Request) (func(), *httpwire.Error) {
		f.seen = append(f.seen, httpwire.PrincipalOf(r.Context()))
		return func() { f.releases++ }, f.refusal
	})
	c.opts["logger"] = httpwire.WithLogger(slog.New(f.log))
	f.api = c.mustBuild(t)
	return f
}

func waitRequest() *http.Request { return request(http.MethodGet, "/api/events/wait", "") }

func nudgeRequest(body string, header ...string) *http.Request {
	return request(http.MethodPost, "/api/events/nudge", body, header...)
}

// al8-holds-upgrade "The hold", test 1: the hold returns a value, and the
// binder writes its refusal or runs the row under it.
func TestHoldReturnsAValue(t *testing.T) {
	t.Run("a held_limit refusal with its delay", func(t *testing.T) {
		f := newHoldFixture(t)
		f.refusal = &httpwire.Error{Code: "held_limit", Message: "too many waits", RetryAfter: 7 * time.Second}
		rec := answer(f.api, waitRequest())
		if env := envelopeOf(t, rec); rec.Code != http.StatusTooManyRequests || env.Code != "held_limit" || rec.Header().Get("Retry-After") != "7" {
			t.Errorf("answer %d %s Retry-After %q, want 429 held_limit with Retry-After 7", rec.Code, env.Code, rec.Header().Get("Retry-After"))
		}
		if f.runs != 0 || f.releases != 0 {
			t.Errorf("%d handler entries and %d releases, want none", f.runs, f.releases)
		}
	})
	t.Run("an admitted request runs once under the admitted principal", func(t *testing.T) {
		f := newHoldFixture(t)
		rec := answer(f.api, waitRequest())
		if rec.Code != http.StatusNoContent || f.runs != 1 {
			t.Errorf("answer %d after %d handler entries, want 204 after one", rec.Code, f.runs)
		}
		if len(f.seen) != 1 || f.seen[0].Kind() != httpwire.ShapeSession || f.seen[0].Credential() != "s:fixture" {
			t.Errorf("the hold saw %+v, want the one admitted session s:fixture", f.seen)
		}
	})
}

// al8-holds-upgrade "One membership check", test 2: a hold's refusal is
// written as returned only when its code is in the row's union, flagged
// NoEffect and PreLookup, and held_limit or a code not httpwire's own;
// else it answers internal_not_run, logged.
func TestHoldRefusalMembership(t *testing.T) {
	for name, c := range map[string]struct {
		req    func() *http.Request
		code   httpserver.ErrorCode
		want   httpserver.ErrorCode
		status int
		retry  string
	}{
		"held_limit": {waitRequest, "held_limit", "held_limit", http.StatusTooManyRequests, ""},
		"an app's 503 its guard lists, at its delay":           {waitRequest, "app_busy", "app_busy", http.StatusServiceUnavailable, "10"},
		"httpserver's code in the union":                       {func() *http.Request { return nudgeRequest(`{"name":"x"}`) }, "cross_origin_refused", "cross_origin_refused", http.StatusForbidden, ""},
		"a code outside the union":                             {waitRequest, "rate_limited", "internal_not_run", http.StatusInternalServerError, ""},
		"the row's code with neither flag":                     {func() *http.Request { return nudgeRequest(`{"name":"x"}`) }, "job_busy", "internal_not_run", http.StatusInternalServerError, ""},
		"a NoEffect code without PreLookup":                    {func() *http.Request { return nudgeRequest(`{"name":"x"}`) }, "invalid_body", "internal_not_run", http.StatusInternalServerError, ""},
		"wire_mismatch on a write":                             {func() *http.Request { return nudgeRequest(`{"name":"x"}`) }, "wire_mismatch", "internal_not_run", http.StatusInternalServerError, ""},
		"account_mismatch":                                     {waitRequest, "account_mismatch", "internal_not_run", http.StatusInternalServerError, ""},
		"a 401 the guard lists, which a hold cannot challenge": {waitRequest, "auth_required", "internal_not_run", http.StatusInternalServerError, ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := newHoldFixture(t)
			f.refusal = &httpwire.Error{Code: c.code, Message: "refused", RetryAfter: 3 * time.Second}
			rec := answer(f.api, c.req())
			env := envelopeOf(t, rec)
			if rec.Code != c.status || env.Code != c.want {
				t.Errorf("answer %d %s, want %d %s", rec.Code, env.Code, c.status, c.want)
			}
			if c.retry != "" && rec.Header().Get("Retry-After") != c.retry {
				t.Errorf("Retry-After %q, want %q", rec.Header().Get("Retry-After"), c.retry)
			}
			if f.runs != 0 || f.releases != 0 {
				t.Errorf("%d handler entries and %d releases, want none", f.runs, f.releases)
			}
			if logged := f.log.has("ERROR", "hold"); logged != (c.want == "internal_not_run") {
				t.Errorf("logged the hold's refusal %v, want %v: %q", logged, c.want == "internal_not_run", f.log.all())
			}
		})
	}
}

// al8-holds-upgrade "Release once", test 3: an admitted request's release
// runs once whatever ends it; the hold's own refusal releases nothing.
func TestHoldReleasesOnce(t *testing.T) {
	for name, c := range map[string]struct {
		answer   func(cancel context.CancelFunc) func(context.Context) error
		refusal  *httpwire.Error
		body     string
		header   []string
		runs     int
		releases int
	}{
		"a success":       {body: `{"name":"x"}`, runs: 1, releases: 1},
		"a handler error": {answer: returns(&httpwire.Error{Code: "job_busy"}), body: `{"name":"x"}`, runs: 1, releases: 1},
		"a handler panic": {answer: func(context.CancelFunc) func(context.Context) error {
			return func(context.Context) error { panic("the nudge failed") }
		}, body: `{"name":"x"}`, runs: 1, releases: 1},
		"a client cancellation": {answer: func(cancel context.CancelFunc) func(context.Context) error {
			return func(ctx context.Context) error { cancel(); return ctx.Err() }
		}, body: `{"name":"x"}`, runs: 1, releases: 1},
		"a stale Wire-Version": {body: `{"name":"x"}`, header: []string{"Wire-Version", "0000000000000000"}, releases: 1},
		"a malformed body":     {body: `{`, releases: 1},
		"the hold's refusal":   {refusal: &httpwire.Error{Code: "held_limit"}, body: `{"name":"x"}`},
	} {
		t.Run(name, func(t *testing.T) {
			f := newHoldFixture(t)
			f.refusal = c.refusal
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if c.answer != nil {
				f.answer = c.answer(cancel)
			}
			answer(f.api, nudgeRequest(c.body, c.header...).WithContext(ctx))
			if f.runs != c.runs || f.releases != c.releases {
				t.Errorf("%d handler entries and %d releases, want %d and %d", f.runs, f.releases, c.runs, c.releases)
			}
		})
	}
}

func returns(err error) func(context.CancelFunc) func(context.Context) error {
	return func(context.CancelFunc) func(context.Context) error {
		return func(context.Context) error { return err }
	}
}

// al8-holds-upgrade "The cap is the app's": held_limit enters only a Held
// row's union, never a Stream's or a Keyed row's that is not Held.
func TestHeldLimitOnlyOnHeldRows(t *testing.T) {
	tb := fixtureTable(t)
	tb.Endpoints = append(tb.Endpoints, heldWrite())
	got, err := httpwire.Derive(tb, guardCodes)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{
		"events.wait": true, "events.nudge": true, "live.stream": false, "jobs.start": false, "jobs.list": false,
	} {
		if has := slices.Contains(row(got, name).Errors, "held_limit"); has != want {
			t.Errorf("%s publishes held_limit %v, want %v", name, has, want)
		}
	}
}
