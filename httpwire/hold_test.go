package httpwire_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpwire"
)

// heldWrite is a Held write row beside the fixture's events.wait, so a
// request can meet a stale Wire-Version or a refused body after the hold.
func heldWrite() httpwire.Endpoint {
	return httpwire.Endpoint{
		Name: "events.nudge", Method: http.MethodPost, Path: "/events/nudge", Summary: "Nudge", Description: "Nudges the waits.",
		Request: reflect.TypeFor[otherBody](), Response: reflect.TypeFor[nudge](), Access: session, Held: true,
		Codes: []errcode.Code{"job_running"},
	}
}

// busyGuard is the fixture guard also listing app_busy, an app's
// retryable 503 whose catalog entry carries a 10-second default, and
// app_counting, a 429 that counts the request it refuses.
type busyGuard struct{ fixtureGuard }

func (busyGuard) Codes(a httpwire.Access) []errcode.Code {
	return append(guardCodes(a), "app_busy", "app_counting")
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
	c.tb.Catalog = fixtureCatalog(t, map[errcode.Code]httpwire.Spec{
		"app_busy":     {Status: http.StatusServiceUnavailable, Remediation: "Wait.", NoEffect: true, PreLookup: true, RetryAfter: 10 * time.Second},
		"app_counting": {Status: http.StatusTooManyRequests, Remediation: "Wait.", PreLookup: true, RetryAfter: time.Second},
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

// The hold returns a value, and the binder writes its refusal or runs the row under it.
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

func TestHoldRefusalMembership(t *testing.T) {
	for name, c := range map[string]struct {
		req    func() *http.Request
		code   errcode.Code
		want   errcode.Code
		status int
		retry  string
	}{
		"held_limit": {waitRequest, "held_limit", "held_limit", http.StatusTooManyRequests, "3"},
		"an app's 503 its guard lists, at the hold's wait":     {waitRequest, "app_busy", "app_busy", http.StatusServiceUnavailable, "3"},
		"a PreLookup code without NoEffect":                    {waitRequest, "app_counting", "internal_not_run", http.StatusInternalServerError, ""},
		"httpserver's code in the union":                       {func() *http.Request { return nudgeRequest(`{"name":"x"}`) }, "cross_origin_refused", "cross_origin_refused", http.StatusForbidden, "3"},
		"a code outside the union":                             {waitRequest, "rate_limited", "internal_not_run", http.StatusInternalServerError, ""},
		"the row's code with neither flag":                     {func() *http.Request { return nudgeRequest(`{"name":"x"}`) }, "job_running", "internal_not_run", http.StatusInternalServerError, ""},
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
			ms := int64(0)
			if c.retry != "" {
				n, _ := strconv.Atoi(c.retry)
				ms = int64(n) * 1000
			}
			var want []string
			if c.retry != "" {
				want = []string{c.retry}
			}
			if got := rec.Header().Values("Retry-After"); !slices.Equal(got, want) || env.RetryAfterMS != ms {
				t.Errorf("Retry-After %q, retry_after_ms %d; want %q and %d", got, env.RetryAfterMS, want, ms)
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

// personAs is busyGuard deciding every person-only action with refusal.
type personAs struct {
	busyGuard
	refusal *httpwire.Error
}

func (g personAs) Person(context.Context, string) error { return g.refusal }

// A hold returning RequirePerson's refusal is judged by the code the binder
// issued, whatever the hold set on it, and one it may answer is written
// from the binder's copy: app_counting, PreLookup without NoEffect,
// answers internal_not_run though the hold recoded it held_limit, and
// app_busy answers as the guard gave it though the hold recoded it
// app_counting.
func TestTheHoldJudgesAnIssuedRefusalByItsIssuedCode(t *testing.T) {
	for name, tc := range map[string]struct {
		guard   *httpwire.Error
		edit    errcode.Code
		status  int
		code    errcode.Code
		message string
	}{
		"an issued code the hold may not answer": {&httpwire.Error{Code: "app_counting", Message: "counted"}, "held_limit", http.StatusInternalServerError, "internal_not_run", ""},
		"an issued code the hold may answer":     {&httpwire.Error{Code: "app_busy", Message: "busy"}, "app_counting", http.StatusServiceUnavailable, "app_busy", "busy"},
	} {
		t.Run(name, func(t *testing.T) {
			f := &holdFixture{log: &logSink{}}
			c := newCase(t)
			c.tb.Catalog = fixtureCatalog(t, map[errcode.Code]httpwire.Spec{
				"app_busy":     {Status: http.StatusServiceUnavailable, Remediation: "Wait.", NoEffect: true, PreLookup: true, RetryAfter: 10 * time.Second},
				"app_counting": {Status: http.StatusTooManyRequests, Remediation: "Wait.", PreLookup: true, RetryAfter: time.Second},
			})
			ep := heldWrite()
			ep.PersonActions = []string{"events_nudge"}
			c.tb.Endpoints = append(c.tb.Endpoints, ep)
			c.binds["events.nudge"] = httpwire.Bind("events.nudge", func(context.Context, httpwire.Call[noP, noQ, otherBody, noH]) (nudge, error) {
				f.runs++
				return nudge{At: 1}, nil
			})
			c.opts["guard"] = httpwire.WithGuard(personAs{refusal: tc.guard})
			var issued errcode.Code
			c.opts["hold"] = httpwire.WithHold(func(r *http.Request) (func(), *httpwire.Error) {
				e, _ := errors.AsType[*httpwire.Error](httpwire.RequirePerson(r.Context(), "events_nudge"))
				if e != nil {
					issued = e.Code
					e.Code, e.Message = tc.edit, "edited"
				}
				return func() { f.releases++ }, e
			})
			c.opts["logger"] = httpwire.WithLogger(slog.New(f.log))
			rec := answer(c.mustBuild(t), nudgeRequest(`{"name":"x"}`))
			if issued != tc.guard.Code {
				t.Fatalf("RequirePerson refused with %q, want the guard's %q", issued, tc.guard.Code)
			}
			env := envelopeOf(t, rec)
			if rec.Code != tc.status || env.Code != tc.code || tc.message != "" && env.Message != tc.message {
				t.Errorf("answered %d %s, want %d %s %q", rec.Code, rec.Body, tc.status, tc.code, tc.message)
			}
			if logged := f.log.has("ERROR", "hold"); f.runs != 0 || f.releases != 0 || logged != (tc.code == "internal_not_run") {
				t.Errorf("%d handler entries, %d releases, the hold's ERROR line %v: %q; want none, none and %v", f.runs, f.releases, logged, f.log.all(), tc.code == "internal_not_run")
			}
		})
	}
}

// fieldGuard is busyGuard refusing every request at admission with refusal.
type fieldGuard struct {
	busyGuard
	refusal *httpwire.Error
}

func (g fieldGuard) Admit(*http.Request, string, httpwire.Access, bool) httpwire.Admission {
	return httpwire.Refuse(httpwire.SessionPrincipal("s:x", hintA, nil), g.refusal, "")
}

// A refusal written before the row's decode, the guard's or the hold's, is
// judged against its row: a field whose code is in the row's union is sent
// with the refusal, and one whose code is not answers a failure, logged.
func TestARefusalBeforeTheDecodeTakesTheRowsFieldCodes(t *testing.T) {
	ofRow := []errcode.Field{{Path: "name", Code: "job_running"}}
	offRow := []errcode.Field{{Path: "name", Code: "app_other"}}
	for name, tc := range map[string]struct {
		admit, hold *httpwire.Error
		status      int
		code        errcode.Code
	}{
		"the hold, a code of the row":   {hold: &httpwire.Error{Code: "app_busy", Message: "busy", Fields: ofRow}, status: http.StatusServiceUnavailable, code: "app_busy"},
		"the hold, a code off the row":  {hold: &httpwire.Error{Code: "app_busy", Message: "busy", Fields: offRow}, status: http.StatusInternalServerError, code: "internal_not_run"},
		"the guard, a code of the row":  {admit: &httpwire.Error{Code: "app_busy", Message: "busy", Fields: ofRow}, status: http.StatusServiceUnavailable, code: "app_busy"},
		"the guard, a code off the row": {admit: &httpwire.Error{Code: "app_busy", Message: "busy", Fields: offRow}, status: http.StatusInternalServerError, code: "internal_not_run"},
	} {
		t.Run(name, func(t *testing.T) {
			f := &holdFixture{log: &logSink{}}
			c := newCase(t)
			c.tb.Catalog = fixtureCatalog(t, map[errcode.Code]httpwire.Spec{
				"app_busy":     {Status: http.StatusServiceUnavailable, Remediation: "Wait.", NoEffect: true, PreLookup: true, RetryAfter: 10 * time.Second},
				"app_counting": {Status: http.StatusTooManyRequests, Remediation: "Wait.", PreLookup: true, RetryAfter: time.Second},
				"app_other":    {Status: http.StatusConflict, Remediation: "Look again."},
			})
			c.tb.Endpoints = append(c.tb.Endpoints, heldWrite())
			c.binds["events.nudge"] = httpwire.Bind("events.nudge", func(context.Context, httpwire.Call[noP, noQ, otherBody, noH]) (nudge, error) {
				f.runs++
				return nudge{At: 1}, nil
			})
			if tc.admit != nil {
				c.opts["guard"] = httpwire.WithGuard(fieldGuard{refusal: tc.admit})
			} else {
				c.opts["guard"] = httpwire.WithGuard(busyGuard{})
			}
			c.opts["hold"] = httpwire.WithHold(func(*http.Request) (func(), *httpwire.Error) { return nil, tc.hold })
			c.opts["logger"] = httpwire.WithLogger(slog.New(f.log))
			rec := answer(c.mustBuild(t), nudgeRequest(`{"name":"x"}`))
			env := envelopeOf(t, rec)
			if rec.Code != tc.status || env.Code != tc.code {
				t.Fatalf("answered %d %s, want %d %s", rec.Code, rec.Body, tc.status, tc.code)
			}
			if tc.code != "internal_not_run" && (len(env.Fields) != 1 || env.Fields[0].Path != "name" || env.Fields[0].Code != "job_running") {
				t.Errorf("fields %+v, want the one name field coded job_running", env.Fields)
			}
			if logged := f.log.has("ERROR", "field code"); f.runs != 0 || logged != (tc.code == "internal_not_run") {
				t.Errorf("%d handler entries, the field code's ERROR line %v: %q; want none and %v", f.runs, logged, f.log.all(), tc.code == "internal_not_run")
			}
		})
	}
}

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
		"a handler error": {answer: returns(&httpwire.Error{Code: "job_running"}), body: `{"name":"x"}`, runs: 1, releases: 1},
		"a handler panic": {answer: func(context.CancelFunc) func(context.Context) error {
			return func(context.Context) error { panic("the nudge failed") }
		}, body: `{"name":"x"}`, runs: 1, releases: 1},
		"a client cancellation": {answer: func(cancel context.CancelFunc) func(context.Context) error {
			return func(ctx context.Context) error { cancel(); return ctx.Err() }
		}, body: `{"name":"x"}`, runs: 1, releases: 1},
		"a stale Wire-Version":                       {body: `{"name":"x"}`, header: []string{"Wire-Version", "0000000000000000"}, releases: 1},
		"a malformed body":                           {body: `{`, releases: 1},
		"the hold's refusal returned with a release": {refusal: &httpwire.Error{Code: "held_limit"}, body: `{"name":"x"}`},
	} {
		t.Run(name, func(t *testing.T) {
			f := newHoldFixture(t)
			f.refusal = c.refusal
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if c.answer != nil {
				f.answer = c.answer(cancel)
			}
			answer(f.api, gated(nudgeRequest(c.body, c.header...).WithContext(ctx)))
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

func TestHeldLimitOnlyOnHeldRows(t *testing.T) {
	tb := fixtureTable(t)
	tb.Endpoints = append(tb.Endpoints, heldWrite())
	got, err := httpwire.Derive(described(tb), guardCodes)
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
