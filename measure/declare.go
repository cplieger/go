package measure

import (
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"
	"sync/atomic"
	"unicode/utf8"
)

// Unit is the unit a declaration's values are in, from a closed list.
// Values are in the base unit: seconds, never milliseconds.
type Unit string

// The units a declaration can take.
const (
	UnitSeconds Unit = "seconds"
	UnitBytes   Unit = "bytes"
	// UnitRatio is a share from 0 to 1.
	UnitRatio Unit = "ratio"
	UnitCount Unit = "count"
	// UnitNone is a plain number: a 0/1 condition, a state set, an info series
	// or a value in a unit the list does not hold.
	UnitNone Unit = "none"
)

// Kind is what a declaration's series hold.
type Kind string

// The kinds of declaration. A state set and an info series render as
// gauges, since text format 0.0.4 has no type for either.
const (
	KindCounter   Kind = "counter"
	KindGauge     Kind = "gauge"
	KindHistogram Kind = "histogram"
	// KindStateSet is one label set to 1 for the current state and 0 for the
	// others.
	KindStateSet Kind = "stateset"
	// KindInfo is a series whose labels carry the information, set to 1.
	KindInfo Kind = "info"
)

// Export says where a declaration's series are served.
type Export int

// The places a declaration's series can be served. The zero value is
// ExportMetric.
const (
	// ExportMetric serves the series on the /metrics page only.
	ExportMetric Export = iota
	// ExportChartdata never serves the series on the page; [Registry.Gather]
	// and [Registry.GatherOf] still read it, for charts.
	ExportChartdata
	// ExportBoth serves the series on the page and for charts.
	ExportBoth
)

// String returns "metric", "chartdata" or "both".
func (e Export) String() string {
	switch e {
	case ExportMetric:
		return "metric"
	case ExportChartdata:
		return "chartdata"
	case ExportBoth:
		return "both"
	}
	return fmt.Sprintf("Export(%d)", int(e))
}

// onPage reports whether the /metrics page serves the series.
func (e Export) onPage() bool { return e != ExportChartdata }

// Source says where a declaration's values come from.
type Source int

// The sources of a declaration's values.
const (
	// SourceRecorded is an instrument the program records into.
	SourceRecorded Source = iota
	// SourceRead is a [Desc] whose values a [Collector]'s function reads.
	SourceRead
)

// String returns "recorded" or "read".
func (s Source) String() string {
	switch s {
	case SourceRecorded:
		return "recorded"
	case SourceRead:
		return "read"
	}
	return fmt.Sprintf("Source(%d)", int(s))
}

// Declaration is the metadata of one declared series, as
// [Declared.Declaration] returns it. Its slices and map are fresh copies.
type Declaration struct {
	// Name is the registered name, registry prefix included, or the declared
	// name while the declaration is not registered.
	Name string
	Help string
	Kind Kind
	Unit Unit
	// Labels are the label names in declared order. A state set's last
	// label is its state label.
	Labels []string
	// Values are the lists [WithValues] declares, by label, each in declared
	// order; nil when no label declares one.
	Values map[string][]string
	// Unbounded are the labels declared with [WithUnbounded].
	Unbounded []string
	// Buckets are a histogram's finite bucket bounds, without +Inf.
	Buckets []float64
	// States are a state set's states, in declared order.
	States []string
	Export Export
	Source Source
}

// Declared is a declaration: one of this package's instruments or a
// collector's [Desc]. The interface is sealed.
type Declared interface {
	// Declaration returns the declaration's metadata.
	Declaration() Declaration
	declared() *declMeta
}

// declMeta is the part of a declaration every kind shares. Every field but
// final is fixed at construction.
type declMeta struct {
	final     atomic.Pointer[string] // the registered name; nil until registration
	base      string
	help      string
	kind      Kind
	unit      Unit
	labels    []string
	unbounded []string
	buckets   []float64
	states    []string
	values    [][]string // aligned with labels; a nil entry is an undeclared label
	export    Export
	source    Source
}

// fill records the fields every declaration fixes at construction; labels
// must be the caller's owned copy.
func (m *declMeta) fill(name, help string, kind Kind, unit Unit, labels []string, o *options) {
	m.base, m.help, m.kind, m.unit, m.labels = name, help, kind, unit, labels
	m.unbounded = slices.Clone(o.unbounded)
	m.export = o.export
	for _, v := range o.values {
		i := slices.Index(labels, v.label)
		if i < 0 {
			continue
		}
		if m.values == nil {
			m.values = make([][]string, len(labels))
		}
		m.values[i] = v.values
	}
}

// firstErr returns the first non-nil error, the one a construction captures.
func firstErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func (m *declMeta) declaration() Declaration {
	name := m.base
	if p := m.final.Load(); p != nil {
		name = *p
	}
	return Declaration{
		Name:      name,
		Help:      m.help,
		Kind:      m.kind,
		Unit:      m.unit,
		Labels:    slices.Clone(m.labels),
		Unbounded: slices.Clone(m.unbounded),
		Buckets:   slices.Clone(m.buckets),
		States:    slices.Clone(m.states),
		Values:    m.valuesByLabel(),
		Export:    m.export,
		Source:    m.source,
	}
}

func (m *declMeta) valuesByLabel() map[string][]string {
	var out map[string][]string
	for i, v := range m.values {
		if v == nil {
			continue
		}
		if out == nil {
			out = make(map[string][]string)
		}
		out[m.labels[i]] = slices.Clone(v)
	}
	return out
}

// Option configures a declaration. An option a declaration cannot take is a
// construction error, which surfaces at [Registry.Register].
type Option func(*options)

type options struct {
	buckets    []float64
	unbounded  []string
	seeds      [][]string
	values     []valueList
	export     Export
	bucketsSet bool
	seedsSet   bool
}

type valueList struct {
	label  string
	values []string
}

// WithBuckets sets a histogram instrument's bucket bounds, a strictly
// increasing list of finite values; le="+Inf" is implicit. An empty list
// leaves only the +Inf bucket. Without it, a histogram uses
// [DefaultBuckets]. It is a construction error on any other declaration.
func WithBuckets(bounds []float64) Option {
	return func(o *options) {
		o.buckets = bounds
		o.bucketsSet = true
	}
}

// WithExport sets where the declaration's series are served; the default is
// [ExportMetric].
func WithExport(e Export) Option {
	return func(o *options) { o.export = e }
}

// WithUnbounded declares labels whose values have no bound the program
// controls, such as a name a user types. Only an [ExportChartdata]
// declaration may carry one: on a declaration served on the page, and for a
// label the declaration does not have, it is a construction error.
func WithUnbounded(labels ...string) Option {
	return func(o *options) {
		o.unbounded = slices.Clone(labels)
	}
}

// WithValues declares the fixed list of values label takes, such as a result
// that is "ok" or "failed"; "" is a value. Give it once per label. A
// counter, gauge, histogram or state set whose labels all declare values
// seeds every combination at 0, and otherwise crosses each [WithSeed] set
// with the lists. An instrument panics on a value outside a list, and a
// [Collector] drops and reports such a sample. An unknown, state or
// [WithUnbounded] label, an empty list, a repeated or invalid-UTF-8 value and
// an unlabeled instrument are construction errors.
func WithValues(label string, values ...string) Option {
	return func(o *options) {
		o.values = append(o.values, valueList{label: label, values: slices.Clone(values)})
	}
}

// WithSeed creates each label set at 0 when the instrument is built, so an
// increase() rule sees a series before its first event. Each set holds one
// value per label in declared order, leaving out a state set's state label
// and every label [WithValues] declares; measure crosses each set with every
// combination of the declared lists. Seed the values known at start, from
// configuration. It is a construction error on an unlabeled instrument, an
// info series, a collector's [Desc], whose series a read function produces,
// and an instrument whose [WithValues] lists leave each set empty.
func WithSeed(labelSets ...[]string) Option {
	return func(o *options) {
		o.seeds = make([][]string, len(labelSets))
		for i, s := range labelSets {
			o.seeds[i] = slices.Clone(s)
		}
		o.seedsSet = true
	}
}

// seedSets yields each label-value set an instrument seeds, a fresh slice of
// its first n labels' values: every combination of the declared lists,
// crossed with each seed set, which holds the undeclared labels' values. With
// all n labels declared there is no seed set. The seeds must have passed
// [checkOptionFits], or a short set panics.
func seedSets(values, seeds [][]string, n int) iter.Seq[[]string] {
	var declared []int
	for i := range min(n, len(values)) {
		if values[i] != nil {
			declared = append(declared, i)
		}
	}
	bases := seeds
	if n > 0 && len(declared) == n {
		bases = [][]string{nil}
	}
	return func(yield func([]string) bool) {
		for _, base := range bases {
			pick := make([]int, len(declared))
			for more := true; more; more = nextPick(pick, values, declared) {
				if !yield(fillSet(base, values, declared, pick, n)) {
					return
				}
			}
		}
	}
}

// fillSet returns a fresh set of n values: values[i][pick[d]] at the d-th
// declared position i, and base's values in order everywhere else.
func fillSet(base []string, values [][]string, declared, pick []int, n int) []string {
	set := make([]string, 0, n)
	d, b := 0, 0
	for i := range n {
		if d < len(declared) && declared[d] == i {
			set = append(set, values[i][pick[d]])
			d++
			continue
		}
		set = append(set, base[b])
		b++
	}
	return set
}

// nextPick steps pick, one index into each declared list with the last list
// fastest, to the next combination, and reports false once it wraps.
func nextPick(pick []int, values [][]string, declared []int) bool {
	for k := len(pick) - 1; k >= 0; k-- {
		pick[k]++
		if pick[k] < len(values[declared[k]]) {
			return true
		}
		pick[k] = 0
	}
	return false
}

func applyOptions(opts []Option) options {
	var o options
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	return o
}

// unitSuffixes maps each base-unit name suffix to the unit it states.
var unitSuffixes = [...]struct {
	suffix string
	unit   Unit
}{
	{"_seconds", UnitSeconds},
	{"_bytes", UnitBytes},
	{"_ratio", UnitRatio},
}

// checkDeclaration refuses a declaration that contradicts itself: a unit off
// the list, a name suffix that disagrees with the kind or unit, an export off
// the list, or an unbounded label that is undeclared or served on the page.
func checkDeclaration(name string, kind Kind, unit Unit, labels []string, o *options) error {
	switch unit {
	case UnitSeconds, UnitBytes, UnitRatio, UnitCount, UnitNone:
	case "":
		return declarationError(name, "", "metric declares no unit", nil)
	default:
		return declarationError(name, string(unit), "metric declares a unit that is not seconds, bytes, ratio, count or none", nil)
	}
	if err := checkSuffix(name, kind, unit); err != nil {
		return err
	}
	if o.export < ExportMetric || o.export > ExportBoth {
		return declarationError(name, "", "metric declares an export that is not metric, chartdata or both", nil)
	}
	for _, l := range o.unbounded {
		if !slices.Contains(labels, l) {
			return declarationError(name, l, "metric declares an unbounded label that is not one of its labels", nil)
		}
		if o.export.onPage() {
			return declarationError(name, l, "metric declares an unbounded label and is served on /metrics; "+
				"only an ExportChartdata series may carry an unbounded label", nil)
		}
	}
	return nil
}

// checkSuffix refuses a name whose suffix contradicts the declaration, per
// https://prometheus.io/docs/practices/naming/: _total names a counter, and a
// base-unit suffix (before any _total) names its unit. A name with no such
// suffix contradicts nothing.
func checkSuffix(name string, kind Kind, unit Unit) error {
	base, total := strings.CutSuffix(name, "_total")
	if total && kind != KindCounter {
		return declarationError(name, string(kind), `metric name ends in "_total" but declares a kind other than counter`, nil)
	}
	for _, s := range unitSuffixes {
		if !strings.HasSuffix(base, s.suffix) || unit == s.unit {
			continue
		}
		if strings.HasSuffix(base, "_timestamp_seconds") {
			return declarationError(name, string(unit), `metric name ends in "_timestamp_seconds" but declares a unit other than seconds; a timestamp is in seconds`, nil)
		}
		return declarationError(name, string(unit), "metric name ends in a base-unit suffix that contradicts its declared unit", nil)
	}
	return nil
}

// checkValues refuses a [WithValues] the declaration cannot take. A state
// set's state label is its last label. An invalid-UTF-8 value is refused
// because the record path stores the sanitized repair, a series outside the
// list the value check compared as written.
func checkValues(name string, kind Kind, labels []string, o *options) error {
	stateLabel := ""
	if kind == KindStateSet && len(labels) > 0 {
		stateLabel = labels[len(labels)-1]
	}
	for i, v := range o.values {
		switch {
		case stateLabel != "" && v.label == stateLabel:
			return declarationError(name, v.label, "metric declares values for its state label, whose values are its states", nil)
		case !slices.Contains(labels, v.label):
			return declarationError(name, v.label, "metric declares values for a label that is not one of its labels", nil)
		case slices.ContainsFunc(o.values[:i], func(p valueList) bool { return p.label == v.label }):
			return declarationError(name, v.label, "metric declares one label's values twice", nil)
		case len(v.values) == 0:
			return declarationError(name, v.label, "metric declares a label with an empty list of values", nil)
		case slices.Contains(o.unbounded, v.label):
			return declarationError(name, v.label, "metric declares a label both unbounded and with a list of values", nil)
		}
		for j, val := range v.values {
			if !utf8.ValidString(val) {
				return declarationError(name, val, "metric declares a label value that is not valid UTF-8", nil)
			}
			if slices.Contains(v.values[:j], val) {
				return declarationError(name, val, "metric declares a label value twice", nil)
			}
		}
	}
	return nil
}

// checkOptionFits refuses the options a declaration of this shape cannot
// take. seedArity is the number of seedable labels, or -1 when the
// declaration takes no seed. A seed set holds a value for each label
// [WithValues] leaves undeclared, a count that is right only once
// [checkValues] has passed, so a constructor checks that first.
func checkOptionFits(name string, o *options, histogram bool, seedArity int) error {
	if seedArity >= 0 {
		seedArity -= len(o.values)
	}
	switch {
	case o.bucketsSet && !histogram:
		return declarationError(name, "", "WithBuckets on a metric that is not a histogram instrument", nil)
	case o.seedsSet && seedArity < 0:
		return declarationError(name, "", "WithSeed on a metric that takes no seed", nil)
	case o.seedsSet && seedArity == 0 && len(o.values) > 0:
		return declarationError(name, "", "WithSeed on a metric whose labels all declare their values", nil)
	}
	for _, s := range o.seeds {
		if len(s) != seedArity {
			return declarationError(name, "", fmt.Sprintf("WithSeed gives %d label values, want %d", len(s), seedArity), nil)
		}
	}
	return nil
}

// errNilDeclared is returned for a nil declaration handed to GatherOf.
var errNilDeclared = errors.New("measure: GatherOf called with a nil declaration")
