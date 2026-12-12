package measure

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"unicode/utf8"
)

// TestNewCounter_InvalidNameErrorsAtRegister pins the v4 name-validation
// shape: an invalid metric name no longer panics at construction — it is
// captured into the metric and surfaces as the Register error.
func TestNewCounter_InvalidNameErrorsAtRegister(t *testing.T) {
	invalid := []string{
		"",
		"123abc",
		"metric-name",
		"metric.name",
		"metric name",
		"metric\x00name",
		"metric\nname",
	}
	for _, name := range invalid {
		t.Run(name, func(t *testing.T) {
			c := NewCounter(name, "test", UnitCount) // must not panic
			mustRegisterDeclarationError(t, NewRegistry(""), c, "invalid metric name", name, name)
		})
	}
}

func TestNewCounter_ValidNameRegisters(t *testing.T) {
	valid := []string{
		"a",
		"_private",
		":colon",
		"abc_123",
		"A_B_C",
		"metric:submetric",
		"__internal",
	}
	for _, name := range valid {
		t.Run(name, func(t *testing.T) {
			if err := NewRegistry("").Register(NewCounter(name, "test", UnitCount)); err != nil {
				t.Errorf("Register(%q) = %v, want nil", name, err)
			}
		})
	}
}

func TestNewLabeledCounter_InvalidLabelNameErrorsAtRegister(t *testing.T) {
	invalid := []string{
		"",
		"123abc",
		"label-name",
		"label:name", // colons not allowed in labels
		"label.name",
	}
	for _, name := range invalid {
		t.Run(name, func(t *testing.T) {
			lc := NewLabeledCounter("valid_metric", "test", UnitCount, []string{name}) // must not panic
			mustRegisterDeclarationError(t, NewRegistry(""), lc, "invalid label name", "valid_metric", name)
		})
	}
}

// TestErroredMetric_RecordPathsAreInert pins the no-op contract for a metric
// carrying a construction error: every record method returns without
// recording and without panicking — including calls that would otherwise trip
// the label-arity or negative-delta panics, since an errored metric's label
// set is not trustworthy enough to judge arity against and there is nothing
// to corrupt. Serial: it captures slog.Default (the inert drops warn once per
// metric; TestErroredMetric_FirstDropWarnsOnce pins that contract).
func TestErroredMetric_RecordPathsAreInert(t *testing.T) {
	_ = captureDebugLogs(t) // absorb the expected one-time inert-record warnings

	c := NewCounter("bad name", "x", UnitCount)
	c.Inc()
	c.Add(-1) // would panic on a valid counter
	if got := c.val.Load(); got != 0 {
		t.Errorf("errored Counter value = %d, want 0", got)
	}

	g := NewGauge("bad name", "x", UnitNone)
	g.Set(3)
	g.Add(1)
	g.Sub(1)
	if got := g.Value(); got != 0 {
		t.Errorf("errored Gauge value = %v, want 0", got)
	}

	lc := NewLabeledCounter("inert_total", "x", UnitCount, []string{"bad-label", "m"})
	lc.Inc("wrong", "arity", "here") // would panic on a valid counter
	lc.Add(-5)                       // negative AND wrong arity: still a no-op
	lc.Delete("wrong")
	lc.Reset()
	if got := len(lc.vals); got != 0 {
		t.Errorf("errored LabeledCounter series = %d, want 0", got)
	}

	lg := NewLabeledGauge("inert_gauge", "x", UnitNone, []string{"__rsv"})
	lg.Set(1, "too", "many")
	lg.Delete("too", "many")
	if got := len(lg.vals); got != 0 {
		t.Errorf("errored LabeledGauge series = %d, want 0", got)
	}

	h := NewHistogram("inert_hist", "x", UnitNone, WithBuckets([]float64{2, 1}))
	h.Observe(0.5)
	if got := h.count.Load(); got != 0 {
		t.Errorf("errored Histogram count = %d, want 0", got)
	}

	lh := NewLabeledHistogram("inert_seconds", "x", UnitSeconds, []string{"le"})
	lh.Observe(0.5, "too", "many")
	lh.Seed("too", "many")
	tm := lh.NewTimer("wrong", "arity") // eager arity check is skipped when errored
	tm.ObserveDuration()                // observes into the inert histogram: no-op
	lh.Delete("v")
	if got := len(lh.vals); got != 0 {
		t.Errorf("errored LabeledHistogram series = %d, want 0", got)
	}
}

// TestConstruction_FirstErrorWins pins the capture order when a constructor
// sees several violations: the metric-name error is captured, and it is what
// registration reports (carrying the offending metric).
func TestConstruction_FirstErrorWins(t *testing.T) {
	lc := NewLabeledCounter("bad name", "x", UnitCount, []string{"also-bad"})
	mustRegisterDeclarationError(t, NewRegistry(""), lc, "invalid metric name", "bad name", "bad name")
}

// TestErroredMetric_FirstDropWarnsOnce pins the inert-record diagnostic for
// every metric type: the first record dropped on a metric carrying a
// construction error emits exactly one slog warning carrying the refusal's
// fixed problem and neither the metric's name nor the refusal's own
// rendering (mirroring the one-time cardinality warning), and later records stay
// silent no-ops. Registration is the reporting door, but a metric constructed
// and never registered would otherwise die with no diagnostic at all. Serial:
// it captures slog.Default.
func TestErroredMetric_FirstDropWarnsOnce(t *testing.T) {
	const warnMsg = "record dropped, metric carries a construction error"
	cases := []struct {
		kind    string
		metric  string
		problem string
		record  func()
	}{
		{"Counter", "bad name", "invalid metric name", func() {
			c := NewCounter("bad name", "x", UnitCount)
			c.Inc()
			c.Add(3)
		}},
		{"Gauge Set then Add", "bad gauge", "invalid metric name", func() {
			g := NewGauge("bad gauge", "x", UnitNone)
			g.Set(1)
			g.Add(2)
		}},
		{"LabeledCounter", "inert_total", "invalid label name", func() {
			lc := NewLabeledCounter("inert_total", "x", UnitCount, []string{"bad-label"})
			lc.Inc("v")
			lc.Add(2, "v")
		}},
		{"LabeledGauge", "inert_gauge", `label name uses the reserved "__" prefix`, func() {
			lg := NewLabeledGauge("inert_gauge", "x", UnitNone, []string{"__rsv"})
			lg.Set(1, "v")
			lg.Set(2, "v")
		}},
		{"Histogram", "inert_hist", "histogram bucket bounds must be strictly increasing", func() {
			h := NewHistogram("inert_hist", "x", UnitNone, WithBuckets([]float64{2, 1}))
			h.Observe(0.5)
			h.Observe(0.7)
		}},
		{"LabeledHistogram Seed then Observe", "inert_seconds", `label name "le" is reserved for the histogram bucket bound`, func() {
			lh := NewLabeledHistogram("inert_seconds", "x", UnitSeconds, []string{"le"})
			lh.Seed("v")
			lh.Observe(0.5, "v")
		}},
		{"LabeledHistogram via Timer", "inert_seconds", `label name "le" is reserved for the histogram bucket bound`, func() {
			lh := NewLabeledHistogram("inert_seconds", "x", UnitSeconds, []string{"le"})
			lh.NewTimer("v").ObserveDuration()
			lh.Observe(0.5, "v")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			buf := captureDebugLogs(t)
			tc.record()
			logs := buf.String()
			if got := strings.Count(logs, warnMsg); got != 1 {
				t.Fatalf("inert-record warnings after two records = %d, want exactly 1\nlogs: %s", got, logs)
			}
			if strings.Contains(logs, "metric=") || strings.Contains(logs, tc.metric) {
				t.Errorf("logs = %q, want no metric name in the warning", logs)
			}
			if got := loggedAttr(t, loggedLine(t, logs, warnMsg), "problem"); got != tc.problem {
				t.Errorf("problem attribute = %q, want %q", got, tc.problem)
			}
			if strings.Contains(logs, "error=") {
				t.Errorf("logs = %q, want no rendering of the construction error", logs)
			}
		})
	}
}

// TestValidMetric_RecordPathNeverWarns guards the fast path: a valid metric's
// records emit no inert-record warning (the warn branch is reachable only
// when a construction error was captured). Serial: it captures slog.Default.
func TestValidMetric_RecordPathNeverWarns(t *testing.T) {
	buf := captureDebugLogs(t)
	c := NewCounter("valid_total", "x", UnitCount)
	c.Inc()
	c.Add(2)
	if logs := buf.String(); strings.Contains(logs, "record dropped") {
		t.Errorf("valid metric records logged an inert-record warning: %q", logs)
	}
}

// TestValidate_CharacterRangeBoundaries pins the inclusive ends of isLetter's
// and isDigit's ranges: 'Z' is a letter, '0' and '9' are digits in a
// non-initial position. Dropping a boundary character would reject these
// otherwise-valid names.
func TestValidate_CharacterRangeBoundaries(t *testing.T) {
	if !isValidMetricName("Z") {
		t.Error(`isValidMetricName("Z") = false, want true (isLetter 'Z' boundary)`)
	}
	if !isValidMetricName("a0") {
		t.Error(`isValidMetricName("a0") = false, want true (isDigit '0' boundary)`)
	}
	if !isValidMetricName("a9") {
		t.Error(`isValidMetricName("a9") = false, want true (isDigit '9' boundary)`)
	}
}

func TestIsValidLabelName_digitAfterFirstChar(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want bool
	}{
		{"letter then digit", "label1", true},
		{"underscore then digit", "_0", true},
		{"letters and digits mixed", "http2xx", true},
		{"leading digit rejected", "1label", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := isValidLabelName(tc.in); got != tc.want {
				t.Errorf("isValidLabelName(%q) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

// TestNewLabeled_DuplicateLabelErrorsAtRegister pins the set-level uniqueness
// invariant: constructing any labeled metric with a repeated label name
// captures a DeclarationError carrying both the label and the metric, which
// surfaces at registration, since duplicate names would otherwise emit invalid series
// like {a="x",a="y"}.
func TestNewLabeled_DuplicateLabelErrorsAtRegister(t *testing.T) {
	dup := []string{"method", "method"}
	cases := []struct {
		name   string
		metric string
		make   func() Metric
	}{
		{"LabeledCounter", "dup_counter_total", func() Metric { return NewLabeledCounter("dup_counter_total", "test", UnitCount, dup) }},
		{"LabeledGauge", "dup_gauge", func() Metric { return NewLabeledGauge("dup_gauge", "test", UnitNone, dup) }},
		{"LabeledHistogram", "dup_hist_seconds", func() Metric { return NewLabeledHistogram("dup_hist_seconds", "test", UnitSeconds, dup) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mustRegisterDeclarationError(t, NewRegistry(""), tc.make(), "duplicate label name", tc.metric, "method")
		})
	}
}

// TestNewLabeledCounter_MutatingCallerSliceIsolated verifies the constructor owns
// its label-name slice: mutating the caller's original slice after construction
// does not alter the emitted label names.
func TestNewLabeledCounter_MutatingCallerSliceIsolated(t *testing.T) {
	labels := []string{"region"}
	lc := NewLabeledCounter("iso_counter_total", "test", UnitCount, labels)
	labels[0] = "zone" // mutate caller slice after construction
	lc.Inc("us-east")

	var b strings.Builder
	writeFamily(&b, lc)
	out := b.String()
	if !strings.Contains(out, `region="us-east"`) {
		t.Errorf("expected owned label name region, got: %s", out)
	}
	if strings.Contains(out, `zone=`) {
		t.Errorf("caller-slice mutation leaked into emitted labels: %s", out)
	}
}

// TestNewLabeledHistogram_MutationCannotBypassLeGuard verifies that owning the
// label-name slice prevents a post-construction mutation of the caller's slice
// from injecting the reserved "le" name into the emitted series.
func TestNewLabeledHistogram_MutationCannotBypassLeGuard(t *testing.T) {
	labels := []string{"path"}
	lh := NewLabeledHistogram("iso_hist_seconds", "test", UnitSeconds, labels)
	labels[0] = "le" // would collide with the reserved bucket-bound label if not owned
	lh.Observe(0.5, "/api")

	var b strings.Builder
	writeFamily(&b, lh)
	out := b.String()
	if !strings.Contains(out, `path="/api"`) {
		t.Errorf("expected owned label name path, got: %s", out)
	}
	// The only le="..." occurrences must be the bucket-bound label, never a user
	// label carrying the observed value "/api".
	if strings.Contains(out, `le="/api"`) {
		t.Errorf("caller-slice mutation bypassed the reserved le guard: %s", out)
	}
}

// TestNewLabeled_ReservedPrefixErrorsAtRegister pins the Prometheus data-model
// guard: a label name beginning with the reserved "__" prefix (used for
// internal names like __name__) is captured at construction of any labeled
// metric and surfaces at registration carrying both the label and the metric,
// matching client_golang's checkLabelName rule.
func TestNewLabeled_ReservedPrefixErrorsAtRegister(t *testing.T) {
	reserved := []string{"__foo", "__name__", "__"}
	for _, name := range reserved {
		t.Run(name, func(t *testing.T) {
			cases := []struct {
				kind   string
				metric string
				make   func() Metric
			}{
				{"LabeledCounter", "rsv_counter_total", func() Metric { return NewLabeledCounter("rsv_counter_total", "test", UnitCount, []string{name}) }},
				{"LabeledGauge", "rsv_gauge", func() Metric { return NewLabeledGauge("rsv_gauge", "test", UnitNone, []string{name}) }},
				{"LabeledHistogram", "rsv_hist_seconds", func() Metric { return NewLabeledHistogram("rsv_hist_seconds", "test", UnitSeconds, []string{name}) }},
			}
			for _, tc := range cases {
				t.Run(tc.kind, func(t *testing.T) {
					mustRegisterDeclarationError(t, NewRegistry(""), tc.make(),
						`label name uses the reserved "__" prefix`, tc.metric, name)
				})
			}
		})
	}
}

// TestValidateLabelNames_SingleUnderscoreValid verifies a single leading
// underscore stays a valid label name; only the double-underscore "__" prefix
// is reserved.
func TestValidateLabelNames_SingleUnderscoreValid(t *testing.T) {
	cases := []struct {
		kind string
		make func() Metric
	}{
		{"LabeledCounter", func() Metric { return NewLabeledCounter("us_counter_total", "test", UnitCount, []string{"_foo"}) }},
		{"LabeledGauge", func() Metric { return NewLabeledGauge("us_gauge", "test", UnitNone, []string{"_foo"}) }},
		{"LabeledHistogram", func() Metric { return NewLabeledHistogram("us_hist_seconds", "test", UnitSeconds, []string{"_foo"}) }},
	}
	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			if err := NewRegistry("").Register(tc.make()); err != nil {
				t.Errorf("Register = %v, want nil for a single-underscore label", err)
			}
		})
	}
}

// TestSanitizeLabelValues_InvalidUTF8NoPanic pins the record-time UTF-8
// policy: recording an invalid-UTF-8 value of a label whose values are not
// declared never panics — the value is sanitized with the Unicode
// replacement character U+FFFD, the sanitized series appears in the
// exposition, a warning is logged exactly once, and a second record of the
// same bad value increments the SAME sanitized series without re-warning.
// Serial: it captures slog.Default.
func TestSanitizeLabelValues_InvalidUTF8NoPanic(t *testing.T) {
	buf := captureDebugLogs(t)
	bad := "\xff\xfe"
	lc := NewLabeledCounter("sanval_counter_total", "test", UnitCount, []string{"m"})
	lc.Inc(bad) // must not panic

	var b strings.Builder
	writeFamily(&b, lc)
	if out := b.String(); !strings.Contains(out, "\uFFFD") {
		t.Errorf("exposition missing U+FFFD replacement: %q", out)
	}
	if got := strings.Count(buf.String(), "label value contained invalid UTF-8"); got != 1 {
		t.Fatalf("sanitize warnings after first record = %d, want 1", got)
	}

	lc.Inc(bad) // same bad value: same sanitized series, no second warn
	if got := len(lc.vals); got != 1 {
		t.Fatalf("series count after repeated bad value = %d, want 1", got)
	}
	for _, v := range lc.vals {
		if got := v.Load(); got != 2 {
			t.Errorf("sanitized series value = %d, want 2", got)
		}
	}
	if got := strings.Count(buf.String(), "label value contained invalid UTF-8"); got != 1 {
		t.Errorf("sanitize warnings after second record = %d, want 1 (no re-warn)", got)
	}
}

// TestSanitizeLabelValues_NoPanicAllTypes verifies the no-panic UTF-8 policy
// on a label whose values are not declared holds across every labeled metric
// type. Serial: it captures slog.Default.
func TestSanitizeLabelValues_NoPanicAllTypes(t *testing.T) {
	bad := "\xff\xfe"
	cases := []struct {
		kind string
		fn   func()
	}{
		{"LabeledCounter", func() { NewLabeledCounter("sanval2_counter_total", "test", UnitCount, []string{"m"}).Inc(bad) }},
		{"LabeledGauge", func() { NewLabeledGauge("sanval_gauge", "test", UnitNone, []string{"m"}).Set(1, bad) }},
		{"LabeledHistogram", func() {
			NewLabeledHistogram("sanval_hist_seconds", "test", UnitSeconds, []string{"m"}).Observe(0.5, bad)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			buf := captureDebugLogs(t)
			tc.fn() // must not panic
			if !strings.Contains(buf.String(), "label value contained invalid UTF-8") {
				t.Errorf("logs = %q, want sanitize warning", buf.String())
			}
		})
	}
}

// TestSanitizeLabelValues_WarningNamesPositionNotValue pins what a label value
// forwarded from a record may put in a log: nothing. The warning carries the
// sanitized value's label POSITION and neither the value nor the label's own
// name, which is a declaration operand, so a credential the caller placed
// before the invalid byte, however short, never reaches a log sink, and a
// long hostile value cannot size the record. Serial: it captures slog.Default.
func TestSanitizeLabelValues_WarningNamesPositionNotValue(t *testing.T) {
	const credential = "test-token-0123456789abcdef" // gitleaks:allow
	cases := []struct {
		name  string
		value string
	}{
		{"short credential before the invalid byte", credential + "\xff"},
		{"long hostile value", "\u0085\u202e\u2028" + credential + "\xff" + strings.Repeat("b", 300)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			buf := captureDebugLogs(t)
			NewLabeledCounter("cred_sanval_total", "test", UnitCount, []string{"region", "token"}).Inc("eu", tc.value)
			line := loggedLine(t, buf.String(), "label value contained invalid UTF-8")
			if got := loggedAttr(t, line, "label_index"); got != "1" {
				t.Errorf("label_index attribute = %q, want the sanitized value's position %q", got, "1")
			}
			if strings.Contains(line, "label=") || strings.Contains(line, "token") {
				t.Errorf("warning %q names the label, which the declaration supplied", line)
			}
			for i := 0; i+6 <= len(credential); i++ {
				if part := credential[i : i+6]; strings.Contains(line, part) {
					t.Fatalf("warning %q holds %q, part of the label value's credential", line, part)
				}
			}
			if strings.Contains(line, "value=") || strings.Contains(line, "bbbb") {
				t.Errorf("warning %q carries the label value, want its position alone", line)
			}
		})
	}
}

// TestSanitizeHelp_InvalidUTF8NoPanic pins the construction-time help-text
// UTF-8 policy: constructing any metric with invalid-UTF-8 help never panics —
// the help is sanitized with U+FFFD and a warning is logged naming the metric.
// Serial: it captures slog.Default.
func TestSanitizeHelp_InvalidUTF8NoPanic(t *testing.T) {
	badHelp := "\xff\xfe"
	cases := []struct {
		kind   string
		metric string
		fn     func()
	}{
		{"Counter", "sanhelp_counter_total", func() { NewCounter("sanhelp_counter_total", badHelp, UnitCount) }},
		{"LabeledCounter", "sanhelp_lcounter_total", func() { NewLabeledCounter("sanhelp_lcounter_total", badHelp, UnitCount, []string{"m"}) }},
		{"Gauge", "sanhelp_gauge", func() { NewGauge("sanhelp_gauge", badHelp, UnitNone) }},
		{"LabeledGauge", "sanhelp_lgauge", func() { NewLabeledGauge("sanhelp_lgauge", badHelp, UnitNone, []string{"m"}) }},
		{"Histogram", "sanhelp_hist_seconds", func() { NewHistogram("sanhelp_hist_seconds", badHelp, UnitSeconds) }},
		{"LabeledHistogram", "sanhelp_lhist_seconds", func() { NewLabeledHistogram("sanhelp_lhist_seconds", badHelp, UnitSeconds, []string{"m"}) }},
	}
	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			buf := captureDebugLogs(t)
			tc.fn() // must not panic
			logs := buf.String()
			if !strings.Contains(logs, "help text contained invalid UTF-8") {
				t.Fatalf("logs = %q, want help sanitize warning", logs)
			}
			if strings.Contains(logs, "metric=") || strings.Contains(logs, tc.metric) {
				t.Errorf("logs = %q, want no metric name in the warning", logs)
			}
		})
	}
}

// TestSanitizeHelp_ExpositionCarriesReplacement verifies the sanitized help
// text reaches the exposition HELP line carrying the U+FFFD replacement, for
// both an unlabeled counter (counter.go wiring) and a labeled histogram
// (histogram.go wiring). Serial: it captures slog.Default.
func TestSanitizeHelp_ExpositionCarriesReplacement(t *testing.T) {
	_ = captureDebugLogs(t) // absorb the expected sanitize warnings

	c := NewCounter("sanhelp_expo_counter_total", "bad\xff\xfehelp", UnitCount)
	c.Inc()
	var cb strings.Builder
	writeFamily(&cb, c)
	if out := cb.String(); !strings.Contains(out, "# HELP sanhelp_expo_counter_total bad\uFFFDhelp") {
		t.Errorf("counter HELP = %q, want U+FFFD replacement", out)
	}

	lh := NewLabeledHistogram("sanhelp_expo_hist_seconds", "bad\xff\xfehelp", UnitSeconds, []string{"m"})
	lh.Observe(0.5, "x")
	var hb strings.Builder
	writeFamily(&hb, lh)
	if out := hb.String(); !strings.Contains(out, "# HELP sanhelp_expo_hist_seconds bad\uFFFDhelp") {
		t.Errorf("labeled histogram HELP = %q, want U+FFFD replacement", out)
	}
}

// TestValidateLabelValues_ValidSucceeds verifies that well-formed UTF-8 label
// values (including multi-byte runes) create series without panicking and are
// emitted in the exposition.
func TestValidateLabelValues_ValidSucceeds(t *testing.T) {
	lc := NewLabeledCounter("okval_counter_total", "test", UnitCount, []string{"lang"})
	lc.Inc("héllo") // multi-byte UTF-8
	lc.Inc("plain")

	var b strings.Builder
	writeFamily(&b, lc)
	out := b.String()
	if !strings.Contains(out, `lang="héllo"`) {
		t.Errorf("expected multi-byte UTF-8 label value in output, got: %s", out)
	}
	if !strings.Contains(out, `lang="plain"`) {
		t.Errorf("expected plain label value in output, got: %s", out)
	}
}

// TestSanitizeHelp_WarningOmitsHelp pins the help-text warning's content: it
// reports the repair and names neither the help nor the metric, so a short
// secret pasted into either stays out of the log. Serial: it captures
// slog.Default.
func TestSanitizeHelp_WarningOmitsHelp(t *testing.T) {
	buf := captureDebugLogs(t)
	const secret = "help-s3cr3t"                              // gitleaks:allow
	NewCounter("help_secret_total", secret+"\xff", UnitCount) // must not panic

	line := loggedLine(t, buf.String(), "help text contained invalid UTF-8")
	if strings.Contains(line, "s3cr3t") || strings.Contains(line, "help=") {
		t.Errorf("warning %q carries the help text", line)
	}
	if strings.Contains(line, "metric=") || strings.Contains(line, "help_secret_total") {
		t.Errorf("warning %q names the metric", line)
	}
}

// TestWarnings_NameNoDeclaredName pins what the two warnings a declaration
// reaches before validation carry: a metric name is caller text, valid or
// not, so neither names it and neither renders the refusal's operands. The
// fixture's name is 300 bytes of invalid, bidi-reordering text, which is what
// reached a record in full before. Serial: it captures slog.Default.
func TestWarnings_NameNoDeclaredName(t *testing.T) {
	buf := captureDebugLogs(t)
	name := strings.Repeat("n", 100) + "\xff\u202e" + strings.Repeat("m", 40) + strings.Repeat("z", 300-144)
	if len(name) != 300 {
		t.Fatalf("fixture name is %d bytes, want 300", len(name))
	}
	NewCounter(name, "bad\xffhelp", UnitCount).Inc()

	for _, msg := range []string{"help text contained invalid UTF-8", "record dropped, metric carries a construction error"} {
		t.Run(msg, func(t *testing.T) {
			line := loggedLine(t, buf.String(), msg)
			if strings.Contains(line, "metric=") || strings.Contains(line, "nnn") || strings.Contains(line, "zzz") {
				t.Errorf("warning %q carries the declared name", line)
			}
			if !utf8.ValidString(line) || strings.Contains(line, "\u202e") {
				t.Errorf("warning %q carries the name's invalid bytes", line)
			}
		})
	}
	t.Run("the inert-record warning reports the refusal's problem", func(t *testing.T) {
		line := loggedLine(t, buf.String(), "record dropped, metric carries a construction error")
		if got := loggedAttr(t, line, "problem"); got != "invalid metric name" {
			t.Errorf("problem attribute = %q, want %q", got, "invalid metric name")
		}
	})
}

// TestDeclarationErrorRenderingCarriesNoOperand pins where the refused metric
// name and the refused value live. Both are caller text, so they reach a
// caller through the accessors alone and no default rendering of the error
// prints them. The goSyntax and valueCopy subtests are what a plain unexported
// string fails: fmt reads an unexported field by reflection, so the operand is
// boxed behind a pointer that fmt can only print as an address.
func TestDeclarationErrorRenderingCarriesNoOperand(t *testing.T) {
	const secret = "api-key-s3cr3t" // gitleaks:allow
	err := declarationError(secret, secret, "invalid metric name", nil)

	t.Run("accessors", func(t *testing.T) {
		if err.Metric() != secret || err.Value() != secret {
			t.Errorf("Metric(), Value() = %q, %q, want %q twice", err.Metric(), err.Value(), secret)
		}
	})
	t.Run("message", func(t *testing.T) {
		if msg := err.Error(); msg != "measure: invalid metric name" || strings.Contains(msg, "s3cr3t") {
			t.Errorf("Error() = %q, want exactly %q", msg, "measure: invalid metric name")
		}
	})
	t.Run("marshalJSON", func(t *testing.T) {
		b, marshalErr := json.Marshal(err)
		if marshalErr != nil {
			t.Fatalf("json.Marshal: %v", marshalErr)
		}
		if strings.Contains(string(b), "s3cr3t") {
			t.Errorf("json.Marshal = %s, want no part of the operand", b)
		}
	})
	t.Run("nestedSlogRecord", func(t *testing.T) {
		var buf bytes.Buffer
		slog.New(slog.NewJSONHandler(&buf, nil)).Error("refused", "errs", []error{err})
		if strings.Contains(buf.String(), "s3cr3t") {
			t.Errorf("JSONHandler nested record = %s, want no part of the operand", buf.String())
		}
	})
	t.Run("goSyntax", func(t *testing.T) {
		if rendered := fmt.Sprintf("%#v", err); strings.Contains(rendered, "s3cr3t") {
			t.Errorf("%%#v = %s, want no part of the operand", rendered)
		}
	})
	t.Run("valueCopy", func(t *testing.T) {
		copied := *err
		for _, rendered := range []string{fmt.Sprintf("%v", copied), fmt.Sprintf("%+v", copied)} {
			if strings.Contains(rendered, "s3cr3t") {
				t.Errorf("a value copy rendered %s, want no part of the operand", rendered)
			}
		}
	})
}
