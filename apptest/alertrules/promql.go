package alertrules

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/VictoriaMetrics/metricsql"
	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/measure/v3"
)

// ConditionRead is the read an app's condition collector makes.
type ConditionRead func(context.Context) ([]health.Condition, map[string][]string, error)

// PromQL is the app under test.
type PromQL struct {
	// Build returns a registry built as the app's composition root builds
	// it, with read as its condition collector's read (nil for an app with
	// no conditions). The helper calls it once.
	Build func(t testing.TB, read ConditionRead) *measure.Registry
	// Released maps every alert name the file has shipped: "" for an alert
	// in the file, its successor's name or "removed: <why>" for one that left.
	Released map[string]string
	// NoRule maps a code no rule selects to the reason.
	NoRule map[string]string
	// Read is the app's own read, over the state the test set up.
	Read ConditionRead
	// Codes is the app's condition code list; nil for an app with no conditions.
	Codes health.Codes
}

// CheckPromQL checks dir/promql.yaml and dir/promql_test.yaml against the
// registry app.Build returns: each series and label a rule reads is on the
// page, a matcher on a measure.WithValues label names declared values, by a
// plain list for a pattern, any other selector matches a served series, both
// skipping job and instance, condition selectors name listed, filtered codes,
// every code is decided, the condition family serves app.Read at scrape time,
// and each alert has a firing promtool case and a Released entry. Each finding
// is one t.Errorf; an unreadable file or registry is t.Fatalf.
func CheckPromQL(t testing.TB, dir string, app PromQL) {
	t.Helper()
	path := filepath.Join(dir, "promql.yaml")
	rules, err := load(path)
	if err != nil {
		t.Fatalf("alertrules: %v", err)
	}
	switch {
	case app.Build == nil:
		t.Fatalf("alertrules: PromQL.Build is nil")
	case app.Codes == nil && app.Read != nil:
		t.Fatalf("alertrules: PromQL.Read is set and PromQL.Codes is nil")
	case app.Codes != nil && app.Read == nil:
		t.Fatalf("alertrules: PromQL.Codes is set and PromQL.Read is nil")
	}
	decls, fams, a, readErr := gather(t, &app)
	prefix, ok := buildInfoPrefix(decls)
	if !ok {
		t.Fatalf("alertrules: the registry declares no <prefix>_build_info")
	}
	c := &promChecker{
		page:   pageOf(decls, fams),
		series: seriesOf(fams),
		cond:   prefix + "_condition",
		codes:  app.Codes,
		named:  map[string]bool{},
		firing: map[string][]string{},
	}
	var findings []string
	findings = append(findings, c.conditionFamily(decls)...)
	alerts := make([]string, 0, len(rules))
	for i := range rules {
		alerts = append(alerts, rules[i].Alert)
		findings = append(findings, c.rule(&rules[i])...)
	}
	findings = append(findings, c.decided(app.NoRule)...)
	if app.Codes != nil {
		if readErr != nil {
			t.Fatalf("alertrules: %v", readErr)
		}
		findings = append(findings, c.scrape(a, fams)...)
	}
	promtoolFindings, err := c.promtoolFile(filepath.Join(dir, "promql_test.yaml"), alerts)
	if err != nil {
		t.Fatalf("alertrules: %v", err)
	}
	findings = append(findings, promtoolFindings...)
	findings = append(findings, checkReleased(path, alerts, app.Released)...)
	for _, f := range findings {
		t.Errorf("alertrules: %s", f)
	}
}

// gather builds the app's registry over a recording read and gathers it
// once, returning what the read gave during the Gather.
func gather(t testing.TB, app *PromQL) ([]measure.Declaration, []measure.Family, answer, error) {
	t.Helper()
	rec := &readRecorder{read: app.Read}
	var read ConditionRead
	if app.Read != nil {
		read = rec.wrapped
	}
	reg := app.Build(t, read)
	if reg == nil {
		t.Fatalf("alertrules: PromQL.Build returned a nil registry")
	}
	rec.start()
	fams, err := reg.Gather(t.Context())
	a, readErr := rec.stop()
	if err != nil {
		t.Errorf("alertrules: Gather: %v", err)
	}
	return reg.Declarations(), fams, a, readErr
}

// readRecorder wraps an app's read and keeps the last answer it gave
// while a Gather ran.
type readRecorder struct {
	read      ConditionRead
	config    map[string][]string
	err       error
	active    []health.Condition
	mu        sync.Mutex
	gathering bool
	called    bool
}

func (r *readRecorder) wrapped(ctx context.Context) ([]health.Condition, map[string][]string, error) {
	active, config, err := r.read(ctx)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.gathering {
		r.called = true
		r.active, r.config, r.err = active, config, err
	}
	return active, config, err
}

func (r *readRecorder) start() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.gathering = true
}

// answer is what the read gave during the Gather.
type answer struct {
	config map[string][]string
	active []health.Condition
}

func (r *readRecorder) stop() (answer, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.gathering = false
	switch {
	case !r.called:
		return answer{}, errors.New("the condition read was not called during Gather, so the family is not read at scrape time")
	case r.err != nil:
		return answer{}, fmt.Errorf("the condition read returned an error during Gather: %w", r.err)
	}
	return answer{active: r.active, config: r.config}, nil
}

const (
	buildInfoSuffix = "_build_info"
	codeLabel       = "code"
)

func buildInfoPrefix(decls []measure.Declaration) (string, bool) {
	for i := range decls {
		if p, ok := strings.CutSuffix(decls[i].Name, buildInfoSuffix); ok && p != "" {
			return p, true
		}
	}
	return "", false
}

// family is one family the page serves, as a selector sees it.
type family struct {
	// values are the lists the declaration gives by label, as
	// measure.Declaration.Values.
	values  map[string][]string
	labels  []string
	bucket  bool
	summary bool
}

// linuxOnly are the families measure reads from /proc and so serves on
// Linux only; a rule on one passes on any OS, since the images are Linux.
var linuxOnly = []string{
	"process_cpu_seconds_total", "process_resident_memory_bytes",
	"process_open_fds", "process_max_fds",
	"process_virtual_memory_bytes", "process_virtual_memory_max_bytes",
	"process_network_receive_bytes_total", "process_network_transmit_bytes_total",
}

// pageOf is every series name the /metrics page serves: each declaration
// not kept for chartdata only, a histogram's under its three suffixes, the
// Go and process families Gather adds, the Linux-only process families and
// the scrape's own up.
func pageOf(decls []measure.Declaration, fams []measure.Family) map[string]family {
	page := map[string]family{"up": {}}
	declared := map[string]bool{}
	for i := range decls {
		d := &decls[i]
		declared[d.Name] = true
		if d.Export == measure.ExportChartdata {
			continue
		}
		if d.Kind == measure.KindHistogram {
			addHistogram(page, d.Name, family{labels: d.Labels, values: d.Values})
			continue
		}
		page[d.Name] = family{labels: d.Labels, values: d.Values}
	}
	for i := range fams {
		if !declared[fams[i].Name] {
			addGathered(page, &fams[i])
		}
	}
	for _, name := range linuxOnly {
		if _, ok := page[name]; !ok {
			page[name] = family{}
		}
	}
	return page
}

// addGathered adds a family Gather returns with no declaration, a Go or
// process family, with the labels its samples carry.
func addGathered(page map[string]family, f *measure.Family) {
	var labels []string
	for _, s := range f.Samples {
		for _, l := range s.Labels {
			if !slices.Contains(labels, l.Name) {
				labels = append(labels, l.Name)
			}
		}
	}
	switch f.Type {
	case measure.TypeHistogram:
		addHistogram(page, f.Name, family{labels: labels})
	case measure.TypeSummary:
		page[f.Name] = family{labels: labels, summary: true}
		page[f.Name+"_sum"] = family{labels: labels}
		page[f.Name+"_count"] = family{labels: labels}
	default:
		page[f.Name] = family{labels: labels}
	}
}

func addHistogram(page map[string]family, name string, f family) {
	page[name+"_sum"] = f
	page[name+"_count"] = f
	f.bucket = true
	page[name+"_bucket"] = f
}

// scrapeLabels are the labels the scrape adds to every series.
var scrapeLabels = []string{"job", "instance"}

// promChecker holds what the rules are checked against and what they named.
type promChecker struct {
	page map[string]family
	// series holds, per series name, the label sets the Gather served,
	// le and quantile included; a family with no series has no entry.
	series map[string][]map[string]string
	// named records each code a rule selects, firing each positive code by
	// alert.
	named  map[string]bool
	firing map[string][]string
	cond   string
	codes  health.Codes
}

// conditionFamily checks the condition family's declaration: a gauge on
// code and id with Codes set, absent with Codes nil.
func (c *promChecker) conditionFamily(decls []measure.Declaration) []string {
	i := slices.IndexFunc(decls, func(d measure.Declaration) bool { return d.Name == c.cond })
	_, served := c.page[c.cond]
	switch {
	case c.codes == nil && (i >= 0 || served):
		return []string{fmt.Sprintf("%s exists while PromQL.Codes is nil; a condition family is served from a health.Codes list", c.cond)}
	case c.codes == nil:
		return nil
	case i < 0:
		return []string{fmt.Sprintf("%s is not declared; PromQL.Codes is set", c.cond)}
	case decls[i].Kind != measure.KindGauge || !slices.Equal(decls[i].Labels, []string{"code", "id"}):
		return []string{fmt.Sprintf("%s is a %s on %v, not a gauge on [code id]", c.cond, decls[i].Kind, decls[i].Labels)}
	}
	return nil
}

func (c *promChecker) rule(r *Rule) []string {
	e, err := metricsql.Parse(r.Expr)
	if err != nil {
		return []string{fmt.Sprintf("%s: expr does not parse: %v", r.Alert, err)}
	}
	var out []string
	sels := selectorsOf(e)
	if len(sels) == 0 {
		return []string{r.Alert + ": reads no series"}
	}
	carried := slices.Clone(scrapeLabels)
	for _, s := range sels {
		f, problems := c.selector(r.Alert, s)
		out = append(out, problems...)
		carried = append(carried, f.labels...)
		if f.bucket {
			carried = append(carried, "le")
		}
		if f.summary {
			carried = append(carried, "quantile")
		}
	}
	grouping, defined := groupingOf(e)
	carried = append(carried, defined...)
	for _, l := range grouping {
		if !slices.Contains(carried, l) {
			out = append(out, fmt.Sprintf("%s: groups by %s, which no family the rule reads carries", r.Alert, l))
		}
	}
	return out
}

// selector checks one selector's family and matchers, and a condition
// selector's codes and filter.
func (c *promChecker) selector(alert string, s selector) (f family, out []string) {
	shown := string(s.m.AppendString(nil))
	name, ok := metricName(s.m)
	if !ok {
		return family{}, []string{fmt.Sprintf("%s: selector %s names no metric by =, so its family cannot be known", alert, shown)}
	}
	f, ok = c.page[name]
	if !ok {
		return family{}, []string{fmt.Sprintf("%s: reads %s, which the page does not serve", alert, name)}
	}
	allowed := append(slices.Clone(scrapeLabels), f.labels...)
	if f.bucket {
		allowed = append(allowed, "le")
	}
	if f.summary {
		allowed = append(allowed, "quantile")
	}
	for _, group := range s.m.LabelFilterss {
		for _, lf := range group[1:] {
			if !slices.Contains(allowed, lf.Label) {
				out = append(out, fmt.Sprintf("%s: %s matches label %s, which %s does not declare", alert, shown, lf.Label, name))
			}
		}
	}
	if name == c.cond && c.codes != nil {
		return f, append(out, c.condition(alert, shown, s)...)
	}
	if len(out) == 0 {
		out = append(out, c.values(alert, shown, name, s)...)
	}
	return f, out
}

// values checks each matcher on a label whose values the family declares
// against that list, and reports a selector none of whose or-groups admits
// a declared value on each such label, or whose admitting groups no series
// the Gather served satisfies, on every matcher on a label that declares
// no values, job and instance aside. A family with no series skips the
// served check.
func (c *promChecker) values(alert, shown, name string, s selector) []string {
	f := c.page[name]
	var out []string
	open := make([][]metricsql.LabelFilter, 0, len(s.m.LabelFilterss))
	for _, group := range s.m.LabelFilterss {
		var rest []metricsql.LabelFilter
		on := map[string][]metricsql.LabelFilter{}
		for _, lf := range group[1:] {
			list, ok := f.values[lf.Label]
			if !ok || slices.Contains(scrapeLabels, lf.Label) {
				rest = append(rest, lf)
				continue
			}
			out = append(out, declared(alert, shown, name, lf, list)...)
			on[lf.Label] = append(on[lf.Label], lf)
		}
		if admits(f.values, on) {
			open = append(open, rest)
		}
	}
	if len(open) == 0 {
		return append(out, fmt.Sprintf("%s: %s matches no value %s declares", alert, shown, name))
	}
	served, ok := c.series[name]
	matches := func(filters []metricsql.LabelFilter) bool { return slices.ContainsFunc(served, seriesMatcher(filters)) }
	if ok && !slices.ContainsFunc(open, matches) {
		out = append(out, fmt.Sprintf("%s: %s matches no series the page served", alert, shown))
	}
	return out
}

// admits reports whether, for each label in on, some value values declares
// for it passes all of that label's matchers, each pattern compiled as
// Prometheus 3 compiles it. A pattern Prometheus does not parse admits none.
func admits(values map[string][]string, on map[string][]metricsql.LabelFilter) bool {
	for label, filters := range on {
		tests := make([]func(string) bool, 0, len(filters))
		for _, lf := range filters {
			equal := func(v string) bool { return v == lf.Value }
			if lf.IsRegexp {
				re, err := promRegexp(lf.Value)
				if err != nil {
					return false
				}
				equal = re.MatchString
			}
			tests = append(tests, func(v string) bool { return equal(v) != lf.IsNegative })
		}
		passes := func(v string) bool {
			return !slices.ContainsFunc(tests, func(test func(string) bool) bool { return !test(v) })
		}
		if !slices.ContainsFunc(values[label], passes) {
			return false
		}
	}
	return true
}

// declared checks one matcher against list, the values name declares for
// its label: an = or != value must be on it, and a =~ or !~ pattern must
// be a plain list of literals, each on it.
func declared(alert, shown, name string, lf metricsql.LabelFilter, list []string) []string {
	given := []string{lf.Value}
	if lf.IsRegexp {
		var ok bool
		if given, ok = literals(lf.Value); !ok {
			return []string{refused(alert, shown, name, lf, list)}
		}
	}
	var out []string
	for _, v := range given {
		if !slices.Contains(list, v) {
			out = append(out, fmt.Sprintf("%s: %s names %s %q, which %s does not declare; its %s values are %s", alert, shown, lf.Label, v, name, lf.Label, quoted(list)))
		}
	}
	return out
}

// refused words the finding on a pattern that is not a plain list, with
// the declared values the pattern matches as the list to write.
func refused(alert, shown, name string, lf metricsql.LabelFilter, list []string) string {
	var hit []string
	if re, err := promRegexp(lf.Value); err == nil {
		for _, v := range list {
			if re.MatchString(v) {
				hit = append(hit, regexp.QuoteMeta(v))
			}
		}
	}
	head := fmt.Sprintf("%s: %s matches %s by a pattern that is not a plain list of literals", alert, shown, lf.Label)
	if hit == nil {
		return fmt.Sprintf("%s, and it matches none of the values %s declares for it: %s", head, name, quoted(list))
	}
	op := "=~"
	if lf.IsNegative {
		op = "!~"
	}
	return fmt.Sprintf("%s; write the declared values it matches: %s%s%q", head, lf.Label, op, strings.Join(hit, "|"))
}

func quoted(list []string) string {
	out := make([]string, len(list))
	for i, v := range list {
		out[i] = strconv.Quote(v)
	}
	return strings.Join(out, ", ")
}

// anchored is pattern anchored at both ends, with "." matching a newline.
func anchored(pattern string) string {
	return "^(?s:" + pattern + ")$"
}

// promFlags are the flags Prometheus 3 parses a matcher's pattern with.
const promFlags = syntax.Perl | syntax.DotNL

// promRegexp compiles a matcher's pattern as Prometheus 3 does: parsed
// alone, then anchored (labels.NewFastRegexMatcher in
// prometheus/model/labels/regexp.go).
func promRegexp(pattern string) (*regexp.Regexp, error) {
	parsed, err := syntax.Parse(pattern, promFlags)
	if err != nil {
		return nil, err
	}
	return regexp.Compile(anchored(parsed.String()))
}

// literals answers the strings pattern matches when regexp/syntax parses it,
// as Prometheus 3 does, into only literals, empty matches, classes,
// concatenations and alternations, with no case folding but the one-rune
// fold literal the parser writes for a two-rune orbit such as B|b, the same
// tree as (?i)b. The parser factors fetch|feed into fe(?:tch|ed), so a
// concatenation is a literal before one other part. A list writes each
// string in full, so a pattern whose strings hold more bytes than it is not.
// A rune UTF-8 cannot encode, such as a surrogate, is refused.
func literals(pattern string) ([]string, bool) {
	re, err := syntax.Parse(pattern, promFlags)
	if err != nil {
		return nil, false
	}
	left := len(pattern)
	return strs(re, "", &left)
}

// strs answers prefix before each string re matches, in parse order
// without repeats, or false when re holds another node or its strings
// hold more bytes than left. Each string is built once, at its leaf, and
// charged to left there.
func strs(re *syntax.Regexp, prefix string, left *int) ([]string, bool) {
	if re.Flags&syntax.FoldCase != 0 {
		return foldStrs(re, prefix, left)
	}
	switch re.Op {
	case syntax.OpEmptyMatch:
		return leaf(left, prefix)
	case syntax.OpLiteral:
		if !encodable(re.Rune) {
			return nil, false
		}
		return leaf(left, prefix+string(re.Rune))
	case syntax.OpCharClass:
		return classStrs(re.Rune, prefix, left)
	case syntax.OpConcat:
		return concatStrs(re.Sub, prefix, left)
	case syntax.OpAlternate:
		return altStrs(re.Sub, prefix, left)
	default:
		return nil, false
	}
}

// leaf answers s alone, charging its bytes to left, or false once left is
// spent.
func leaf(left *int, s string) ([]string, bool) {
	if *left -= len(s); *left < 0 {
		return nil, false
	}
	return []string{s}, true
}

// encodable reports whether UTF-8 can encode every rune of rs; it cannot
// encode a surrogate, which string() turns into U+FFFD.
func encodable(rs []rune) bool {
	return !slices.ContainsFunc(rs, func(r rune) bool { return !utf8.ValidRune(r) })
}

// altStrs answers an alternation's strings without repeats.
func altStrs(subs []*syntax.Regexp, prefix string, left *int) ([]string, bool) {
	var out []string
	seen := map[string]bool{}
	for _, sub := range subs {
		alts, ok := strs(sub, prefix, left)
		if !ok {
			return nil, false
		}
		for _, a := range alts {
			if seen[a] {
				continue
			}
			seen[a] = true
			out = append(out, a)
		}
	}
	return out, true
}

// foldStrs answers a case-folded node's strings when it is the one-rune
// literal the parser writes for a two-rune list such as B|b; any other
// folding is not a list.
func foldStrs(re *syntax.Regexp, prefix string, left *int) ([]string, bool) {
	if re.Op != syntax.OpLiteral || len(re.Rune) != 1 {
		return nil, false
	}
	r := re.Rune[0]
	other := unicode.SimpleFold(r)
	if other == r || unicode.SimpleFold(other) != r {
		return nil, false
	}
	if *left -= 2*len(prefix) + utf8.RuneLen(r) + utf8.RuneLen(other); *left < 0 {
		return nil, false
	}
	return []string{prefix + string(r), prefix + string(other)}, true
}

// classStrs answers each rune of a class's ranges, lo-hi pairs as
// syntax.Regexp.Rune holds them. A class with no ranges matches nothing,
// which no list does.
func classStrs(ranges []rune, prefix string, left *int) ([]string, bool) {
	if len(ranges) == 0 {
		return nil, false
	}
	var out []string
	for i := 0; i < len(ranges); i += 2 {
		for r := ranges[i]; r <= ranges[i+1]; r++ {
			n := utf8.RuneLen(r)
			if *left -= len(prefix) + n; n < 0 || *left < 0 {
				return nil, false
			}
			out = append(out, prefix+string(r))
		}
	}
	return out, true
}

// concatStrs answers a concatenation's strings when it is a plain literal
// before one other part: the literal before each string of that part. The
// parser merges adjacent literals, so a factored list has this shape.
func concatStrs(subs []*syntax.Regexp, prefix string, left *int) ([]string, bool) {
	if len(subs) != 2 || subs[0].Op != syntax.OpLiteral || subs[0].Flags&syntax.FoldCase != 0 || !encodable(subs[0].Rune) {
		return nil, false
	}
	return strs(subs[1], prefix+string(subs[0].Rune), left)
}

// seriesMatcher returns a test of one label set against filters, with
// Prometheus semantics: a pattern is anchored at both ends with "." matching
// a newline, and an absent label is "". A value compiles because
// metricsql.Parse compiled it inside ^(?:...)$.
func seriesMatcher(filters []metricsql.LabelFilter) func(map[string]string) bool {
	var tests []func(map[string]string) bool
	for _, lf := range filters {
		if slices.Contains(scrapeLabels, lf.Label) {
			continue
		}
		equal := func(v string) bool { return v == lf.Value }
		if lf.IsRegexp {
			equal = regexp.MustCompile(anchored(lf.Value)).MatchString
		}
		tests = append(tests, func(labels map[string]string) bool { return equal(labels[lf.Label]) != lf.IsNegative })
	}
	return func(labels map[string]string) bool {
		for _, test := range tests {
			if !test(labels) {
				return false
			}
		}
		return true
	}
}

// seriesOf is every series the Gather served, by the name a selector reads
// it under.
func seriesOf(fams []measure.Family) map[string][]map[string]string {
	out := map[string][]map[string]string{}
	for i := range fams {
		for j := range fams[i].Samples {
			addSeries(out, fams[i].Name, &fams[i].Samples[j])
		}
	}
	return out
}

// addSeries adds one sample's series: a histogram's under _bucket with le,
// _sum and _count, a summary's under its name with quantile, _sum and
// _count.
func addSeries(out map[string][]map[string]string, name string, smp *measure.Sample) {
	add := func(n string, labels map[string]string) { out[n] = append(out[n], labels) }
	labels := map[string]string{}
	for _, l := range smp.Labels {
		labels[l.Name] = l.Value
	}
	switch {
	case smp.Histogram != nil:
		for _, b := range smp.Histogram.Buckets {
			add(name+"_bucket", with(labels, "le", promFloat(b.UpperBound)))
		}
		add(name+"_bucket", with(labels, "le", "+Inf"))
	case smp.Summary != nil:
		for _, q := range smp.Summary.Quantiles {
			add(name, with(labels, "quantile", promFloat(q.Quantile)))
		}
	default:
		add(name, labels)
		return
	}
	add(name+"_sum", labels)
	add(name+"_count", labels)
}

func with(labels map[string]string, name, value string) map[string]string {
	out := maps.Clone(labels)
	out[name] = value
	return out
}

// promFloat renders a bound or quantile as Prometheus 3 stores it, which
// rewrites the exposition's value on ingestion: Go's shortest form, with
// ".0" added when that form has no dot or exponent, so 2 is "2.0" and 1e6
// "1e+06", and either zero "0.0" (labels.FormatOpenMetricsFloat;
// https://prometheus.io/docs/prometheus/latest/migration/).
func promFloat(v float64) string {
	if v == 0 {
		return "0.0"
	}
	s := strconv.FormatFloat(v, 'g', -1, 64)
	if strings.ContainsAny(s, "e.") {
		return s
	}
	return s + ".0"
}

// condition checks a selector on the condition family: a code matcher of
// listed codes, an id matcher only for codes with a subject, and a filter
// that drops 0 before the value is used.
func (c *promChecker) condition(alert, shown string, s selector) []string {
	var out []string
	var codes []string
	for _, group := range s.m.LabelFilterss {
		named, hasID, problems := c.codeMatchers(group[1:])
		for _, p := range problems {
			out = append(out, fmt.Sprintf("%s: %s %s", alert, shown, p))
		}
		if hasID {
			out = append(out, c.subjectless(alert, shown, named)...)
		}
		codes = append(codes, named...)
	}
	for _, code := range codes {
		c.named[code] = true
	}
	if reached, ok := filtered(s.path); !ok {
		out = append(out, fmt.Sprintf("%s: %s reaches %s before a comparison that drops 0 (== 1, > 0 or != 0)", alert, shown, reached))
	}
	if inhibits(s.path) {
		return out
	}
	if !keepsLabel(s.path, codeLabel) {
		return append(out, fmt.Sprintf("%s: %s selects codes but the alert drops the code label, so it cannot say which code fired", alert, shown))
	}
	for _, code := range codes {
		if !slices.Contains(c.firing[alert], code) {
			c.firing[alert] = append(c.firing[alert], code)
		}
	}
	return out
}

// subjectless reports each code an id matcher sits beside that has no
// subject, so no instance of it has an id.
func (c *promChecker) subjectless(alert, shown string, named []string) []string {
	var out []string
	for _, code := range named {
		if !slices.ContainsFunc(c.codes, func(cd health.Code) bool { return cd.Name == code && cd.Subject != "" }) {
			out = append(out, fmt.Sprintf("%s: %s matches id on code %s, which has no subject", alert, shown, code))
		}
	}
	return out
}

// codeMatchers reads one matcher group's code matchers: each = a literal
// or =~ an alternation of literals, naming listed codes.
func (c *promChecker) codeMatchers(filters []metricsql.LabelFilter) (named []string, hasID bool, problems []string) {
	for _, lf := range filters {
		switch {
		case lf.Label == "id":
			hasID = true
		case lf.Label != codeLabel:
		case lf.IsNegative:
			problems = append(problems, "matches code by != or !~, which selects codes nobody decided on")
		default:
			values := []string{lf.Value}
			if lf.IsRegexp {
				values = strings.Split(lf.Value, "|")
			}
			for _, v := range values {
				switch {
				case !literal(v):
					problems = append(problems, fmt.Sprintf("matches code by a pattern, %q, not a literal or an alternation of literals", lf.Value))
				case !slices.Contains(c.codes.Names(), v):
					problems = append(problems, fmt.Sprintf("names code %s, which is not in PromQL.Codes", v))
				default:
					named = append(named, v)
				}
			}
		}
	}
	if len(named) == 0 && len(problems) == 0 {
		problems = append(problems, "has no code matcher, so it selects codes nobody decided on")
	}
	return named, hasID, problems
}

// literal reports whether s is a code literal: snake-case characters only.
func literal(s string) bool {
	return s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyz0123456789_") == ""
}

// decided checks that each code is selected by a rule or is a NoRule key
// with a reason, and that each NoRule key is an unselected listed code.
func (c *promChecker) decided(noRule map[string]string) []string {
	var out []string
	for _, code := range c.codes.Names() {
		reason, excused := noRule[code]
		switch {
		case c.named[code] && excused:
			out = append(out, fmt.Sprintf("code %s is selected by a rule and also a NoRule key", code))
		case c.named[code]:
		case !excused:
			out = append(out, fmt.Sprintf("code %s is selected by no rule and is not a NoRule key", code))
		case strings.TrimSpace(reason) == "":
			out = append(out, fmt.Sprintf("NoRule gives code %s no reason", code))
		}
	}
	for _, code := range sortedKeys(noRule) {
		if !slices.Contains(c.codes.Names(), code) {
			out = append(out, fmt.Sprintf("NoRule key %s is not a code in PromQL.Codes", code))
		}
	}
	return out
}

// scrape checks the read's answer during the Gather against the codes and
// the condition family the Gather served.
func (c *promChecker) scrape(a answer, fams []measure.Family) []string {
	var out []string
	if err := c.codes.Validate(); err != nil {
		out = append(out, fmt.Sprintf("PromQL.Codes: %v", err))
	}
	for _, cond := range a.active {
		if err := c.codes.Check(cond); err != nil {
			out = append(out, fmt.Sprintf("the read's condition fails Codes.Check: %v", err))
		}
	}
	want := map[[2]string]float64{}
	for _, s := range c.codes.Series(a.active, a.config) {
		want[[2]string{s.Code, s.ID}] = 0
		if s.Active {
			want[[2]string{s.Code, s.ID}] = 1
		}
	}
	got := served(fams, c.cond)
	for _, k := range slices.SortedFunc(maps.Keys(want), compareKeys) {
		switch v, ok := got[k]; {
		case !ok:
			out = append(out, fmt.Sprintf("%s does not serve code=%q id=%q, which Codes.Series of the read gives at %v", c.cond, k[0], k[1], want[k]))
		case v != want[k]:
			out = append(out, fmt.Sprintf("%s serves code=%q id=%q at %v; Codes.Series of the read gives %v", c.cond, k[0], k[1], v, want[k]))
		}
	}
	for _, k := range slices.SortedFunc(maps.Keys(got), compareKeys) {
		if _, ok := want[k]; !ok {
			out = append(out, fmt.Sprintf("%s serves code=%q id=%q, which Codes.Series of the read does not give", c.cond, k[0], k[1]))
		}
	}
	return out
}

// served is the condition family's samples by code and id.
func served(fams []measure.Family, name string) map[[2]string]float64 {
	got := map[[2]string]float64{}
	f, ok := measure.Find(fams, name)
	if !ok {
		return got
	}
	for _, s := range f.Samples {
		var key [2]string
		for _, l := range s.Labels {
			switch l.Name {
			case codeLabel:
				key[0] = l.Value
			case "id":
				key[1] = l.Value
			}
		}
		got[key] = s.Value
	}
	return got
}

func compareKeys(a, b [2]string) int {
	if c := strings.Compare(a[0], b[0]); c != 0 {
		return c
	}
	return strings.Compare(a[1], b[1])
}

// promtoolFile reads the promtool file and checks its cases; a missing
// file is a finding, an unreadable one an error.
func (c *promChecker) promtoolFile(path string, alerts []string) ([]string, error) {
	cases, err := loadPromtool(path)
	switch {
	case isNotExist(err):
		return []string{path + ": missing; every alert needs a firing promtool case"}, nil
	case err != nil:
		return nil, err
	}
	return c.promtool(alerts, cases), nil
}

// promtool checks that each alert has a case with exp_alerts and that
// each code a rule fires on is the code label of one of its exp_alerts.
func (c *promChecker) promtool(alerts []string, cases map[string][]map[string]string) []string {
	var out []string
	for _, a := range alerts {
		exp := cases[a]
		if len(exp) == 0 {
			out = append(out, fmt.Sprintf("%s: promql_test.yaml has no alert_rule_test with a non-empty exp_alerts for it", a))
			continue
		}
		for _, code := range c.firing[a] {
			if !slices.ContainsFunc(exp, func(labels map[string]string) bool { return labels[codeLabel] == code }) {
				out = append(out, fmt.Sprintf("%s: promql_test.yaml has no exp_alerts entry with code: %s", a, code))
			}
		}
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}
