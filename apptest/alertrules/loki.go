package alertrules

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// Loki is the HTTP API of a running Loki that a test pushes timed lines to
// and queries. It must run with auth_enabled set, so that each [Loki.Push]
// writes to a tenant of its own; docs/alert-rules.md names the rest of the
// configuration a test needs for production's answers.
type Loki struct {
	// URL is the API's http or https URL, such as http://127.0.0.1:3100,
	// with any path prefix and no user, query or fragment.
	URL string
}

// Stream is one log stream: its labels and its lines.
type Stream struct {
	Labels  map[string]string
	Entries []Entry
}

// Entry is one log line at its time. It carries no structured metadata.
type Entry struct {
	Time time.Time
	Line string
}

// Sample is one series of an instant vector.
type Sample struct {
	Labels map[string]string
	Value  float64
}

// Tenant is the Loki tenant one [Loki.Push] wrote to.
type Tenant struct {
	base *url.URL
	id   string
}

const (
	// lokiAnswerCap is the most answer body Push and Query read; a longer
	// answer fails the test.
	lokiAnswerCap = 16 << 20
	// lokiQuoteCap bounds the parse error a failure quotes.
	lokiQuoteCap = 512
)

// lokiPushBudget bounds a whole Push: the probe, the push and every
// read-back query.
var lokiPushBudget = 2 * time.Minute

// lokiClient sends straight to the URL, past any proxy the environment
// names, and returns a redirect as the answer, so that no request, tenant
// or line goes anywhere but the Loki the test names. Its timeout bounds
// each request, the answer's body included.
var lokiClient = &http.Client{
	Transport: lokiTransport(),
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
	Timeout: time.Minute,
}

func lokiTransport() *http.Transport {
	tr, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		tr = &http.Transport{}
	}
	tr = tr.Clone()
	tr.Proxy = nil
	return tr
}

// The times Loki can store: nanoseconds since 1970 in an int64.
var (
	lokiEarliest = time.Unix(0, 0)
	lokiLatest   = time.Unix(0, math.MaxInt64)
)

// Push sends the streams to a new tenant and returns it once Loki returns
// every entry sent, so that a query never answers from a partial or shared
// tenant. Before sending it checks that Loki refuses a query with no
// tenant, the proof that each Push has a tenant of its own; a Push with no
// stream makes that check alone and returns an empty tenant.
//
// Streams with the same labels are one stream, and each stream's entries
// are sent in time order; the caller's streams are left as they are. A
// stream with no label or no entry, a label name a LogQL selector cannot
// name, an empty label value, text that is not valid UTF-8, a time before
// 1970 or past 2262, and two entries of one stream with the same time and
// line fail the test before anything is sent: Loki would refuse them, drop
// the label, or keep one copy. A failure names streams and entries by
// their position in the arguments and never quotes a label, a line or
// Loki's text.
func (l Loki) Push(t testing.TB, streams ...Stream) *Tenant {
	t.Helper()
	base, ok := lokiURL(l.URL)
	if !ok {
		t.Fatalf("alertrules: Loki URL is not an absolute http or https URL with no user, query or fragment")
	}
	pushed, err := merge(streams)
	if err != nil {
		t.Fatalf("alertrules: Loki push: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), lokiPushBudget)
	defer cancel()
	tn := &Tenant{base: base, id: "apptest-" + rand.Text()}
	if err := tn.probe(ctx); err != nil {
		t.Fatalf("alertrules: Loki push: %v", err)
	}
	if len(pushed) == 0 {
		return tn
	}
	if err := tn.push(ctx, pushed); err != nil {
		t.Fatalf("alertrules: Loki push: %v", err)
	}
	if err := tn.readBack(ctx, pushed); err != nil {
		t.Fatalf("alertrules: Loki push: %v", err)
	}
	return tn
}

// Query returns the instant vector expr gives at, in label order: one
// evaluation as Loki's ruler makes it, with no for or keep_firing_for
// applied. A failure quotes Loki's text only for a parse error, which
// describes expr; any other refusal is named by its class, since its text
// can quote the tenant's labels and lines. An answer over 16 MiB fails the
// test.
func (tn *Tenant) Query(t testing.TB, expr string, at time.Time) []Sample {
	t.Helper()
	if tn == nil || tn.base == nil {
		t.Fatalf("alertrules: Loki query: the tenant is not one Push returned")
	}
	if !storable(at) {
		t.Fatalf("alertrules: Loki query: the time is before 1970 or past 2262")
	}
	v, err := tn.query(t.Context(), expr, at)
	if err != nil {
		t.Fatalf("alertrules: Loki query: %v", err)
	}
	return v
}

// lokiURL parses raw as Push takes it.
func lokiURL(raw string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, false
	}
	ok := (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && u.User == nil &&
		u.Opaque == "" && u.RawQuery == "" && !u.ForceQuery && u.Fragment == ""
	return u, ok
}

func storable(at time.Time) bool {
	return !at.Before(lokiEarliest) && !at.After(lokiLatest)
}

// pushed is one stream as Push sends it: its labels, its entries in time
// order, and the position in Push's arguments of the first stream that
// carried its labels, which every failure names.
type pushed struct {
	labels  map[string]string
	entries []Entry
	arg     int
}

// merge joins the streams that share labels into copies and sorts each
// one's entries by time, keeping the given order among entries of one
// time. It refuses what Loki would refuse or collapse.
func merge(streams []Stream) ([]pushed, error) {
	var out []pushed
	at := map[string]int{}
	for si, s := range streams {
		if err := checkStream(s); err != nil {
			return nil, fmt.Errorf("stream %d %w", si, err)
		}
		key := labelKey(s.Labels)
		i, ok := at[key]
		if !ok {
			i = len(out)
			at[key] = i
			out = append(out, pushed{labels: maps.Clone(s.Labels), arg: si})
		}
		out[i].entries = append(out[i].entries, s.Entries...)
	}
	for i := range out {
		es := out[i].entries
		slices.SortStableFunc(es, func(a, b Entry) int { return a.Time.Compare(b.Time) })
		if repeats(es) {
			return nil, fmt.Errorf("stream %d repeats an entry's time and line, which Loki keeps once", out[i].arg)
		}
	}
	return out, nil
}

// checkStream returns what Push refuses in s, as the rest of a sentence
// naming the stream.
func checkStream(s Stream) error {
	if len(s.Labels) == 0 {
		return errors.New("has no label")
	}
	for k, v := range s.Labels {
		switch {
		case !isLabelName(k):
			return errors.New("has a label name a LogQL selector cannot name")
		case v == "":
			return errors.New("has an empty label value, which Loki stores as no label")
		case !utf8.ValidString(v):
			return errors.New("has a label value that is not valid UTF-8")
		}
	}
	if len(s.Entries) == 0 {
		return errors.New("has no entry")
	}
	for ei, e := range s.Entries {
		if !storable(e.Time) {
			return fmt.Errorf("entry %d is before 1970 or past 2262", ei)
		}
		if !utf8.ValidString(e.Line) {
			return fmt.Errorf("entry %d is not valid UTF-8", ei)
		}
	}
	return nil
}

// isLabelName reports whether name is a label name a LogQL stream selector
// takes unquoted: a letter or underscore, then letters, digits and
// underscores.
func isLabelName(name string) bool {
	if name == "" {
		return false
	}
	for i := range len(name) {
		c := name[i]
		letter := c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		if !letter && (i == 0 || c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// repeats reports whether two of the time-ordered entries share a time and
// a line.
func repeats(es []Entry) bool {
	for run := 0; run < len(es); {
		end := run + 1
		for end < len(es) && es[end].Time.Equal(es[run].Time) {
			end++
		}
		seen := map[string]bool{}
		for _, e := range es[run:end] {
			if seen[e.Line] {
				return true
			}
			seen[e.Line] = true
		}
		run = end
	}
	return false
}

// labelKey is a label set's identity: its pairs in name order, each part
// quoted so that no label's text can stand for another's.
func labelKey(labels map[string]string) string {
	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		b.WriteString(strconv.Quote(k))
		b.WriteByte('=')
		b.WriteString(strconv.Quote(labels[k]))
		b.WriteByte(',')
	}
	return b.String()
}

// probe sends a query with no tenant and requires Loki's 401, which it
// gives only with auth_enabled set.
func (tn *Tenant) probe(ctx context.Context) error {
	status, _, err := tn.send(ctx, http.MethodGet, "/loki/api/v1/query", url.Values{"query": {"vector(0)"}}, nil, false)
	if err != nil {
		return fmt.Errorf("the tenant probe: %w", err)
	}
	if status != http.StatusUnauthorized {
		return fmt.Errorf("a query with no tenant answers status %d, not 401: run Loki with auth_enabled: true, "+
			"so that each Push has a tenant of its own (docs/alert-rules.md)", status)
	}
	return nil
}

// push sends every stream in one request of Loki's JSON push form.
func (tn *Tenant) push(ctx context.Context, streams []pushed) error {
	type wireStream struct {
		Stream map[string]string `json:"stream"`
		Values [][2]string       `json:"values"`
	}
	body := struct {
		Streams []wireStream `json:"streams"`
	}{Streams: make([]wireStream, len(streams))}
	for i, s := range streams {
		values := make([][2]string, len(s.entries))
		for j, e := range s.entries {
			values[j] = [2]string{strconv.FormatInt(e.Time.UnixNano(), 10), e.Line}
		}
		body.Streams[i] = wireStream{Stream: s.labels, Values: values}
	}
	data, err := json.Marshal(body)
	if err != nil {
		return errors.New("cannot encode the streams")
	}
	status, _, err := tn.send(ctx, http.MethodPost, "/loki/api/v1/push", nil, data, true)
	if err != nil {
		return err
	}
	if status != http.StatusNoContent {
		return fmt.Errorf("the push answers status %d, not 204; Loki's text is not shown, as it can quote labels and lines: "+
			"check the limits docs/alert-rules.md names", status)
	}
	return nil
}

// readBack counts, for each pushed stream, the entries Loki returns for
// its labels over one window holding every pushed entry, against the
// entries pushed to every stream those labels select. A short count means
// Loki refused or hid an entry; a long one, that the tenant holds entries
// this Push did not send.
func (tn *Tenant) readBack(ctx context.Context, streams []pushed) error {
	oldest, newest := streams[0].entries[0].Time, streams[0].entries[0].Time
	for _, s := range streams {
		oldest = minTime(oldest, s.entries[0].Time)
		newest = maxTime(newest, s.entries[len(s.entries)-1].Time)
	}
	// The range ends at newest, which it holds, and opens before oldest;
	// Loki takes a range in whole milliseconds.
	window := newest.Sub(oldest).Truncate(time.Millisecond) + time.Millisecond
	for _, s := range streams {
		want := 0
		for _, o := range streams {
			if selects(s.labels, o.labels) {
				want += len(o.entries)
			}
		}
		expr := fmt.Sprintf("sum(count_over_time(%s [%dms]))", streamSelector(s.labels), window.Milliseconds())
		v, err := tn.query(ctx, expr, newest)
		if err != nil {
			return fmt.Errorf("stream %d read-back: %w", s.arg, err)
		}
		got := 0
		if len(v) == 1 {
			got = int(v[0].Value)
		}
		if got != want {
			return fmt.Errorf("stream %d reads back %d of the %d entries pushed: "+
				"check reject_old_samples and query_ingesters_within (docs/alert-rules.md)", s.arg, got, want)
		}
	}
	return nil
}

// selects reports whether a selector of sel's pairs matches a stream of
// labels.
func selects(sel, labels map[string]string) bool {
	for k, v := range sel {
		if w, ok := labels[k]; !ok || w != v {
			return false
		}
	}
	return true
}

// streamSelector writes labels as a LogQL stream selector of = matchers.
func streamSelector(labels map[string]string) string {
	var b strings.Builder
	b.WriteByte('{')
	for i, k := range slices.Sorted(maps.Keys(labels)) {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(strconv.Quote(labels[k]))
	}
	b.WriteByte('}')
	return b.String()
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// lokiAnswer is the part of a query answer Query reads.
type lokiAnswer struct {
	Status string `json:"status"`
	Data   struct {
		Result     *[]lokiSeries `json:"result"`
		ResultType string        `json:"resultType"`
	} `json:"data"`
}

type lokiSeries struct {
	Metric map[string]string `json:"metric"`
	Value  []json.RawMessage `json:"value"`
}

// query runs expr as an instant query at at and returns its vector.
func (tn *Tenant) query(ctx context.Context, expr string, at time.Time) ([]Sample, error) {
	q := url.Values{"query": {expr}, "time": {at.UTC().Format(time.RFC3339Nano)}}
	status, body, err := tn.send(ctx, http.MethodGet, "/loki/api/v1/query", q, nil, true)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, refusal(status, body)
	}
	var a lokiAnswer
	if err := json.Unmarshal(body, &a); err != nil {
		return nil, errors.New("the answer is not Loki's JSON")
	}
	switch {
	case a.Status != "success":
		return nil, errors.New("the answer's status is not success")
	case a.Data.ResultType != "vector" || a.Data.Result == nil:
		return nil, errors.New("the answer is not a vector")
	}
	out := make([]Sample, len(*a.Data.Result))
	for i, r := range *a.Data.Result {
		var ts float64
		var text string
		if r.Metric == nil || len(r.Value) != 2 ||
			json.Unmarshal(r.Value[0], &ts) != nil || json.Unmarshal(r.Value[1], &text) != nil {
			return nil, fmt.Errorf("series %d is not a metric with a time and a value", i)
		}
		f, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return nil, fmt.Errorf("series %d value is not a number", i)
		}
		out[i] = Sample{Labels: r.Metric, Value: f}
	}
	slices.SortFunc(out, func(a, b Sample) int { return cmp.Compare(labelKey(a.Labels), labelKey(b.Labels)) })
	return out, nil
}

// refusal names a query's refusal by its class. Only a parse error is
// quoted, as it describes the expression; other refusals can quote the
// tenant's labels and lines.
func refusal(status int, body []byte) error {
	text := string(body)
	const pipeline = "pipeline error: '"
	switch {
	case status != http.StatusBadRequest:
	case strings.HasPrefix(text, "parse error"):
		line, _, _ := strings.Cut(text, "\n")
		return errors.New(strings.ToValidUTF8(line[:min(len(line), lokiQuoteCap)], "\uFFFD"))
	case strings.HasPrefix(text, pipeline):
		name, _, _ := strings.Cut(text[len(pipeline):], "'")
		if !isLabelName(name) {
			name = "of an unknown kind"
		}
		return fmt.Errorf("pipeline error %s, which fails the rule's evaluation in Loki too: "+
			"keep such lines out with an __error__ filter", name)
	case strings.HasPrefix(text, "log queries are not supported as an instant query"):
		return errors.New("a log query, and Query takes a metric query, as a rule does")
	}
	return fmt.Errorf("the query answers status %d; Loki's text is not shown, as it can quote labels and lines", status)
}

// send makes one request, under the tenant when tenant is set, and returns
// the answer's status and body. Its errors are fixed text: a failed
// request is named by its class and never by its URL.
func (tn *Tenant) send(ctx context.Context, method, path string, q url.Values, body []byte, tenant bool) (int, []byte, error) {
	u := tn.base.JoinPath(path)
	u.RawQuery = q.Encode()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), rd)
	if err != nil {
		return 0, nil, errors.New("cannot build the request")
	}
	if tenant {
		req.Header.Set("X-Scope-OrgID", tn.id)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := lokiClient.Do(req)
	if err != nil {
		return 0, nil, requestError(err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, lokiAnswerCap+1))
	if err != nil {
		return 0, nil, requestError(err)
	}
	if len(data) > lokiAnswerCap {
		return 0, nil, errors.New("the answer is over the 16 MiB cap")
	}
	return resp.StatusCode, data, nil
}

// requestError names a failed request by its class.
func requestError(err error) error {
	var timeout interface{ Timeout() bool }
	var op *net.OpError
	switch {
	case errors.As(err, &timeout) && timeout.Timeout():
		return errors.New("the request timed out")
	case errors.As(err, &op) && op.Op == "dial":
		return errors.New("cannot connect to Loki")
	}
	return errors.New("the request failed before Loki answered")
}
