package alertrules_test

import (
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/apptest/alertrules"
	"github.com/cplieger/go/apptest/fixtures"
)

// The answers under testdata/loki were recorded from Loki 3.7.11, the
// version production runs; each file's source names the run.
var lokiAnswers = os.DirFS("testdata/loki")

const (
	pushRoute = "POST /loki/api/v1/push"
	// probeRoute is the query Push sends with no tenant.
	probeRoute = "GET /loki/api/v1/query?query=vector%280%29"
	tenantKey  = "X-Scope-OrgID"
)

var lokiBase = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)

// queryRoute is the route of an instant query of expr at at, as Loki's API
// takes it.
func queryRoute(expr string, at time.Time) string {
	q := url.Values{"query": {expr}, "time": {at.Format(time.RFC3339Nano)}}
	return "GET /loki/api/v1/query?" + q.Encode()
}

func answer(t *testing.T, name string) fixtures.Answer {
	t.Helper()
	return fixtures.Load(t, lokiAnswers, name)
}

// routes adds the recorded answer to the tenant probe to the routes.
func routes(t *testing.T, rs map[string]fixtures.Answer) map[string]fixtures.Answer {
	t.Helper()
	if rs == nil {
		rs = map[string]fixtures.Answer{}
	}
	rs[probeRoute] = answer(t, "probe.json")
	return rs
}

// built is an answer the tests build in code, for a form Loki was not
// recorded giving.
func built(status int, body string) fixtures.Answer {
	return fixtures.Answer{
		Header:  http.Header{"Content-Type": {"application/json; charset=UTF-8"}},
		Source:  "built in code by the alertrules tests, not recorded",
		Read:    "2026-12-17",
		Request: "a request of Push or Query",
		Status:  status,
		Body:    []byte(body),
	}
}

// countBody is a read-back answer of n entries, in the form of the
// recorded count answers.
func countBody(n int) string {
	return `{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1797508800,"` +
		strconv.Itoa(n) + `"]}]}}`
}

func stream(labels map[string]string, entries ...alertrules.Entry) alertrules.Stream {
	return alertrules.Stream{Labels: labels, Entries: entries}
}

func entry(ago time.Duration, line string) alertrules.Entry {
	return alertrules.Entry{Time: lokiBase.Add(-ago), Line: line}
}

func TestLokiPushThenQuery(t *testing.T) {
	first := entry(30*time.Second-123456*time.Nanosecond, "first")
	second := entry(20*time.Second, "second")
	expr := `count_over_time({c="x"} | logfmt [1m])`
	p := fixtures.NewReplay(t, routes(t, map[string]fixtures.Answer{
		pushRoute: answer(t, "push.json"),
		queryRoute(`sum(count_over_time({c="x"} [10000ms]))`, second.Time): answer(t, "count-two.json"),
		queryRoute(expr, lokiBase): answer(t, "series.json"),
	}))
	loki := alertrules.Loki{URL: p.Server(t).URL}

	var got []alertrules.Sample
	r := run(t, func(tb testing.TB) {
		got = loki.Push(tb, stream(map[string]string{"c": "x"}, second, first)).Query(tb, expr, lokiBase)
	})
	report(t, r, nil)

	want := []alertrules.Sample{
		{Labels: map[string]string{"a": "1", "c": "x", "service_name": "unknown_service"}, Value: 1},
		{Labels: map[string]string{"a": "2", "c": "x", "service_name": "unknown_service"}, Value: 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Query:\n got %v\nwant %v", got, want)
	}
	reqs := p.Requests()
	if len(reqs) != 4 {
		t.Fatalf("requests: %d, want 4", len(reqs))
	}
	if v, ok := reqs[0].Header[tenantKey]; ok {
		t.Errorf("the probe names tenant %q, want none", v)
	}
	tenant := reqs[1].Header.Get(tenantKey)
	if !strings.HasPrefix(tenant, "apptest-") || len(tenant) != len("apptest-")+26 {
		t.Errorf("tenant %q is not apptest- and 26 random characters", tenant)
	}
	for i, req := range reqs[1:] {
		if v := req.Header.Values(tenantKey); len(v) != 1 || v[0] != tenant {
			t.Errorf("request %d tenant %q, want %q", i+1, v, tenant)
		}
	}
	if ct := reqs[1].Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("push Content-Type %q", ct)
	}
	wantBody := `{"streams":[{"stream":{"c":"x"},"values":[["1797508770000123456","first"],["1797508780000000000","second"]]}]}`
	if string(reqs[1].Body) != wantBody {
		t.Errorf("push body:\n got %s\nwant %s", reqs[1].Body, wantBody)
	}
}

func TestLokiPushTenantPerPush(t *testing.T) {
	e := entry(time.Second, "one")
	p := fixtures.NewReplay(t, routes(t, map[string]fixtures.Answer{
		pushRoute: answer(t, "push.json"),
		queryRoute(`sum(count_over_time({c="x"} [1ms]))`, e.Time): answer(t, "count-one.json"),
	}))
	loki := alertrules.Loki{URL: p.Server(t).URL}
	r := run(t, func(tb testing.TB) {
		loki.Push(tb, stream(map[string]string{"c": "x"}, e))
		loki.Push(tb, stream(map[string]string{"c": "x"}, e))
	})
	report(t, r, nil)
	reqs := p.Requests()
	if len(reqs) != 6 {
		t.Fatalf("requests: %d, want 6", len(reqs))
	}
	if a, b := reqs[1].Header.Get(tenantKey), reqs[4].Header.Get(tenantKey); a == b {
		t.Errorf("both pushes used tenant %q", a)
	}
}

func TestLokiPushMergesAndChecksEachSelector(t *testing.T) {
	x := map[string]string{"c": "x"}
	xy := map[string]string{"c": "x", "d": "y"}
	a, b, c := entry(3*time.Second, "a"), entry(2*time.Second, "b"), entry(time.Second, "c")
	window := "[2001ms]"
	p := fixtures.NewReplay(t, routes(t, map[string]fixtures.Answer{
		pushRoute: answer(t, "push.json"),
		// {c="x"} selects both streams: its own two entries and xy's one.
		queryRoute(`sum(count_over_time({c="x"} `+window+`))`, c.Time):       built(http.StatusOK, countBody(3)),
		queryRoute(`sum(count_over_time({c="x",d="y"} `+window+`))`, c.Time): answer(t, "count-one.json"),
	}))
	loki := alertrules.Loki{URL: p.Server(t).URL}
	streams := []alertrules.Stream{stream(x, c), stream(xy, b), stream(map[string]string{"c": "x"}, a)}
	r := run(t, func(tb testing.TB) { loki.Push(tb, streams...) })
	report(t, r, nil)
	want := `{"streams":[{"stream":{"c":"x"},"values":[["1797508797000000000","a"],["1797508799000000000","c"]]},` +
		`{"stream":{"c":"x","d":"y"},"values":[["1797508798000000000","b"]]}]}`
	if got := string(p.Requests()[1].Body); got != want {
		t.Errorf("push body:\n got %s\nwant %s", got, want)
	}
	if !reflect.DeepEqual(streams, []alertrules.Stream{stream(x, c), stream(xy, b), stream(map[string]string{"c": "x"}, a)}) {
		t.Errorf("Push changed the caller's streams: %v", streams)
	}
}

func TestLokiPushLeavesTheCallersEntries(t *testing.T) {
	late, early := entry(time.Second, "late"), entry(2*time.Second, "early")
	entries := []alertrules.Entry{late, early}
	p := fixtures.NewReplay(t, routes(t, map[string]fixtures.Answer{
		pushRoute: answer(t, "push.json"),
		queryRoute(`sum(count_over_time({c="x"} [1001ms]))`, late.Time): built(http.StatusOK, countBody(2)),
	}))
	loki := alertrules.Loki{URL: p.Server(t).URL}
	r := run(t, func(tb testing.TB) {
		loki.Push(tb, alertrules.Stream{Labels: map[string]string{"c": "x"}, Entries: entries})
	})
	report(t, r, nil)
	if !reflect.DeepEqual(entries, []alertrules.Entry{late, early}) {
		t.Errorf("Push reordered the caller's entries: %v", entries)
	}
}

func TestLokiReadBackQuotesLabelValues(t *testing.T) {
	e := entry(time.Second, "one")
	p := fixtures.NewReplay(t, routes(t, map[string]fixtures.Answer{
		pushRoute: answer(t, "push.json"),
		queryRoute(`sum(count_over_time({_c="q\"t\\",d="\n"} [1ms]))`, e.Time): answer(t, "count-one.json"),
	}))
	loki := alertrules.Loki{URL: p.Server(t).URL}
	r := run(t, func(tb testing.TB) {
		loki.Push(tb, stream(map[string]string{"d": "\n", "_c": `q"t\`}, e))
	})
	report(t, r, nil)
}

func TestLokiPushRefusesBeforeSending(t *testing.T) {
	x := map[string]string{"c": "x"}
	at := entry(time.Second, "line")
	tests := []struct {
		name    string
		streams []alertrules.Stream
		want    string
	}{
		{"a stream with no label", []alertrules.Stream{stream(x, at), stream(nil, at)},
			"stream 1 has no label"},
		{"a label name a selector cannot name", []alertrules.Stream{stream(map[string]string{"a-b": "1"}, at)},
			"stream 0 has a label name a LogQL selector cannot name"},
		{"a label name starting with a digit", []alertrules.Stream{stream(map[string]string{"1a": "1"}, at)},
			"stream 0 has a label name a LogQL selector cannot name"},
		{"an empty label value", []alertrules.Stream{stream(map[string]string{"c": ""}, at)},
			"stream 0 has an empty label value, which Loki stores as no label"},
		{"a label value that is not UTF-8", []alertrules.Stream{stream(map[string]string{"c": "a\xffb"}, at)},
			"stream 0 has a label value that is not valid UTF-8"},
		{"a stream with no entry", []alertrules.Stream{stream(x)},
			"stream 0 has no entry"},
		{"a time before 1970", []alertrules.Stream{stream(x, at, alertrules.Entry{Line: "zero"})},
			"stream 0 entry 1 is before 1970 or past 2262"},
		{"a time past 2262", []alertrules.Stream{stream(x, alertrules.Entry{Time: time.Unix(0, math.MaxInt64).Add(1), Line: "late"})},
			"stream 0 entry 0 is before 1970 or past 2262"},
		{"a line that is not UTF-8", []alertrules.Stream{stream(x, at, alertrules.Entry{Time: at.Time, Line: "a\xffb"})},
			"stream 0 entry 1 is not valid UTF-8"},
		{"a repeated time and line", []alertrules.Stream{stream(x, at, entry(time.Second, "other"), at)},
			"stream 0 repeats an entry's time and line, which Loki keeps once"},
		{"a repeat across streams with the same labels", []alertrules.Stream{
			stream(map[string]string{"z": "1"}, at), stream(x, at), stream(map[string]string{"c": "x"}, at)},
			"stream 1 repeats an entry's time and line, which Loki keeps once"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := fixtures.NewReplay(t, nil)
			loki := alertrules.Loki{URL: p.Server(t).URL}
			r := run(t, func(tb testing.TB) { loki.Push(tb, tt.streams...) })
			if want := "alertrules: Loki push: " + tt.want; r.fatal != want {
				t.Errorf("fatal:\n got %q\nwant %q", r.fatal, want)
			}
			if n := len(p.Requests()); n != 0 {
				t.Errorf("%d requests sent, want none", n)
			}
		})
	}
}

func TestLokiPushReadBackMismatch(t *testing.T) {
	e := entry(time.Second, "one")
	readBack := queryRoute(`sum(count_over_time({c="x"} [1ms]))`, e.Time)
	tests := []struct {
		name, answer, want string
	}{
		{"an entry Loki refused or hides", "count-none.json",
			"alertrules: Loki push: stream 0 reads back 0 of the 1 entries pushed: check reject_old_samples and query_ingesters_within (docs/alert-rules.md)"},
		{"a tenant another push wrote to", "count-two.json",
			"alertrules: Loki push: stream 0 reads back 2 of the 1 entries pushed: check reject_old_samples and query_ingesters_within (docs/alert-rules.md)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := fixtures.NewReplay(t, routes(t, map[string]fixtures.Answer{
				pushRoute: answer(t, "push.json"),
				readBack:  answer(t, tt.answer),
			}))
			loki := alertrules.Loki{URL: p.Server(t).URL}
			r := run(t, func(tb testing.TB) { loki.Push(tb, stream(map[string]string{"c": "x"}, e)) })
			if r.fatal != tt.want {
				t.Errorf("fatal:\n got %q\nwant %q", r.fatal, tt.want)
			}
		})
	}
}

// A refusal's text can quote what the tenant holds, as the recorded push
// refusal quotes its stream's labels, so no failure quotes it but a parse
// error's.
func TestLokiRefusalsQuoteNoText(t *testing.T) {
	const secret = "sentinel-4f1c"
	e := entry(time.Second, "n="+secret)
	leak := fixtures.Answer{Status: http.StatusBadRequest, Body: []byte(`entry for stream '{c="x"}' has timestamp too old: n=` + secret)}
	tests := []struct {
		name   string
		routes map[string]fixtures.Answer
		want   string
	}{
		{"a refused push", map[string]fixtures.Answer{pushRoute: answer(t, "push-too-new.json")},
			"alertrules: Loki push: the push answers status 400, not 204; Loki's text is not shown, as it can quote labels and lines: check the limits docs/alert-rules.md names"},
		{"a push answered 200", map[string]fixtures.Answer{pushRoute: built(http.StatusOK, `{"n":"`+secret+`"}`)},
			"alertrules: Loki push: the push answers status 200, not 204; Loki's text is not shown, as it can quote labels and lines: check the limits docs/alert-rules.md names"},
		{"a refused read-back", map[string]fixtures.Answer{
			pushRoute: answer(t, "push.json"),
			queryRoute(`sum(count_over_time({c="x"} [1ms]))`, e.Time): leak,
		}, "alertrules: Loki push: stream 0 read-back: the query answers status 400; Loki's text is not shown, as it can quote labels and lines"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := fixtures.NewReplay(t, routes(t, tt.routes))
			loki := alertrules.Loki{URL: p.Server(t).URL}
			r := run(t, func(tb testing.TB) { loki.Push(tb, stream(map[string]string{"c": "x"}, e)) })
			if r.fatal != tt.want || strings.Contains(r.fatal, secret) || strings.Contains(r.fatal, "service_name") {
				t.Errorf("fatal:\n got %q\nwant %q", r.fatal, tt.want)
			}
		})
	}
}

func TestLokiEmptyPushSendsOnlyTheProbe(t *testing.T) {
	expr := `absent_over_time({c="x"} [1m])`
	p := fixtures.NewReplay(t, routes(t, map[string]fixtures.Answer{
		queryRoute(expr, lokiBase): answer(t, "count-one.json"),
	}))
	loki := alertrules.Loki{URL: p.Server(t).URL + "/"}
	var got []alertrules.Sample
	r := run(t, func(tb testing.TB) { got = loki.Push(tb).Query(tb, expr, lokiBase) })
	report(t, r, nil)
	if want := []alertrules.Sample{{Labels: map[string]string{}, Value: 1}}; !reflect.DeepEqual(got, want) {
		t.Errorf("Query: got %v, want %v", got, want)
	}
	reqs := p.Requests()
	if len(reqs) != 2 || reqs[0].Route() != probeRoute || !strings.HasPrefix(reqs[1].Header.Get(tenantKey), "apptest-") {
		t.Errorf("requests %v, want the probe, then the query under a tenant", reqs)
	}
}

func TestLokiProbeRefusesASharedTenant(t *testing.T) {
	p := fixtures.NewReplay(t, map[string]fixtures.Answer{probeRoute: built(http.StatusOK, countBody(0))})
	loki := alertrules.Loki{URL: p.Server(t).URL}
	r := run(t, func(tb testing.TB) { loki.Push(tb, stream(map[string]string{"c": "x"}, entry(time.Second, "one"))) })
	want := "alertrules: Loki push: a query with no tenant answers status 200, not 401: run Loki with auth_enabled: true, " +
		"so that each Push has a tenant of its own (docs/alert-rules.md)"
	if r.fatal != want {
		t.Errorf("fatal:\n got %q\nwant %q", r.fatal, want)
	}
	if n := len(p.Requests()); n != 1 {
		t.Errorf("%d requests, want the probe alone", n)
	}
}

func TestLokiURLWithPath(t *testing.T) {
	expr := `vector(1)`
	at := lokiBase.In(time.FixedZone("UTC+1", 3600))
	probe := "GET /prefix" + strings.TrimPrefix(probeRoute, "GET ")
	query := "GET /prefix/loki/api/v1/query?" + url.Values{"query": {expr}, "time": {"2026-12-17T12:00:00Z"}}.Encode()
	p := fixtures.NewReplay(t, map[string]fixtures.Answer{
		probe: answer(t, "probe.json"),
		query: answer(t, "count-one.json"),
	})
	loki := alertrules.Loki{URL: p.Server(t).URL + "/prefix"}
	r := run(t, func(tb testing.TB) { loki.Push(tb).Query(tb, expr, at) })
	report(t, r, nil)
}

func TestLokiRedirectIsNotFollowed(t *testing.T) {
	target := fixtures.ReplayAll(t, answer(t, "push.json"))
	to := target.Server(t).URL + "/loki/api/v1/push"
	redirect := fixtures.Answer{Status: http.StatusTemporaryRedirect, Header: http.Header{"Location": {to}}}
	p := fixtures.NewReplay(t, routes(t, map[string]fixtures.Answer{pushRoute: redirect}))
	loki := alertrules.Loki{URL: p.Server(t).URL}
	r := run(t, func(tb testing.TB) { loki.Push(tb, stream(map[string]string{"c": "x"}, entry(time.Second, "one"))) })
	if !strings.HasPrefix(r.fatal, "alertrules: Loki push: the push answers status 307, not 204") {
		t.Errorf("fatal: %q", r.fatal)
	}
	if n := len(target.Requests()); n != 0 {
		t.Errorf("the redirect's target got %d requests, want none", n)
	}
}

func TestLokiQueryAnswers(t *testing.T) {
	expr := `count_over_time({c="x"} [1m])`
	vector := func(result string) fixtures.Answer {
		return built(http.StatusOK, `{"status":"success","data":{"resultType":"vector","result":`+result+`}}`)
	}
	tests := []struct {
		name   string
		answer fixtures.Answer
		want   string
	}{
		{"a parse error", answer(t, "parse-error.json"),
			"parse error at line 0, col 33: syntax error: unexpected RANGE"},
		{"a pipeline error", answer(t, "pipeline-error.json"),
			"pipeline error LabelFilterErr, which fails the rule's evaluation in Loki too: keep such lines out with an __error__ filter"},
		{"a pipeline error of an unknown kind", built(http.StatusBadRequest, "pipeline error: 'a b' for series: '{n=\"x\"}'"),
			"pipeline error of an unknown kind, which fails the rule's evaluation in Loki too: keep such lines out with an __error__ filter"},
		{"a log query", answer(t, "log-query.json"),
			"a log query, and Query takes a metric query, as a rule does"},
		{"a server error", built(http.StatusInternalServerError, `parse error: {n="x"}`),
			"the query answers status 500; Loki's text is not shown, as it can quote labels and lines"},
		{"another result type", built(http.StatusOK, `{"status":"success","data":{"resultType":"streams","result":[]}}`),
			"the answer is not a vector"},
		{"no result", built(http.StatusOK, `{"status":"success","data":{"resultType":"vector"}}`),
			"the answer is not a vector"},
		{"a status other than success", built(http.StatusOK, `{"status":"error","data":{"resultType":"vector","result":[]}}`),
			"the answer's status is not success"},
		{"not JSON", built(http.StatusOK, `not json`),
			"the answer is not Loki's JSON"},
		{"no metric", vector(`[{"value":[1,"1"]}]`),
			"series 0 is not a metric with a time and a value"},
		{"a value of three parts", vector(`[{"metric":{},"value":[1,"1","2"]}]`),
			"series 0 is not a metric with a time and a value"},
		{"a time that is no number", vector(`[{"metric":{},"value":["1","1"]}]`),
			"series 0 is not a metric with a time and a value"},
		{"a value that is no string", vector(`[{"metric":{},"value":[1,2]}]`),
			"series 0 is not a metric with a time and a value"},
		{"a value that is no number", vector(`[{"metric":{},"value":[1,"x"]}]`),
			"series 0 value is not a number"},
		{"an answer over the cap", built(http.StatusOK, `{"a":"`+strings.Repeat("x", 16<<20)+`"}`),
			"the answer is over the 16 MiB cap"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := fixtures.NewReplay(t, routes(t, map[string]fixtures.Answer{queryRoute(expr, lokiBase): tt.answer}))
			loki := alertrules.Loki{URL: p.Server(t).URL}
			r := run(t, func(tb testing.TB) { loki.Push(tb).Query(tb, expr, lokiBase) })
			if want := "alertrules: Loki query: " + tt.want; r.fatal != want {
				t.Errorf("fatal:\n got %q\nwant %q", r.fatal, want)
			}
		})
	}
}

func TestLokiAnswerAtTheCap(t *testing.T) {
	expr := `vector(1)`
	body := countBody(1)
	body += strings.Repeat(" ", 16<<20-len(body))
	p := fixtures.NewReplay(t, routes(t, map[string]fixtures.Answer{queryRoute(expr, lokiBase): built(http.StatusOK, body)}))
	loki := alertrules.Loki{URL: p.Server(t).URL}
	r := run(t, func(tb testing.TB) { loki.Push(tb).Query(tb, expr, lokiBase) })
	report(t, r, nil)
}

func TestLokiQueryNaN(t *testing.T) {
	expr := `sum(count_over_time({c="x"} [1m])) / 0`
	p := fixtures.NewReplay(t, routes(t, map[string]fixtures.Answer{queryRoute(expr, lokiBase): answer(t, "nan.json")}))
	loki := alertrules.Loki{URL: p.Server(t).URL}
	var got []alertrules.Sample
	r := run(t, func(tb testing.TB) { got = loki.Push(tb).Query(tb, expr, lokiBase) })
	report(t, r, nil)
	if len(got) != 1 || !math.IsNaN(got[0].Value) {
		t.Errorf("Query: got %v, want one NaN sample", got)
	}
}

func TestLokiQueryRefusesBeforeSending(t *testing.T) {
	p := fixtures.NewReplay(t, routes(t, nil))
	loki := alertrules.Loki{URL: p.Server(t).URL}
	tests := []struct {
		name string
		call func(testing.TB)
		want string
	}{
		{"a time before 1970", func(tb testing.TB) { loki.Push(tb).Query(tb, `vector(1)`, time.Time{}) },
			"alertrules: Loki query: the time is before 1970 or past 2262"},
		{"a tenant Push did not return", func(tb testing.TB) { (&alertrules.Tenant{}).Query(tb, `vector(1)`, lokiBase) },
			"alertrules: Loki query: the tenant is not one Push returned"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if r := run(t, tt.call); r.fatal != tt.want {
				t.Errorf("fatal:\n got %q\nwant %q", r.fatal, tt.want)
			}
		})
	}
	for _, req := range p.Requests() {
		if req.Route() != probeRoute {
			t.Errorf("sent %s, want the probe alone", req.Route())
		}
	}
}

func TestLokiUnusable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	closed := srv.URL
	srv.Close()
	x := []alertrules.Stream{stream(map[string]string{"c": "x"}, entry(time.Second, "one"))}
	const badURL = "alertrules: Loki URL is not an absolute http or https URL with no user, query or fragment"
	tests := []struct {
		name, url, want string
	}{
		{"no scheme", "localhost:3100", badURL},
		{"no host", "http:///loki", badURL},
		{"another scheme", "unix:///run/loki.sock", badURL},
		{"a user", "http://user:secret@localhost:3100", badURL},
		{"a query", "http://localhost:3100?token=secret", badURL},
		{"an empty query", "http://localhost:3100/?", badURL},
		{"a fragment", "http://localhost:3100#secret", badURL},
		{"nothing listening", closed, "alertrules: Loki push: the tenant probe: cannot connect to Loki"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := run(t, func(tb testing.TB) { alertrules.Loki{URL: tt.url}.Push(tb, x...) })
			if r.fatal != tt.want {
				t.Errorf("fatal:\n got %q\nwant %q", r.fatal, tt.want)
			}
		})
	}
}
