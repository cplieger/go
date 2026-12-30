package httpwire_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
)

// orderGuard records each row it admits a request of, refuses one
// carrying the header Refuse with auth_required, and admits one carrying
// X-Key as that key.
type orderGuard struct {
	fixtureGuard
	ran *[]string
}

func (g orderGuard) Admit(r *http.Request, row string, a httpwire.Access, holds bool) httpwire.Admission {
	*g.ran = append(*g.ran, row)
	switch k := r.Header.Get("X-Key"); {
	case r.Header.Get("Refuse") != "":
		return httpwire.Refuse(httpwire.Anonymous(), &httpwire.Error{Code: "auth_required", Message: "sign in"}, `Cookie realm="fixture"`)
	case k != "" && a.Class != httpwire.Public:
		return httpwire.Admitted(r.Context(), httpwire.KeyPrincipal(k, nil), "key")
	}
	return g.fixtureGuard.Admit(r, row, a, holds)
}

// orderCase is the fixture table under orderGuard, each handler recording
// that it ran.
type orderCase struct {
	*apiCase
	guarded []string
	handled []string
}

func newOrderCase(t *testing.T) *orderCase {
	t.Helper()
	o := &orderCase{apiCase: newCase(t)}
	o.opts["guard"] = httpwire.WithGuard(orderGuard{ran: &o.guarded})
	o.binds["jobs.list"] = httpwire.Bind("jobs.list", func(context.Context, httpwire.Call[noP, jobsQuery, noB, noH]) (httpwire.List[job], error) {
		o.handled = append(o.handled, "jobs.list")
		return httpwire.List[job]{}, nil
	})
	o.binds["job.get"] = httpwire.Bind("job.get", func(context.Context, httpwire.Call[jobParams, noQ, noB, noH]) (job, error) {
		o.handled = append(o.handled, "job.get")
		return job{ID: "one"}, nil
	})
	o.binds["settings.save"] = httpwire.Bind("settings.save", func(context.Context, httpwire.Call[noP, noQ, otherBody, noH]) (httpwire.None, error) {
		o.handled = append(o.handled, "settings.save")
		return httpwire.None{}, nil
	})
	o.binds["events.wait"] = httpwire.Bind("events.wait", func(context.Context, httpwire.Call[noP, noQ, noB, noH]) (httpwire.Status[nudge], error) {
		o.handled = append(o.handled, "events.wait")
		return httpwire.Answer(http.StatusNoContent, nudge{}), nil
	})
	return o
}

func request(method, target, body string, header ...string) *http.Request {
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, target, nil)
	} else {
		r = httptest.NewRequest(method, target, strings.NewReader(body))
	}
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Add(header[i], header[i+1])
	}
	if r.Header.Get("Content-Type") == "" && method != http.MethodGet && method != http.MethodHead {
		r.Header.Set("Content-Type", "application/json")
	}
	expectSession(r)
	return gated(r)
}

// gated marks r as passed by a gate whose cross-origin check covers every
// write, as httpserver's HTTPSGate does for any table's names, unless it
// carries the header Ungated, which it then drops.
func gated(r *http.Request) *http.Request {
	if r.Header.Get("Ungated") != "" {
		r.Header.Del("Ungated")
		return r
	}
	return r.WithContext(httpserver.WithTestAuthorityCovering(r.Context(), "example.com", httpserver.CredentialNames{EveryWrite: true}))
}

// gatedRequest is httptest.NewRequest under gated.
func gatedRequest(method, target string, body io.Reader) *http.Request {
	return gated(httptest.NewRequest(method, target, body))
}

// gateHandler passes each request to h as gated does.
func gateHandler(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, gated(r)) })
}

func answer(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func TestUngatedWriteIsRefusedBeforeTheGuard(t *testing.T) {
	t.Run("a table write row", func(t *testing.T) {
		o := newOrderCase(t)
		rec := answer(o.mustBuild(t), request(http.MethodPut, "/api/settings", `{"name":"x"}`, "Ungated", "1"))
		if env := envelopeOf(t, rec); rec.Code != http.StatusInternalServerError || env.Code != "internal_not_run" {
			t.Errorf("answer %d %s, want 500 internal_not_run", rec.Code, env.Code)
		}
		if len(o.guarded) != 0 || len(o.handled) != 0 {
			t.Errorf("the guard ran for %v and the handler for %v", o.guarded, o.handled)
		}
	})
	t.Run("a same-origin write passes", func(t *testing.T) {
		o := newOrderCase(t)
		if rec := answer(o.mustBuild(t), request(http.MethodPut, "/api/settings", `{"name":"x"}`, "Sec-Fetch-Site", "same-origin", "If-Match", fixtureIfMatch)); rec.Code != http.StatusNoContent {
			t.Errorf("answer %d %q", rec.Code, rec.Body.String())
		}
	})
	t.Run("a cross-site read passes", func(t *testing.T) {
		o := newOrderCase(t)
		if rec := answer(o.mustBuild(t), request(http.MethodGet, "/api/jobs", "", "Sec-Fetch-Site", "cross-site")); rec.Code != http.StatusOK {
			t.Errorf("answer %d %q", rec.Code, rec.Body.String())
		}
	})
}

const floorLine = "This server needs client 2 or later."

func floorOption() httpwire.Option {
	return httpwire.WithClientFloor(httpwire.ClientFloor{
		Below:   func(v string) bool { return v < "2" },
		Message: floorLine,
	})
}

// requiredFloor is floorOption whose header is required on a request
// carrying the header Require.
func requiredFloor() httpwire.Option {
	return httpwire.WithClientFloor(httpwire.ClientFloor{
		Below:    func(v string) bool { return v < "2" },
		Message:  floorLine,
		Required: func(r *http.Request) bool { return r.Header.Get("Require") != "" },
	})
}

func TestClientFloorRequired(t *testing.T) {
	t.Run("a required header that is missing", func(t *testing.T) {
		o := newOrderCase(t)
		o.opts["floor"] = requiredFloor()
		rec := answer(o.mustBuild(t), request(http.MethodGet, "/api/jobs", "", "Require", "yes"))
		env := envelopeOf(t, rec)
		if rec.Code != http.StatusBadRequest || env.Code != "upgrade_required" || env.Message != floorLine {
			t.Errorf("answer %d %s %q, want 400 upgrade_required with the floor's line", rec.Code, env.Code, env.Message)
		}
		if len(o.guarded) != 0 || len(o.handled) != 0 {
			t.Errorf("the guard ran for %v and the handler for %v", o.guarded, o.handled)
		}
	})
	t.Run("a required header below the floor", func(t *testing.T) {
		o := newOrderCase(t)
		o.opts["floor"] = requiredFloor()
		rec := answer(o.mustBuild(t), request(http.MethodGet, "/api/jobs", "", "Require", "yes", "Client-Version", "1"))
		if env := envelopeOf(t, rec); env.Code != "upgrade_required" || env.Message != floorLine {
			t.Errorf("answer %d %s %q", rec.Code, env.Code, env.Message)
		}
	})
	t.Run("only an old header where one is required", func(t *testing.T) {
		o := newOrderCase(t)
		o.opts["floor"] = requiredFloor()
		rec := answer(o.mustBuild(t), request(http.MethodGet, "/api/jobs", "", "Require", "yes", "Fixture-Version", "2"))
		if env := envelopeOf(t, rec); env.Code != "upgrade_required" || len(o.handled) != 0 {
			t.Errorf("answer %d %s, handler ran for %v; want upgrade_required, since only Client-Version names a version", rec.Code, env.Code, o.handled)
		}
	})
	for name, tc := range map[string]struct {
		floor  httpwire.Option
		header []string
	}{
		"a required header at the floor": {requiredFloor(), []string{"Require", "yes", "Client-Version", "2"}},
		"a header not required, missing": {requiredFloor(), nil},
		"a nil Required, header missing": {floorOption(), []string{"Require", "yes"}},
	} {
		t.Run(name, func(t *testing.T) {
			o := newOrderCase(t)
			o.opts["floor"] = tc.floor
			if rec := answer(o.mustBuild(t), request(http.MethodGet, "/api/jobs", "", tc.header...)); rec.Code != http.StatusOK || len(o.handled) != 1 {
				t.Errorf("answer %d %q, handler ran for %v", rec.Code, rec.Body.String(), o.handled)
			}
		})
	}
}

// TestClientFloorUnmatched holds the floor to requests no row matches, so
// an old client calling a path that is gone reads the install line.
func TestClientFloorUnmatched(t *testing.T) {
	for name, tc := range map[string]struct {
		floor  httpwire.Option
		method string
		target string
		header []string
		want   errcode.Code
	}{
		"a path no row has, below the floor":     {floorOption(), http.MethodGet, "/api/gone", []string{"Client-Version", "1"}, "upgrade_required"},
		"a path no row has, at the floor":        {floorOption(), http.MethodGet, "/api/gone", []string{"Client-Version", "2"}, "not_found"},
		"a path outside the prefix, below":       {floorOption(), http.MethodGet, "/other", []string{"Client-Version", "1"}, "upgrade_required"},
		"a method no row has, below the floor":   {floorOption(), http.MethodDelete, "/api/jobs", []string{"Client-Version", "1"}, "upgrade_required"},
		"a method no row has, at the floor":      {floorOption(), http.MethodDelete, "/api/jobs", []string{"Client-Version", "2"}, "method_not_allowed"},
		"a required header missing, no row":      {requiredFloor(), http.MethodGet, "/api/gone", []string{"Require", "yes"}, "upgrade_required"},
		"a header not required, missing, no row": {requiredFloor(), http.MethodGet, "/api/gone", nil, "not_found"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCase(t)
			c.opts["floor"] = tc.floor
			rec := answer(c.mustBuild(t), request(tc.method, tc.target, "", tc.header...))
			if env := envelopeOf(t, rec); env.Code != tc.want {
				t.Errorf("answer %d %s %q, want %s", rec.Code, env.Code, env.Message, tc.want)
			}
		})
	}
	t.Run("the message is the floor's", func(t *testing.T) {
		c := newCase(t)
		c.opts["floor"] = floorOption()
		rec := answer(c.mustBuild(t), request(http.MethodGet, "/api/gone", "", "Client-Version", "1"))
		if env := envelopeOf(t, rec); rec.Code != http.StatusBadRequest || env.Message != floorLine {
			t.Errorf("answer %d %q, want 400 with %q", rec.Code, env.Message, floorLine)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("Cache-Control = %q, want no-store", got)
		}
	})
	t.Run("without WithClientFloor", func(t *testing.T) {
		c := newCase(t)
		c.tb.ClientVersion = false
		delete(c.opts, "floor")
		rec := answer(c.mustBuild(t), request(http.MethodGet, "/api/gone", "", "Client-Version", "1"))
		if env := envelopeOf(t, rec); env.Code != "not_found" {
			t.Errorf("answer %d %s, want not_found", rec.Code, env.Code)
		}
	})
}

func TestClientFloorRefusesBeforeTheGuard(t *testing.T) {
	t.Run("a client below the floor", func(t *testing.T) {
		o := newOrderCase(t)
		o.opts["floor"] = floorOption()
		rec := answer(o.mustBuild(t), request(http.MethodGet, "/api/jobs", "", "Client-Version", "1.4", "Refuse", "yes"))
		env := envelopeOf(t, rec)
		if rec.Code != http.StatusBadRequest || env.Code != "upgrade_required" || env.Message != floorLine {
			t.Errorf("answer %d %s %q", rec.Code, env.Code, env.Message)
		}
		if rec.Header().Get("Upgrade") != "" {
			t.Errorf("Upgrade = %q, want none", rec.Header().Get("Upgrade"))
		}
		if len(o.guarded) != 0 || len(o.handled) != 0 {
			t.Errorf("the guard ran for %v and the handler for %v", o.guarded, o.handled)
		}
	})
	t.Run("any value below the floor refuses", func(t *testing.T) {
		o := newOrderCase(t)
		o.opts["floor"] = floorOption()
		rec := answer(o.mustBuild(t), request(http.MethodGet, "/api/jobs", "", "Client-Version", "3", "Client-Version", "1"))
		if env := envelopeOf(t, rec); env.Code != "upgrade_required" {
			t.Errorf("answer %d %s", rec.Code, env.Code)
		}
	})
	for name, header := range map[string][]string{
		"a client at the floor": {"Client-Version", "2"},
		"no Client-Version":     nil,
		"only an old header":    {"Fixture-Version", "1"},
	} {
		t.Run(name, func(t *testing.T) {
			o := newOrderCase(t)
			o.opts["floor"] = floorOption()
			if rec := answer(o.mustBuild(t), request(http.MethodGet, "/api/jobs", "", header...)); rec.Code != http.StatusOK {
				t.Errorf("answer %d %q", rec.Code, rec.Body.String())
			}
		})
	}
	t.Run("the floor comes before the cross-origin check", func(t *testing.T) {
		o := newOrderCase(t)
		o.opts["floor"] = floorOption()
		rec := answer(o.mustBuild(t), request(http.MethodPut, "/api/settings", `{"name":"x"}`, "Cookie", "sid=s1", "Sec-Fetch-Site", "cross-site", "Client-Version", "1", "Ungated", "1"))
		if env := envelopeOf(t, rec); env.Code != "upgrade_required" {
			t.Errorf("answer %d %s, want upgrade_required", rec.Code, env.Code)
		}
	})
}

func TestGuardRunsBeforeDecoding(t *testing.T) {
	o := newOrderCase(t)
	api := o.mustBuild(t)
	for name, r := range map[string]*http.Request{
		"a bad body":   request(http.MethodPut, "/api/settings", `{"zz":1}`, "Refuse", "yes"),
		"a bad query":  request(http.MethodGet, "/api/jobs?zz=1", "", "Refuse", "yes"),
		"a stream row": request(http.MethodGet, "/api/stream", "", "Refuse", "yes"),
	} {
		t.Run(name, func(t *testing.T) {
			rec := answer(api, r)
			if env := envelopeOf(t, rec); rec.Code != http.StatusUnauthorized || env.Code != "auth_required" {
				t.Errorf("answer %d %s, want the guard's 401 auth_required", rec.Code, env.Code)
			}
		})
	}
	if len(o.handled) != 0 {
		t.Errorf("a handler ran: %v", o.handled)
	}
}

// An empty cursor owner on a protected row is the wiring fault it is:
// internal_not_run, logged, before any decode.
func TestEmptyOwnerIsInternalNotRun(t *testing.T) {
	for name, opt := range map[string]func(c *orderCase){
		"the cursor owner": func(c *orderCase) {
			c.opts["cursorOwner"] = httpwire.WithCursorOwner(func(httpwire.Principal) string { return "" })
		},
	} {
		t.Run(name, func(t *testing.T) {
			o := newOrderCase(t)
			opt(o)
			sink := &logSink{}
			o.opts["logger"] = httpwire.WithLogger(slog.New(sink))
			api := o.mustBuild(t)
			rec := answer(api, request(http.MethodGet, "/api/jobs?zz=1", ""))
			env := envelopeOf(t, rec)
			if rec.Code != http.StatusInternalServerError || env.Code != "internal_not_run" || len(env.Fields) != 0 {
				t.Errorf("answer %d %s %v, want 500 internal_not_run before any decode", rec.Code, env.Code, env.Fields)
			}
			if len(o.guarded) != 1 || len(o.handled) != 0 {
				t.Errorf("guarded %v, handled %v; want the guard once and no handler", o.guarded, o.handled)
			}
			if !sink.has("ERROR", `row=jobs.list`) {
				t.Errorf("no ERROR line names the row: %v", sink.all())
			}
			if rec := answer(api, request(http.MethodGet, "/api/sso", "")); rec.Code != http.StatusFound {
				t.Errorf("a Public row answered %d; the empty answer is its own", rec.Code)
			}
		})
	}
}

// keyRateCase makes job.get admit a key, which orderGuard admits from the
// X-Key header, under a limiter of one token per interval.
func keyRateCase(t *testing.T, interval time.Duration) *orderCase {
	t.Helper()
	o := newOrderCase(t)
	acceptKey(t, o.apiCase)
	l, err := httpserver.NewKeyedRateLimiter(httpserver.KeyedRate{Burst: 1, Interval: interval})
	if err != nil {
		t.Fatal(err)
	}
	o.opts["keyRate"] = httpwire.WithKeyRate(l)
	return o
}

func TestKeyRate(t *testing.T) {
	t.Run("a key past its bucket", func(t *testing.T) {
		o := keyRateCase(t, time.Hour)
		api := o.mustBuild(t)
		if rec := answer(api, request(http.MethodGet, "/api/jobs/one", "", "X-Key", "k1")); rec.Code != http.StatusOK {
			t.Fatalf("first request answered %d", rec.Code)
		}
		rec := answer(api, request(http.MethodGet, "/api/jobs/one", "", "X-Key", "k1"))
		if env := envelopeOf(t, rec); rec.Code != http.StatusTooManyRequests || env.Code != "rate_limited" || rec.Header().Get("Retry-After") != "3600" {
			t.Errorf("answer %d %s Retry-After %q, want 429 rate_limited 3600", rec.Code, env.Code, rec.Header().Get("Retry-After"))
		}
		if rec := answer(api, request(http.MethodGet, "/api/jobs/one", "", "X-Key", "k2")); rec.Code != http.StatusOK {
			t.Errorf("another key answered %d", rec.Code)
		}
	})
	t.Run("Retry-After is at least a second", func(t *testing.T) {
		o := keyRateCase(t, time.Millisecond)
		api := o.mustBuild(t)
		var rec *httptest.ResponseRecorder
		for range 1000 {
			if rec = answer(api, request(http.MethodGet, "/api/jobs/one", "", "X-Key", "k1")); rec.Code == http.StatusTooManyRequests {
				break
			}
		}
		if ms := envelopeOf(t, rec).RetryAfterMS; rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "1" || ms < 1 || ms > 10 {
			t.Errorf("answer %d Retry-After %q and %d ms, want 429, 1 and the token's own time", rec.Code, rec.Header().Get("Retry-After"), ms)
		}
	})
	t.Run("a session is never counted", func(t *testing.T) {
		o := keyRateCase(t, time.Hour)
		api := o.mustBuild(t)
		for i := range 5 {
			if rec := answer(api, request(http.MethodGet, "/api/jobs/one", "")); rec.Code != http.StatusOK {
				t.Fatalf("session request %d answered %d", i, rec.Code)
			}
		}
	})
	t.Run("a request the guard refuses spends no token", func(t *testing.T) {
		o := keyRateCase(t, time.Hour)
		api := o.mustBuild(t)
		answer(api, request(http.MethodGet, "/api/jobs/one", "", "X-Key", "k1", "Refuse", "yes"))
		if rec := answer(api, request(http.MethodGet, "/api/jobs/one", "", "X-Key", "k1")); rec.Code != http.StatusOK {
			t.Errorf("the admitted request answered %d", rec.Code)
		}
	})
	t.Run("any limiter with Take", func(t *testing.T) {
		o := keyRateCase(t, time.Hour)
		l := &takeOnce{}
		o.opts["keyRate"] = httpwire.WithKeyRate(l)
		api := o.mustBuild(t)
		answer(api, request(http.MethodGet, "/api/jobs/one", "", "X-Key", "k1"))
		rec := answer(api, request(http.MethodGet, "/api/jobs/one", "", "X-Key", "k1"))
		if env := envelopeOf(t, rec); rec.Code != http.StatusTooManyRequests || env.Code != "rate_limited" || rec.Header().Get("Retry-After") != "2" {
			t.Errorf("answer %d %s Retry-After %q, want 429 rate_limited 2", rec.Code, env.Code, rec.Header().Get("Retry-After"))
		}
		if !slices.Equal(l.keys, []string{"k1", "k1"}) {
			t.Errorf("Take saw %q, want the admitted key twice", l.keys)
		}
	})
	t.Run("the rate comes before decoding", func(t *testing.T) {
		o := keyRateCase(t, time.Hour)
		api := o.mustBuild(t)
		answer(api, request(http.MethodGet, "/api/jobs/one", "", "X-Key", "k1"))
		rec := answer(api, request(http.MethodGet, "/api/jobs/"+strings.Repeat("x", 65), "", "X-Key", "k1"))
		if env := envelopeOf(t, rec); env.Code != "rate_limited" {
			t.Errorf("answer %d %s, want rate_limited before the path decode", rec.Code, env.Code)
		}
	})
}

func TestHeldRowRunsThroughHold(t *testing.T) {
	newHold := func(o *orderCase, refuse bool) *int {
		held := 0
		o.opts["hold"] = httpwire.WithHold(func(*http.Request) (func(), *httpwire.Error) {
			held++
			if refuse {
				return nil, &httpwire.Error{Code: "held_limit", Message: "too many waits", RetryAfter: 5 * time.Second}
			}
			return nil, nil
		})
		return &held
	}
	t.Run("an admitted wait is held", func(t *testing.T) {
		o := newOrderCase(t)
		held := newHold(o, false)
		if rec := answer(o.mustBuild(t), request(http.MethodGet, "/api/events/wait", "")); rec.Code != http.StatusNoContent || *held != 1 {
			t.Errorf("answer %d, held %d times", rec.Code, *held)
		}
	})
	t.Run("a wait past the cap runs no handler", func(t *testing.T) {
		o := newOrderCase(t)
		newHold(o, true)
		rec := answer(o.mustBuild(t), request(http.MethodGet, "/api/events/wait", ""))
		if env := envelopeOf(t, rec); env.Code != "held_limit" || len(o.handled) != 0 {
			t.Errorf("answer %d %s, handled %v", rec.Code, env.Code, o.handled)
		}
	})
	t.Run("a refused principal is never held", func(t *testing.T) {
		o := newOrderCase(t)
		held := newHold(o, false)
		answer(o.mustBuild(t), request(http.MethodGet, "/api/events/wait", "", "Refuse", "yes"))
		if *held != 0 {
			t.Errorf("held %d times", *held)
		}
	})
	t.Run("a row that is not Held is not held", func(t *testing.T) {
		o := newOrderCase(t)
		held := newHold(o, false)
		answer(o.mustBuild(t), request(http.MethodGet, "/api/jobs", ""))
		if *held != 0 {
			t.Errorf("held %d times", *held)
		}
	})
}

// takeOnce admits each key's first request and refuses the rest for two
// seconds.
type takeOnce struct{ keys []string }

func (l *takeOnce) Take(key string) (time.Duration, bool) {
	seen := slices.Contains(l.keys, key)
	l.keys = append(l.keys, key)
	return 2 * time.Second, !seen
}
