package httpwire_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
)

// refusingGuard is fixtureGuard refusing with the code a request's
// Guard-Answer header names.
type refusingGuard struct{ fixtureGuard }

func (g refusingGuard) Admit(r *http.Request, scheme string, a httpwire.Access, head bool) httpwire.Admission {
	if code := r.Header.Get(hGuard); code != "" {
		return httpwire.Refuse(httpwire.Anonymous(), &httpwire.Error{Code: errcode.Code(code)}, `Cookie realm="fixture"`)
	}
	return g.fixtureGuard.Admit(r, scheme, a, head)
}

// accessLine answers the attributes of the one access line httpserver's
// Logging writes for r through api.
func accessLine(t *testing.T, api http.Handler, r *http.Request) (status int, attrs map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	logged := httpserver.Logging(httpserver.WithLogger(slog.New(slog.NewJSONHandler(&buf, nil))))(api)
	status = answer(logged, r).Code
	return status, oneAccessLine(t, &buf)
}

// oneAccessLine answers the attributes of the one access line in buf, the
// JSON output of httpserver's Logging.
func oneAccessLine(t *testing.T, buf *bytes.Buffer) map[string]any {
	t.Helper()
	var line map[string]any
	for l := range bytes.Lines(buf.Bytes()) {
		var m map[string]any
		if json.Unmarshal(l, &m) == nil && m["request_id"] != nil && m["status"] != nil {
			if line != nil {
				t.Fatalf("two access lines in %s", buf.String())
			}
			if bytes.Count(l, []byte(`"code":`)) > 1 {
				t.Errorf("the access line names a code twice: %s", l)
			}
			line = m
		}
	}
	if line == nil {
		t.Fatalf("no access line in %q", buf.String())
	}
	return line
}

// Every refusal httpwire writes puts its code, and only its code, on the
// request's access line; an answer that is not a refusal puts none.
func TestRefusalCodeOnTheAccessLine(t *testing.T) {
	for name, c := range map[string]struct {
		r    func() *http.Request
		want string
	}{
		"an ungated write": {func() *http.Request { return exportWrite("Ungated", "1") }, "internal_not_run"},
		"a malformed body": {func() *http.Request { return request(http.MethodPut, "/api/settings", `{`) }, "bad_body"},
		"a guard refusal":  {func() *http.Request { return request(http.MethodGet, "/api/jobs", "", hGuard, "auth_required") }, "auth_required"},
		"an unknown path":  {func() *http.Request { return request(http.MethodGet, "/api/nothing/here", "") }, "not_found"},
		"a 200":            {func() *http.Request { return request(http.MethodGet, "/api/jobs", "") }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			tc := newCase(t)
			tc.opts["guard"] = httpwire.WithGuard(refusingGuard{})
			status, line := accessLine(t, tc.mustBuild(t), c.r())
			got, _ := line["code"].(string)
			if got != c.want {
				t.Errorf("access line code %q (status %d), want %q: %v", got, status, c.want, line)
			}
			for _, k := range []string{"message", "fields", "detail", "remediation"} {
				if _, ok := line[k]; ok {
					t.Errorf("access line carries %s: %v", k, line)
				}
			}
		})
	}
}

// A replayed refusal was written by the first run, so the replay puts the
// kept code on its own access line.
func TestReplayedRefusalCodeOnTheAccessLine(t *testing.T) {
	kf := newKeyed(t, httpwire.IdempotencyOptions{}, nil)
	kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
		return jobAnswer{}, &httpwire.Error{Code: "queue_full", Message: "the queue is full"}
	}
	for _, run := range []string{"the first run", "the replay"} {
		_, line := accessLine(t, kf.api, kf.request(http.MethodPost, "/api/jobs/quick", `{"kind":"a","size":1}`, testKey("r")))
		if got, _ := line["code"].(string); got != "queue_full" {
			t.Errorf("%s: access line code %q, want queue_full: %v", run, got, line)
		}
	}
	if kf.runsOf("jobs.quick") != 1 {
		t.Errorf("%d runs, want one run and a replay", kf.runsOf("jobs.quick"))
	}
}

// A kept refusal replays after its code has left the catalog, and its
// access line still says why the request was refused.
func TestAReplayNamesACodeThatLeftTheCatalog(t *testing.T) {
	s := newMemStore()
	kf := newKeyed(t, httpwire.IdempotencyOptions{Store: s}, nil)
	kf.quick = func(context.Context, httpwire.Call[noP, noQ, jobBody, noH]) (jobAnswer, error) {
		return jobAnswer{}, &httpwire.Error{Code: "queue_full", Message: "the queue is full"}
	}
	later := newKeyed(t, httpwire.IdempotencyOptions{Store: s.again()}, func(tb *httpwire.Table) {
		tb.Catalog = fixtureCatalog(t)
		for i := range tb.Endpoints {
			tb.Endpoints[i].Codes = slices.DeleteFunc(slices.Clone(tb.Endpoints[i].Codes), func(c errcode.Code) bool { return c == "queue_full" })
		}
	})
	for _, run := range []struct {
		name string
		api  http.Handler
	}{{"the first run", kf.api}, {"the replay", later.api}} {
		status, line := accessLine(t, run.api, kf.request(http.MethodPost, "/api/jobs/quick", `{"kind":"a","size":1}`, testKey("r")))
		if got, _ := line["code"].(string); status != http.StatusServiceUnavailable || got != "queue_full" {
			t.Errorf("%s: answered %d, access line code %q, want 503 and queue_full: %v", run.name, status, got, line)
		}
	}
	if later.runsOf("jobs.quick") != 0 {
		t.Errorf("the second app ran the handler %d times, want a replay alone", later.runsOf("jobs.quick"))
	}
}
