package httpwire_test

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
)

// otherVersion is a well-formed wire version no fixture document has.
const otherVersion = "2.0"

// wireRequests reach every kind of answer the fixture API writes: a row's
// success of each kind, a refusal and the router's own answers.
var wireRequests = map[string]struct{ method, path, body string }{
	"a JSON read":       {http.MethodGet, "/api/jobs", ""},
	"a bodiless write":  {http.MethodPut, "/api/settings", `{"name":"x"}`},
	"a held 200":        {http.MethodGet, "/api/events/wait", ""},
	"a refused body":    {http.MethodPut, "/api/settings", `{"name":1}`},
	"a refused path":    {http.MethodGet, "/api/jobs/" + strings.Repeat("a", 65), ""},
	"a Raw answer":      {http.MethodPost, "/api/archive/export", ""},
	"a Stream answer":   {http.MethodGet, "/api/stream", ""},
	"a Redirect answer": {http.MethodGet, "/api/sso", ""},
	"no route":          {http.MethodGet, "/api/nowhere", ""},
	"another method":    {http.MethodDelete, "/api/jobs", ""},
}

func TestEveryAnswerCarriesWireVersionAndRequestID(t *testing.T) {
	api := newCase(t).mustBuild(t)
	const want = "1.0"
	for name, tc := range wireRequests {
		t.Run(name, func(t *testing.T) {
			rec := serve(api, tc.method, tc.path, tc.body)
			if got := rec.Header().Values("Wire-Version"); len(got) != 1 || got[0] != want {
				t.Errorf("answer %d Wire-Version = %q, want [%s]", rec.Code, got, want)
			}
			ids := rec.Header().Values(httpserver.HeaderRequestID)
			if len(ids) != 1 || !httpserver.ValidRequestID(ids[0]) {
				t.Fatalf("answer %d X-Request-Id = %q", rec.Code, ids)
			}
			if rec.Code >= http.StatusBadRequest {
				if env := envelopeOf(t, rec); env.RequestID != ids[0] {
					t.Errorf("envelope request_id %q, header %q", env.RequestID, ids[0])
				}
			}
			for _, h := range []string{"X-Wire-Version", "X-List-Version", "Feed-Position"} {
				if v := rec.Header().Values(h); v != nil {
					t.Errorf("answer carries %s: %q", h, v)
				}
			}
		})
	}
}

func TestRequestIDIsTheRequestsOwn(t *testing.T) {
	var seen string
	c := newCase(t)
	c.binds["jobs.list"] = httpwire.Bind("jobs.list", func(ctx context.Context, _ httpwire.Call[noP, jobsQuery, noB, noH]) (httpwire.List[job], error) {
		seen = httpserver.RequestIDFromContext(ctx)
		return httpwire.List[job]{}, nil
	})
	api := c.mustBuild(t)
	t.Run("the context's id wins", func(t *testing.T) {
		r := request(http.MethodGet, "/api/jobs", "", httpserver.HeaderRequestID, "from-header")
		r = r.WithContext(httpserver.WithRequestID(r.Context(), "from-context"))
		rec := answer(api, r)
		if got := rec.Header().Get(httpserver.HeaderRequestID); got != "from-context" || seen != "from-context" {
			t.Errorf("header %q, handler saw %q, want from-context", got, seen)
		}
	})
	t.Run("a valid inbound id is kept", func(t *testing.T) {
		rec := answer(api, request(http.MethodGet, "/api/jobs", "", httpserver.HeaderRequestID, "abc-123"))
		if got := rec.Header().Get(httpserver.HeaderRequestID); got != "abc-123" || seen != "abc-123" {
			t.Errorf("header %q, handler saw %q, want abc-123", got, seen)
		}
	})
	t.Run("a refusal carries the inbound id", func(t *testing.T) {
		rec := answer(api, request(http.MethodGet, "/api/nowhere", "", httpserver.HeaderRequestID, "abc-124"))
		if env := envelopeOf(t, rec); env.RequestID != "abc-124" || rec.Header().Get(httpserver.HeaderRequestID) != "abc-124" {
			t.Errorf("request_id %q, header %q", env.RequestID, rec.Header().Get(httpserver.HeaderRequestID))
		}
	})
	for name, bad := range map[string]string{"a newline": "a\nb", "a space": "a b", "65 bytes": strings.Repeat("a", 65)} {
		t.Run("an inbound id with "+name+" is replaced", func(t *testing.T) {
			r := gatedRequest(http.MethodGet, "/api/jobs", nil)
			r.Header[httpserver.HeaderRequestID] = []string{bad}
			rec := answer(api, r)
			got := rec.Header().Get(httpserver.HeaderRequestID)
			if !httpserver.ValidRequestID(got) || got != seen {
				t.Errorf("header %q, handler saw %q", got, seen)
			}
		})
	}
	t.Run("two requests get two ids", func(t *testing.T) {
		a := serve(api, http.MethodGet, "/api/jobs", "").Header().Get(httpserver.HeaderRequestID)
		b := serve(api, http.MethodGet, "/api/jobs", "").Header().Get(httpserver.HeaderRequestID)
		if a == b {
			t.Errorf("both requests got %q", a)
		}
	})
}

func TestWriteWithAnotherWireVersionIsMismatch(t *testing.T) {
	version := "1.0"
	for name, tc := range map[string]struct {
		method, path, body string
		pins               []string
	}{
		"a table write":                                    {http.MethodPut, "/api/settings", `{"name":"x"}`, []string{otherVersion}},
		"a table write with a stale body":                  {http.MethodPut, "/api/settings", `{"title":"x"}`, []string{otherVersion}},
		"a table write with an empty pin":                  {http.MethodPut, "/api/settings", `{"name":"x"}`, []string{""}},
		"a table write with the old form":                  {http.MethodPut, "/api/settings", `{"name":"x"}`, []string{"0123456789abcdef"}},
		"a table write with two pins":                      {http.MethodPut, "/api/settings", `{"name":"x"}`, []string{version, otherVersion}},
		"a table write with two pins, the served one last": {http.MethodPut, "/api/settings", `{"name":"x"}`, []string{otherVersion, version}},
		"a Raw write":                                      {http.MethodPost, "/api/archive/export", "", []string{otherVersion}},
		"a table write spelt otherwise":                    {http.MethodPut, "/api/settings", `{"name":"x"}`, []string{"1.00"}},
	} {
		t.Run(name, func(t *testing.T) {
			o := newOrderCase(t)
			var header []string
			for _, p := range tc.pins {
				header = append(header, "Wire-Version", p)
			}
			rec := answer(o.mustBuild(t), request(tc.method, tc.path, tc.body, header...))
			if env := envelopeOf(t, rec); rec.Code != http.StatusConflict || env.Code != "wire_mismatch" {
				t.Errorf("answer %d %s, want 409 wire_mismatch", rec.Code, env.Code)
			}
			if len(o.handled) != 0 {
				t.Errorf("the handler ran: %v", o.handled)
			}
		})
	}
	for name, tc := range map[string]struct {
		method, path, body string
		header             []string
		status             int
	}{
		"a table write at this version": {http.MethodPut, "/api/settings", `{"name":"x"}`, []string{"Wire-Version", version, "If-Match", fixtureIfMatch}, http.StatusNoContent},
		"a table write with no pin":     {http.MethodPut, "/api/settings", `{"name":"x"}`, []string{"If-Match", fixtureIfMatch}, http.StatusNoContent},
		"a table read with another pin": {http.MethodGet, "/api/jobs", "", []string{"Wire-Version", otherVersion}, http.StatusOK},
	} {
		t.Run(name, func(t *testing.T) {
			o := newOrderCase(t)
			rec := answer(o.mustBuild(t), request(tc.method, tc.path, tc.body, tc.header...))
			if rec.Code != tc.status {
				t.Errorf("answer %d %q, want %d", rec.Code, rec.Body.String(), tc.status)
			}
		})
	}
	t.Run("a table row's guard comes first", func(t *testing.T) {
		o := newOrderCase(t)
		rec := answer(o.mustBuild(t), request(http.MethodPut, "/api/settings", `{"name":"x"}`, "Wire-Version", otherVersion, "Refuse", "yes"))
		if env := envelopeOf(t, rec); env.Code != "auth_required" {
			t.Errorf("answer %d %s, want the guard's auth_required", rec.Code, env.Code)
		}
	})
}

// A read says at which version its lists were before its handler ran, so a
// change that comes while it runs is another version.
func TestListVersionOfARead(t *testing.T) {
	build := func(t *testing.T) *httpwire.API {
		c := newCase(t)
		var api *httpwire.API
		c.binds["jobs.list"] = httpwire.Bind("jobs.list", func(context.Context, httpwire.Call[noP, jobsQuery, noB, noH]) (httpwire.List[job], error) {
			api.Moved("jobs")
			return httpwire.List[job]{}, nil
		})
		c.binds["job.get"] = httpwire.Bind("job.get", func(context.Context, httpwire.Call[jobParams, noQ, noB, noH]) (job, error) {
			return job{}, errJobMissing
		})
		api = c.mustBuild(t)
		return api
	}
	form := regexp.MustCompile(`^jobs="([0-9A-Z]{12})\.(\d+)", status="([0-9A-Z]{12})\.0"$`)
	t.Run("a 2xx", func(t *testing.T) {
		api := build(t)
		for n := range 3 {
			rec := answer(api, request(http.MethodGet, "/api/jobs", ""))
			got := form.FindStringSubmatch(rec.Header().Get("List-Version"))
			if rec.Code != http.StatusOK || got == nil || got[2] != strconv.Itoa(n) || got[1] != got[3] {
				t.Errorf("answer %d says List-Version %q, want jobs at %d, before its handler ran", rec.Code, rec.Header().Get("List-Version"), n)
			}
		}
	})
	t.Run("another process is at another version", func(t *testing.T) {
		at := func() string {
			return answer(build(t), request(http.MethodGet, "/api/jobs", "")).Header().Get("List-Version")
		}
		if a, b := at(), at(); a == b {
			t.Errorf("two processes say the same version %q", a)
		}
	})
	t.Run("a thing that is not there, and another refusal of the handler", func(t *testing.T) {
		if rec := answer(build(t), request(http.MethodGet, "/api/jobs/missing", "")); rec.Code != http.StatusNotFound || !strings.HasPrefix(rec.Header().Get("List-Version"), `jobs="`) {
			t.Errorf("answer %d says List-Version %q, want what can bring it", rec.Code, rec.Header().Get("List-Version"))
		}
		c := newCase(t)
		c.binds["job.get"] = httpwire.Bind("job.get", func(context.Context, httpwire.Call[jobParams, noQ, noB, noH]) (job, error) {
			return job{}, errors.New("made-up")
		})
		if rec := answer(c.mustBuild(t), request(http.MethodGet, "/api/jobs/missing", "")); rec.Code != http.StatusInternalServerError || rec.Header().Get("List-Version") != "" {
			t.Errorf("answer %d says List-Version %q, want none", rec.Code, rec.Header().Get("List-Version"))
		}
	})
	t.Run("a HEAD", func(t *testing.T) {
		if rec := answer(build(t), request(http.MethodHead, "/api/jobs", "")); rec.Header().Get("List-Version") == "" {
			t.Errorf("answer %d with no List-Version", rec.Code)
		}
	})
	for name, tc := range map[string]struct {
		method, path string
		header       []string
	}{
		"a query refusal":       {http.MethodGet, "/api/jobs?state=" + strings.Repeat("a", 17), nil},
		"a guard refusal":       {http.MethodGet, "/api/jobs", []string{"Refuse", "yes"}},
		"a path refusal":        {http.MethodGet, "/api/jobs/" + strings.Repeat("a", 65), nil},
		"another method":        {http.MethodDelete, "/api/jobs", nil},
		"a row with no Changes": {http.MethodGet, "/api/events/wait", nil},
	} {
		t.Run(name, func(t *testing.T) {
			rec := answer(build(t), request(tc.method, tc.path, "", tc.header...))
			if v := rec.Header().Values("List-Version"); v != nil {
				t.Errorf("answer %d carries List-Version %q", rec.Code, v)
			}
		})
	}
}

// A Keyed write's kept answer is for the program that sent it, so it must
// name the version that program was built for.
func TestKeyedWriteNamingNoWireVersionIsMismatch(t *testing.T) {
	for name, pins := range map[string][]string{
		"no pin":      nil,
		"another pin": {"Wire-Version", otherVersion},
	} {
		t.Run(name, func(t *testing.T) {
			kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
			rec := answer(kf.api, keyedRequest(http.MethodPost, "/api/jobs/quick", `{"kind":"a","size":1}`, testKey("w"), pins...))
			if env := envelopeOf(t, rec); rec.Code != http.StatusConflict || env.Code != "wire_mismatch" {
				t.Errorf("answer %d %s, want 409 wire_mismatch", rec.Code, env.Code)
			}
			if n := kf.runsOf("jobs.quick"); n != 0 {
				t.Errorf("the handler ran %d times", n)
			}
			rec = answer(kf.api, keyedRequest(http.MethodPost, "/api/jobs/quick", `{"kind":"a","size":1}`, testKey("w"), "Wire-Version", "1.0"))
			if rec.Code != http.StatusOK || kf.runsOf("jobs.quick") != 1 {
				t.Errorf("the key's first claim answered %d %q, runs %d; want the refusal to have claimed nothing", rec.Code, rec.Body.String(), kf.runsOf("jobs.quick"))
			}
		})
	}
	t.Run("a write on a row not Keyed naming none", func(t *testing.T) {
		kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
		if rec := answer(kf.api, request(http.MethodPost, "/api/notes/touch", "")); rec.Code != http.StatusNoContent {
			t.Errorf("answer %d %q, want 204", rec.Code, rec.Body.String())
		}
	})
}
