package httpwire_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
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

// endingGuard is the fixture guard with codes of its own, counting the calls
// that ended; the fixture's admission takes the place of its answer.
type endingGuard struct {
	f     *holdFixture
	codes func(httpwire.Access) []errcode.Code
	fixtureGuard
}

func (g endingGuard) Codes(a httpwire.Access) []errcode.Code { return g.codes(a) }

func (g endingGuard) Admit(r *http.Request, row string, a httpwire.Access, holds bool) httpwire.Admission {
	adm := g.fixtureGuard.Admit(r, row, a, holds)
	if g.f.admission != nil {
		adm = *g.f.admission
	}
	return adm.OnEnd(func() { g.f.first++ }).OnEnd(func() {
		g.f.ends++
		if g.f.atEnd != nil {
			g.f.atEnd()
		}
	})
}

// holdFixture counts what the hold sees and releases and what the
// handlers run; refusal is the hold's answer, nil admitting the request.
type holdFixture struct {
	api       *httpwire.API
	log       *logSink
	refusal   *httpwire.Error
	answer    func(context.Context) error // events.nudge's returned error
	admission *httpwire.Admission
	atEnd     func()
	seen      []httpwire.Principal
	releases  int
	runs      int
	returns   int // how often one of them returned
	ends      int
	first     int // how often the function of a guard within ran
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
		defer func() { f.returns++ }()
		return httpwire.Answer(http.StatusNoContent, nudge{}), nil
	})
	c.binds["events.nudge"] = httpwire.Bind("events.nudge", func(ctx context.Context, _ httpwire.Call[noP, noQ, otherBody, noH]) (nudge, error) {
		f.runs++
		defer func() { f.returns++ }()
		return nudge{At: 1}, f.answer(ctx)
	})
	c.binds["archive.export"] = bindHandler("archive.export", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		f.runs++
		defer func() { f.returns++ }()
		w.Header().Set("Content-Length", "2")
		_, _ = w.Write([]byte("ok"))
	}))
	c.opts["guard"] = httpwire.WithGuard(endingGuard{f: f, codes: busyGuard{}.Codes})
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

// A hold's code the row may not answer from it is replaced: by
// internal_not_run, which says that nothing ran, only where the catalog says
// the code leaves everything as it was, else by internal_error, also for a
// code the catalog does not hold and for internal_error itself.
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
		"a PreLookup code without NoEffect":                    {waitRequest, "app_counting", "internal_error", http.StatusInternalServerError, ""},
		"httpserver's code in the union":                       {func() *http.Request { return nudgeRequest(`{"name":"x"}`) }, "cross_origin_refused", "cross_origin_refused", http.StatusForbidden, "3"},
		"a code no catalog holds":                              {waitRequest, "app_bsuy", "internal_error", http.StatusInternalServerError, ""},
		"internal_error itself":                                {waitRequest, "internal_error", "internal_error", http.StatusInternalServerError, ""},
		"a code outside the union":                             {waitRequest, "rate_limited", "internal_not_run", http.StatusInternalServerError, ""},
		"the row's code with neither flag":                     {func() *http.Request { return nudgeRequest(`{"name":"x"}`) }, "job_running", "internal_error", http.StatusInternalServerError, ""},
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
			if logged := f.log.has("ERROR", "hold"); logged != (c.want != c.code || c.code == "internal_error") {
				t.Errorf("logged the hold's refusal %v, want %v: %q", logged, c.want != c.code || c.code == "internal_error", f.log.all())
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

func TestTheHoldJudgesAnIssuedRefusalByItsIssuedCode(t *testing.T) {
	for name, tc := range map[string]struct {
		guard   *httpwire.Error
		edit    errcode.Code
		status  int
		code    errcode.Code
		message string
	}{
		"an issued code the hold may not answer": {&httpwire.Error{Code: "app_counting", Message: "counted"}, "held_limit", http.StatusInternalServerError, "internal_error", ""},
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
			if logged := f.log.has("ERROR", "hold"); f.runs != 0 || f.releases != 0 || logged != (tc.code == "internal_error") {
				t.Errorf("%d handler entries, %d releases, the hold's ERROR line %v: %q; want none, none and %v", f.runs, f.releases, logged, f.log.all(), tc.code == "internal_error")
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
			if logged := f.log.has("ERROR", "httpwire.refusal.field_code_undeclared"); f.runs != 0 || logged != (tc.code == "internal_not_run") {
				t.Errorf("%d handler entries, the field code's ERROR line %v: %q; want none and %v", f.runs, logged, f.log.all(), tc.code == "internal_not_run")
			}
		})
	}
}

func TestTheHoldAndTheGuardHearTheEndOnce(t *testing.T) {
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
			if f.runs != c.runs || f.releases != c.releases || f.ends != 1 || f.first != 1 {
				t.Errorf("%d handler entries, %d releases and %d and %d ends for the two guards, want %d, %d, 1 and 1", f.runs, f.releases, f.ends, f.first, c.runs, c.releases)
			}
		})
	}
}

// A call that the guard or httpwire refuses ends for the guard too.
func TestTheGuardHearsTheEndOfARefusal(t *testing.T) {
	refused := httpwire.Refuse(httpwire.Anonymous(), &httpwire.Error{Code: "auth_required", Message: "sign in"}, `Cookie realm="fixture"`)
	key := httpwire.Admitted(t.Context(), httpwire.KeyPrincipal("k:a", nil), "key")
	for name, c := range map[string]struct {
		admission *httpwire.Admission
		header    []string
		status    int
	}{
		"the guard's own":                    {admission: &refused, status: http.StatusUnauthorized},
		"a principal the row does not admit": {admission: &key, status: http.StatusInternalServerError},
		"another account's page":             {header: []string{"Account-Expect", `"` + hintB + `"`}, status: http.StatusConflict},
	} {
		t.Run(name, func(t *testing.T) {
			f := newHoldFixture(t)
			f.admission = c.admission
			rec := answer(f.api, gated(nudgeRequest(`{"name":"x"}`, c.header...)))
			if rec.Code != c.status || f.runs != 0 || f.ends != 1 {
				t.Errorf("%d after %d handler entries and %d ends for the guard, want %d, none and 1", rec.Code, f.runs, f.ends, c.status)
			}
		})
	}
}

// A caller that has read its answer whole and asks again at once must not meet
// its own place still taken, and a place is not free while the handler runs.
func TestAPlaceIsFreeBeforeTheAnswerIsWhole(t *testing.T) {
	start := func() *http.Request {
		return request(http.MethodPost, "/api/jobs", `{"kind":"x"}`, "Idempotency-Key", testKey("k"), "Wire-Version", "1.0")
	}
	for name, c := range map[string]struct {
		req    *http.Request
		before *http.Request
		hold   *httpwire.Error
		answer func(context.CancelFunc) func(context.Context) error
		status int
	}{
		"a held row": {req: nudgeRequest(`{"name":"x"}`), status: http.StatusOK},
		"its error":  {req: nudgeRequest(`{"name":"x"}`), answer: returns(&httpwire.Error{Code: "job_running"}), status: http.StatusConflict},
		"its panic": {req: nudgeRequest(`{"name":"x"}`), answer: func(context.CancelFunc) func(context.Context) error {
			return func(context.Context) error { panic("no") }
		}, status: http.StatusInternalServerError},
		"a body it refuses":   {req: nudgeRequest(`{`), status: http.StatusBadRequest},
		"a caller too many":   {req: nudgeRequest(`{"name":"x"}`), hold: &httpwire.Error{Code: "held_limit", Message: "too many"}, status: http.StatusTooManyRequests},
		"a file":              {req: request(http.MethodPost, "/api/archive/export", ""), status: http.StatusOK},
		"a kept answer again": {req: start(), before: start(), status: http.StatusAccepted},
	} {
		t.Run(name, func(t *testing.T) {
			f := newHoldFixture(t)
			f.refusal = c.hold
			if c.answer != nil {
				f.answer = c.answer(nil)
			}
			if c.before != nil {
				if rec := answer(f.api, gated(c.before)); rec.Code != c.status {
					t.Fatalf("the first request answers %d", rec.Code)
				}
			}
			f.ends = 0
			rec := httptest.NewRecorder()
			sent, taken := -1, -1
			f.atEnd = func() { sent, taken = rec.Body.Len(), f.runs-f.returns+f.free() }
			f.api.ServeHTTP(rec, gated(c.req))
			if whole := rec.Body.Len(); rec.Code != c.status || f.ends != 1 || sent < 0 || sent >= whole {
				t.Errorf("%d: %d of %d bytes were out when the guard heard the end, %d times, want fewer than all, once, and %d", rec.Code, sent, whole, f.ends, c.status)
			}
			if taken != 0 {
				t.Errorf("%d handlers still ran or places were still taken when the guard heard the end", taken)
			}
		})
	}
}

// free is how many places of the hold are not given back.
func (f *holdFixture) free() int {
	if f.refusal != nil {
		return 0
	}
	return len(f.seen) - f.releases
}

// What a guard or a hold does at the end is its own: a panic there keeps
// neither the other from it nor the answer from the caller.
func TestAPanicAtTheEndChangesNoAnswer(t *testing.T) {
	c := newCase(t)
	ends, log := 0, &logSink{}
	c.opts["guard"] = httpwire.WithGuard(endingGuard{codes: guardCodes, f: &holdFixture{atEnd: func() { ends++; panic("the guard's end") }}})
	c.opts["hold"] = httpwire.WithHold(func(*http.Request) (func(), *httpwire.Error) {
		return func() { ends++; panic("the hold's end") }, nil
	})
	c.opts["logger"] = httpwire.WithLogger(slog.New(log))
	rec := answer(c.mustBuild(t), waitRequest())
	if rec.Code != http.StatusOK || ends != 2 {
		t.Errorf("%d after %d ends, want 200 and both", rec.Code, ends)
	}
	if !log.has("ERROR", "httpwire.release.panicked") {
		t.Errorf("the log says %q", log.all())
	}
}

// A stream keeps its place until its handler has returned, however long after
// the page is gone.
func TestAStreamKeepsItsPlaceWhileItsHandlerRuns(t *testing.T) {
	c := newCase(t)
	var ends, releases atomic.Int32
	c.opts["guard"] = httpwire.WithGuard(endingGuard{codes: guardCodes, f: &holdFixture{atEnd: func() { ends.Add(1) }}})
	c.opts["hold"] = httpwire.WithHold(func(*http.Request) (func(), *httpwire.Error) { return func() { releases.Add(1) }, nil })
	gone, back := make(chan struct{}), make(chan struct{})
	c.binds["live.stream"] = httpwire.BindStream("live.stream", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(": hello\n\n"))
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
		close(gone)
		<-back
	}))
	api := c.mustBuild(t)
	ctx, leave := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		api.ServeHTTP(httptest.NewRecorder(), request(http.MethodGet, "/api/stream", "").WithContext(ctx))
	}()
	leave()
	<-gone
	if e, r := ends.Load(), releases.Load(); e != 0 || r != 0 {
		t.Errorf("%d ends and %d places given back while the handler runs, want none", e, r)
	}
	close(back)
	<-done
	if e, r := ends.Load(), releases.Load(); e != 1 || r != 1 {
		t.Errorf("%d ends and %d places given back, want one of each", e, r)
	}
}

// Somebody counts the open streams: the guard, or the app's hold, which alone
// can for a Public row.
func TestNewWantsAPlaceForEachStream(t *testing.T) {
	for name, tc := range map[string]struct {
		access httpwire.Access
		guard  httpwire.Guard
		want   string
	}{
		"a guard that counts nothing":  {session, fixtureGuard{}, `row "live.stream": a Stream row needs WithHold, or a guard that counts what it holds (HoldGuard)`},
		"a guard that counts":          {session, holdingGuard{}, ""},
		"everybody, a guard or not":    {httpwire.Access{Class: httpwire.Public}, holdingGuard{}, `row "live.stream": a Stream row needs WithHold, since no guard knows its caller`},
		"everybody and a waiting call": {httpwire.Access{Class: httpwire.Public}, fixtureGuard{}, `row "events.wait": a Held row needs WithHold, or a guard`},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			row(c.tb, "live.stream").Access = tc.access
			c.opts["guard"] = httpwire.WithGuard(tc.guard)
			delete(c.opts, "hold")
			_, err := c.build()
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("New = %v, want %q", err, tc.want)
			}
		})
	}
}

type holdingGuard struct{ fixtureGuard }

func (holdingGuard) CountsHolds() {}

// The app's hold counts a stream as it counts a waiting call.
func TestAStreamRunsUnderTheHold(t *testing.T) {
	for name, access := range map[string]httpwire.Access{"for a session": session, "for everybody": {Class: httpwire.Public}} {
		for _, refusal := range []*httpwire.Error{nil, {Code: "held_limit", Message: "too many"}} {
			t.Run(fmt.Sprintf("%s, refused %v", name, refusal != nil), func(t *testing.T) {
				c, asked, released := newCase(t), 0, 0
				row(c.tb, "live.stream").Access = access
				c.opts["hold"] = httpwire.WithHold(func(*http.Request) (func(), *httpwire.Error) {
					asked++
					return func() { released++ }, refusal
				})
				rec := answer(c.mustBuild(t), request(http.MethodGet, "/api/stream", ""))
				want, back := http.StatusOK, 1
				if refusal != nil {
					want, back = http.StatusTooManyRequests, 0
				}
				if rec.Code != want || asked != 1 || released != back {
					t.Errorf("%d after %d questions and %d places given back, want %d, 1 and %d", rec.Code, asked, released, want, back)
				}
			})
		}
	}
}

// A right on a row for people is the guard's to check, and its refusal is one
// of the row's codes.
func TestASessionRowAsksForARight(t *testing.T) {
	c := newCase(t)
	row(c.tb, "job.get").Access = httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}, Scope: "read"}
	api := c.mustBuild(t)
	if rec := answer(api, request(http.MethodGet, "/api/jobs/one", "")); rec.Code != http.StatusOK {
		t.Errorf("with the right: %d", rec.Code)
	}
	rec := answer(api, request(http.MethodGet, "/api/jobs/one", "", "Without-Scope", "1"))
	if env := envelopeOf(t, rec); rec.Code != http.StatusForbidden || env.Code != "auth_forbidden" {
		t.Errorf("without it: %d %s, want 403 auth_forbidden", rec.Code, env.Code)
	}
}

func returns(err error) func(context.CancelFunc) func(context.Context) error {
	return func(context.CancelFunc) func(context.Context) error {
		return func(context.Context) error { return err }
	}
}

func TestHeldLimitOnlyOnRowsThatHold(t *testing.T) {
	tb := fixtureTable(t)
	tb.Endpoints = append(tb.Endpoints, heldWrite())
	got, err := httpwire.Derive(described(tb), guardCodes)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{
		"events.wait": true, "events.nudge": true, "live.stream": true, "jobs.start": false, "jobs.list": false,
	} {
		if has := slices.Contains(row(got, name).Errors, "held_limit"); has != want {
			t.Errorf("%s publishes held_limit %v, want %v", name, has, want)
		}
	}
}
