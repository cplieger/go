package alertrules

import (
	"bytes"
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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// Loki is the HTTP API of a running Loki that a test pushes timed lines to
// and queries. docs/alert-rules.md names the settings it must run with.
type Loki struct {
	// URL is the API's http or https URL, such as http://127.0.0.1:3100,
	// with any path prefix and no user, query or fragment. It must reach
	// Loki with the X-Scope-OrgID header intact.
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

// Tenant is the Loki tenant a successful [Loki.Push] wrote to. Only a
// Tenant a Push returned can query.
type Tenant struct {
	base *url.URL
	id   string
}

const (
	// lokiAnswerCap is the most answer body Push and Query read; a longer
	// answer fails the test.
	lokiAnswerCap = 16 << 20
	// lokiMaxSpan is the longest time a Push's entries may span: the
	// ingester.max_chunk_age of testdata/loki/config.yaml.
	lokiMaxSpan = 8760 * time.Hour
)

var (
	// lokiPushBudget bounds a whole Push, and lokiRequestTimeout each
	// request; the client's timeout is a longer backstop.
	lokiPushBudget     = 2 * time.Minute
	lokiRequestTimeout = time.Minute

	errPushBudget     = errors.New("push budget")
	errRequestTimeout = errors.New("request timeout")
)

// lokiClient sends straight to the URL: no proxy, no redirect followed, and
// no connection kept idle, where Go's transport would log any bytes Loki
// sent after its answer. So no request, tenant or line goes anywhere but
// the Loki the test names, and nothing Loki sends after an answer reaches
// the test log.
var lokiClient = &http.Client{
	Transport: &http.Transport{
		DialContext:            (&net.Dialer{Timeout: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:    10 * time.Second,
		MaxResponseHeaderBytes: 64 << 10,
		DisableKeepAlives:      true,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
	Timeout: 2 * time.Minute,
}

// The times Loki can store: nanoseconds since 1970 in an int64.
var (
	lokiEarliest = time.Unix(0, 0)
	lokiLatest   = time.Unix(0, math.MaxInt64)
)

// Push sends the streams to a new tenant and returns it once, for each
// stream's labels, a count over one window holding every entry equals the
// entries sent to the streams those labels select. A Push with no stream
// returns an empty tenant.
//
// Before sending, it checks that a query with no tenant gets Loki's 401,
// which Loki gives only with auth_enabled, and refuses input Loki would
// refuse or change; docs/alert-rules.md lists each check. Each Push's
// tenant is its own only if the URL reaches Loki with the X-Scope-OrgID
// header intact. Streams with the same labels are one stream, sent in time
// order; the caller's streams are left as they are. A failure names a
// stream or entry only by its position in the arguments, never by a
// label, a line or Loki's text.
func (l Loki) Push(t testing.TB, streams ...Stream) *Tenant {
	t.Helper()
	ctx, cancel := context.WithTimeoutCause(t.Context(), lokiPushBudget, errPushBudget)
	defer cancel()
	base, ok := lokiURL(l.URL)
	if !ok {
		t.Fatalf("alertrules: Loki URL is not an absolute http or https URL with a host and no user, query or fragment")
	}
	pushed, err := merge(streams)
	if err == nil {
		err = ended(ctx)
	}
	if err != nil {
		t.Fatalf("alertrules: Loki push: %v", err)
	}
	tn := &Tenant{base: base, id: "apptest-" + rand.Text()}
	err = tn.probe(ctx)
	if err == nil && len(pushed) > 0 {
		err = tn.push(ctx, pushed)
		if err == nil {
			err = tn.readBack(ctx, pushed)
		}
	}
	if err == nil {
		err = ended(ctx)
	}
	if err != nil {
		t.Fatalf("alertrules: Loki push: %v", err)
	}
	return tn
}

// Query returns the instant vector expr gives at, in the order Loki
// returns it: one evaluation as Loki's ruler makes it, with no for or
// keep_firing_for applied. A failure quotes no label, line or Loki text;
// a parse error shows at most its line and column.
func (tn *Tenant) Query(t testing.TB, expr string, at time.Time) []Sample {
	t.Helper()
	if tn == nil || tn.base == nil {
		t.Fatalf("alertrules: Loki query: the tenant is not one Push returned")
	}
	if !storable(at) {
		t.Fatalf("alertrules: Loki query: the time is before 1970 or past 2262")
	}
	v, err := tn.query(t.Context(), expr, at, true)
	if err != nil {
		t.Fatalf("alertrules: Loki query: %v", err)
	}
	return v
}

// lokiURL parses raw as Push takes it.
func lokiURL(raw string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if err != nil || strings.Contains(raw, "#") {
		return nil, false
	}
	ok := (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" && u.User == nil &&
		u.Opaque == "" && u.RawQuery == "" && !u.ForceQuery
	return u, ok
}

func storable(at time.Time) bool {
	return !at.Before(lokiEarliest) && !at.After(lokiLatest)
}

// ended returns the reason ctx ended, if it has.
func ended(ctx context.Context) error {
	if ctx.Err() == nil {
		return nil
	}
	return causeError(ctx)
}

// causeError names why ctx ended.
func causeError(ctx context.Context) error {
	switch cause := context.Cause(ctx); {
	case errors.Is(cause, errPushBudget):
		return errors.New("the Push ran past its time budget")
	case errors.Is(cause, errRequestTimeout):
		return errors.New("the request timed out")
	}
	return errors.New("the test's context ended")
}

// pushed is one stream as Push sends it: its labels, its entries at their
// wire times in time order, and the position in Push's arguments of the
// first stream that carried its labels, which every failure names.
type pushed struct {
	labels  map[string]string
	entries []Entry
	arg     int
}

// merge joins the streams that share labels into copies, each entry at the
// time Loki receives, and orders them. It refuses what Loki would refuse or
// change.
func merge(streams []Stream) ([]pushed, error) {
	var out []pushed
	at := map[string]int{}
	for si, s := range streams {
		if err := checkStream(s); err != nil {
			return nil, fmt.Errorf("stream %d %w", si, err)
		}
		if _, named := s.Labels["service_name"]; named != hasServiceName(streams[0]) {
			return nil, fmt.Errorf("streams 0 and %d differ in setting service_name, which Loki may add "+
				"and so make them one stream: set it on every stream or on none", si)
		}
		key := labelKey(s.Labels)
		i, ok := at[key]
		if !ok {
			i = len(out)
			at[key] = i
			out = append(out, pushed{labels: maps.Clone(s.Labels), arg: si})
		}
		for _, e := range s.Entries {
			out[i].entries = append(out[i].entries, Entry{Time: time.Unix(0, e.Time.UnixNano()).UTC(), Line: e.Line})
		}
	}
	if err := order(out); err != nil {
		return nil, err
	}
	return out, nil
}

func hasServiceName(s Stream) bool {
	_, ok := s.Labels["service_name"]
	return ok
}

// order sorts each stream's entries by time, keeping the given order among
// entries of one time, and refuses a repeated entry or a span longer than
// lokiMaxSpan.
func order(streams []pushed) error {
	if len(streams) == 0 {
		return nil
	}
	oldest, newest := streams[0].entries[0].Time, streams[0].entries[0].Time
	for i := range streams {
		es := streams[i].entries
		slices.SortStableFunc(es, func(a, b Entry) int { return a.Time.Compare(b.Time) })
		if repeats(es) {
			return fmt.Errorf("stream %d repeats an entry's time and line, which Loki keeps once", streams[i].arg)
		}
		oldest, newest = minTime(oldest, es[0].Time), maxTime(newest, es[len(es)-1].Time)
	}
	if newest.Sub(oldest) > lokiMaxSpan {
		return errors.New("the entries span more than a year, the most a Push takes")
	}
	return nil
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
// its labels over one window holding every pushed entry, at the newest
// entry's time, against the entries pushed to every stream those labels
// select. A short count means Loki refused or hid an entry; a long one,
// that the tenant holds entries this Push did not send.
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
		v, err := tn.query(ctx, expr, newest, false)
		if err != nil {
			return fmt.Errorf("stream %d read-back: %w", s.arg, err)
		}
		switch {
		case len(v) == 0:
			return fmt.Errorf("stream %d reads back none of the %d entries pushed: %s", s.arg, want, readBackHint)
		case len(v) > 1 || len(v[0].Labels) != 0:
			return fmt.Errorf("stream %d read-back is not one count", s.arg)
		case v[0].Value != float64(want):
			return fmt.Errorf("stream %d reads back a different count from the %d entries pushed: %s", s.arg, want, readBackHint)
		}
	}
	return nil
}

const readBackHint = "check reject_old_samples, query_ingesters_within and ingester.max_chunk_age (docs/alert-rules.md)"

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

// lokiAnswer is the part of a query answer Query reads. Pointers tell a
// JSON null or a missing member from a value.
type lokiAnswer struct {
	Status string `json:"status"`
	Data   struct {
		Result     *[]lokiSeries `json:"result"`
		ResultType string        `json:"resultType"`
	} `json:"data"`
}

type lokiSeries struct {
	Metric map[string]*string `json:"metric"`
	Value  []json.RawMessage  `json:"value"`
}

// query runs expr as an instant query at at and returns its vector. own is
// set for the caller's expression, whose refusal is named by its class; a
// read-back's refusal is named by its status alone.
func (tn *Tenant) query(ctx context.Context, expr string, at time.Time, own bool) ([]Sample, error) {
	q := url.Values{"query": {expr}, "time": {at.UTC().Format(time.RFC3339Nano)}}
	status, body, err := tn.send(ctx, http.MethodGet, "/loki/api/v1/query", q, nil, true)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, refusal(status, body, own)
	}
	var a lokiAnswer
	if !utf8.Valid(body) || json.Unmarshal(body, &a) != nil {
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
		if out[i], err = r.sample(); err != nil {
			return nil, fmt.Errorf("series %d %w", i, err)
		}
	}
	return out, nil
}

// sample reads one series of a vector, refusing a JSON null where Loki
// writes a time, a label value or a sample value.
func (r *lokiSeries) sample() (Sample, error) {
	labels, ok := metric(r.Metric)
	var ts *float64
	var text *string
	if !ok || len(r.Value) != 2 || json.Unmarshal(r.Value[0], &ts) != nil || ts == nil ||
		json.Unmarshal(r.Value[1], &text) != nil || text == nil {
		return Sample{}, errors.New("is not a metric with a time and a value")
	}
	f, err := strconv.ParseFloat(*text, 64)
	if err != nil {
		return Sample{}, errors.New("value is not a number")
	}
	return Sample{Labels: labels, Value: f}, nil
}

// metric returns a series' labels, refusing a missing metric or a label
// whose value is not a string.
func metric(m map[string]*string) (map[string]string, bool) {
	if m == nil {
		return nil, false
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		if v == nil {
			return nil, false
		}
		out[k] = *v
	}
	return out, true
}

// lokiErrorKinds are the pipeline error kinds Loki sets; a refusal names
// only these, since a line can set __error__ to any text.
var lokiErrorKinds = []string{"JSONParserErr", "LabelFilterErr", "LogfmtParserErr", "SampleExtractionErr", "TemplateFormatErr"}

// parseErrorAt is the start of Loki's parse error: its line and column, of
// at most nine digits each, the only part of it a failure shows.
var parseErrorAt = regexp.MustCompile(`^parse error at line (\d{1,9}), col (\d{1,9}):`)

// refusal names a query's refusal by its class. It quotes no text Loki
// took from the tenant's labels or lines, or from a read-back selector.
func refusal(status int, body []byte, own bool) error {
	text := string(body)
	const pipeline = "pipeline error: '"
	switch {
	case status != http.StatusBadRequest || !own:
	case strings.HasPrefix(text, "parse error"):
		return lokiParseError(text)
	case strings.HasPrefix(text, pipeline):
		kind, _, _ := strings.Cut(text[len(pipeline):], "'")
		if !slices.Contains(lokiErrorKinds, kind) {
			kind = "of another kind"
		}
		return fmt.Errorf("pipeline error %s, which fails the rule's evaluation in Loki too: "+
			"keep such lines out with an __error__ filter", kind)
	case strings.HasPrefix(text, "log queries are not supported as an instant query"):
		return errors.New("a log query, and Query takes a metric query, as a rule does")
	}
	return fmt.Errorf("the query answers status %d; Loki's text is not shown, as it can quote labels and lines", status)
}

// lokiParseError names Loki's parse error by its position alone: the rest
// of its message can quote any word of the query.
func lokiParseError(text string) error {
	m := parseErrorAt.FindStringSubmatch(text)
	if m == nil {
		return errors.New("parse error")
	}
	return fmt.Errorf("parse error at line %s, col %s", m[1], m[2])
}

// send makes one request, under the tenant when tenant is set, and returns
// the answer's status and body. Its errors are fixed text: a failed
// request is named by its class and never by its URL.
func (tn *Tenant) send(ctx context.Context, method, path string, q url.Values, body []byte, tenant bool) (status int, data []byte, err error) {
	ctx, cancel := context.WithTimeoutCause(ctx, lokiRequestTimeout, errRequestTimeout)
	defer cancel()
	u := tn.base.JoinPath(path) //nolint:gosec // G125: path is one of this file's API path constants, never input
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
		return 0, nil, requestError(ctx, err, "the request failed before Loki answered")
	}
	defer func() { _ = resp.Body.Close() }()
	data, err = io.ReadAll(io.LimitReader(resp.Body, lokiAnswerCap+1))
	if err != nil {
		return 0, nil, requestError(ctx, err, "Loki's answer broke off")
	}
	if len(data) > lokiAnswerCap {
		return 0, nil, errors.New("the answer is over the 16 MiB cap")
	}
	return resp.StatusCode, data, nil
}

// requestError names a failed request by its class, and by other when
// it is neither a timeout nor a failed dial.
func requestError(ctx context.Context, err error, other string) error {
	if ctx.Err() != nil {
		return causeError(ctx)
	}
	var timeout interface{ Timeout() bool }
	var op *net.OpError
	switch {
	case errors.As(err, &timeout) && timeout.Timeout():
		return errors.New("the request timed out")
	case errors.As(err, &op) && op.Op == "dial":
		return errors.New("cannot connect to Loki")
	}
	return errors.New(other)
}
