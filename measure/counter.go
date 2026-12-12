package measure

import (
	"log/slog"
	"math"
	"slices"
	"sync"
	"sync/atomic"
)

// cardinalityWarnThreshold is the per-metric series count at which loadOrStore
// emits its one-time label-cardinality warning. Log-only: no cap or rejection
// is imposed and recording behavior is unchanged; the warning turns silent
// unbounded series growth (e.g. a caller using raw request paths as a label
// value) into an actionable, alertable signal before memory is exhausted.
const cardinalityWarnThreshold = 1000

// warnInertOnce logs the first record dropped on a metric carrying a
// construction error, so a metric never registered still leaves a trace. The
// metric's name and the refusal's operands are declaration text, so the line
// carries the refusal's fixed problem alone.
func warnInertOnce(err error, warned *atomic.Bool) {
	if warned.CompareAndSwap(false, true) {
		slog.Warn("measure: record dropped, metric carries a construction error",
			"problem", declarationProblem(err))
	}
}

// Counter is a monotonically increasing counter.
type Counter struct {
	err        error // construction-time validation error; surfaces at registration
	name       string
	help       string
	meta       declMeta
	val        atomic.Int64
	registered atomic.Bool
	warned     atomic.Bool // one-time inert-record warning emitted
}

// NewCounter creates a named counter whose values are in unit. Per
// Prometheus convention the name should end in `_total` (e.g.
// "http_requests_total"). An invalid declaration is captured into the
// counter rather than panicking: the counter records nothing, Handler never
// emits it, and the error surfaces at registration.
func NewCounter(name, help string, unit Unit, opts ...Option) *Counter {
	help = sanitizeHelp(help)
	o := applyOptions(opts)
	c := &Counter{name: name, help: help}
	c.meta.fill(name, help, KindCounter, unit, nil, &o)
	c.err = firstErr(checkMetricName(name), checkValues(name, KindCounter, nil, &o), checkOptionFits(name, &o, false, -1),
		checkDeclaration(name, KindCounter, unit, nil, &o))
	return c
}

// Declaration returns the counter's metadata.
func (c *Counter) Declaration() Declaration { return c.meta.declaration() }

func (c *Counter) declared() *declMeta {
	if c == nil {
		return nil
	}
	return &c.meta
}

// Inc increments the counter by 1. The counter saturates at math.MaxInt64
// instead of wrapping negative.
func (c *Counter) Inc() { c.Add(1) }

// Add increments the counter by n. Panics if n < 0. The counter saturates at
// math.MaxInt64 instead of wrapping negative. A counter carrying a
// construction error records nothing (one warning on the first drop).
func (c *Counter) Add(n int64) {
	if c.err != nil {
		warnInertOnce(c.err, &c.warned)
		return
	}
	if n < 0 {
		panic("measure: Counter.Add called with negative value")
	}
	addSaturating(&c.val, n)
}

// addSaturating adds n (>= 0) to v, clamping at math.MaxInt64 on overflow.
// Counters are monotonic and start at zero, so a negative result after adding
// a non-negative n can only mean two's-complement wraparound; the value is
// pinned to MaxInt64 so the exposed series never violates the monotonic
// contract. The correction is a plain Store: every competing writer that
// observes the wrap stores the same MaxInt64, and once pinned there the
// counter stays pinned (MaxInt64 + n wraps negative again and is re-pinned).
func addSaturating(v *atomic.Int64, n int64) {
	if v.Add(n) < 0 {
		v.Store(math.MaxInt64)
	}
}

// maxLabels is the per-metric label-name cap. labelKey is a fixed-size array
// so series lookups stay allocation-free and the map key stays comparable;
// the cap is a documented product limit (Prometheus best practice keeps label
// counts far below it).
const maxLabels = 8

// series carries the state every per-label-combination operation needs: the
// lock guarding the series map and the metric name a warning reports. It is
// not generic, and the map's value type arrives on each method: an embedded
// generic instantiation shows in the exported types' godoc as a type no
// caller can name.
type series struct {
	name       string
	mu         sync.RWMutex
	cardWarned bool // the one-time cardinality warning has fired; guarded by mu
}

// labelKey is a fixed-size struct key for labeled metrics.
type labelKey [maxLabels]string

// labelKeyFor validates arity and declared values and packs label values
// into a fixed-size key. It runs before sanitizeLabelKey, so a declared value
// matches only as the caller wrote it: a repaired invalid value must not pass
// as the U+FFFD form a list declares.
func labelKeyFor(labels []string, values [][]string, labelVals []string) labelKey {
	if len(labelVals) != len(labels) {
		panic("measure: label arity mismatch")
	}
	if outsideDeclared(values, labelVals) {
		panic("measure: label value outside the label's declared values")
	}
	var key labelKey
	copy(key[:], labelVals)
	return key
}

// outsideDeclared reports whether a value in labelVals is missing from its
// label's declared list. values is aligned with the labels and may be nil or
// longer than labelVals; a nil entry is an undeclared label.
func outsideDeclared(values [][]string, labelVals []string) bool {
	for i, v := range labelVals {
		if i < len(values) && values[i] != nil && !slices.Contains(values[i], v) {
			return true
		}
	}
	return false
}

// LabeledCounter tracks counts per label combination.
type LabeledCounter struct {
	vals   map[labelKey]*atomic.Int64
	help   string
	err    error // construction-time validation error; surfaces at registration
	labels []string
	meta   declMeta
	series
	registered atomic.Bool
	warned     atomic.Bool // one-time inert-record warning emitted
}

// NewLabeledCounter creates a labeled counter with the given label names,
// its values in unit. As with NewCounter, the name should end in `_total`
// per Prometheus convention. [WithSeed] and [WithValues] create label sets
// at 0. Construction through NewLabeledCounter is mandatory: the zero
// LabeledCounter has a nil series map and panics on the first record. An
// invalid declaration, including more than 8 labels, is captured into the
// counter rather than panicking: the counter records nothing and the error
// surfaces at registration.
func NewLabeledCounter(name, help string, unit Unit, labels []string, opts ...Option) *LabeledCounter {
	help = sanitizeHelp(help)
	o := applyOptions(opts)
	owned, err := checkNameAndLabels(name, labels)
	lc := &LabeledCounter{
		help:   help,
		labels: owned,
		vals:   make(map[labelKey]*atomic.Int64),
	}
	lc.name = name
	lc.meta.fill(name, help, KindCounter, unit, owned, &o)
	lc.err = firstErr(err, checkValues(name, KindCounter, owned, &o), checkOptionFits(name, &o, false, len(owned)),
		checkDeclaration(name, KindCounter, unit, owned, &o))
	if lc.err == nil {
		for set := range seedSets(lc.meta.values, o.seeds, len(owned)) {
			lc.Add(0, set...)
		}
	}
	return lc
}

// Declaration returns the counter's metadata.
func (lc *LabeledCounter) Declaration() Declaration { return lc.meta.declaration() }

func (lc *LabeledCounter) declared() *declMeta {
	if lc == nil {
		return nil
	}
	return &lc.meta
}

// Inc increments the counter for the given label values.
func (lc *LabeledCounter) Inc(labelVals ...string) {
	lc.Add(1, labelVals...)
}

// Add increments the counter for the given label values by n. Panics if n < 0,
// on a label-arity mismatch or on a value outside its label's [WithValues]
// list. Each series saturates at math.MaxInt64 instead of wrapping negative.
// A counter carrying a construction error records nothing, with one warning
// on the first drop (and skips every panic: its label set is not trustworthy
// enough to judge label values against).
func (lc *LabeledCounter) Add(n int64, labelVals ...string) {
	if lc.err != nil {
		warnInertOnce(lc.err, &lc.warned)
		return
	}
	if n < 0 {
		panic("measure: LabeledCounter.Add called with negative value")
	}
	key := labelKeyFor(lc.labels, lc.meta.values, labelVals)
	if v, loaded := lc.loadOrStore(lc.vals, &key,
		func() *atomic.Int64 { a := &atomic.Int64{}; a.Store(n); return a }); loaded {
		addSaturating(v, n)
	}
}

// Reset removes all label combinations from the counter.
func (lc *LabeledCounter) Reset() {
	lc.mu.Lock()
	clear(lc.vals)
	lc.mu.Unlock()
}

// Delete removes a single label combination from the counter.
// It panics if the number of label values does not match the label count or
// a value is outside its label's [WithValues] list.
// Label values are sanitized to valid UTF-8 the same way recording sanitizes
// them, so Delete called with the original raw values removes the series
// recording created. A counter carrying a construction error has no series,
// so Delete is a no-op.
func (lc *LabeledCounter) Delete(labelVals ...string) {
	if lc.err != nil {
		return
	}
	lc.deleteSeries(lc.vals, lc.labels, lc.meta.values, labelVals)
}

// loadOrStore returns the entry for key, creating it with makeV under the
// write lock when absent; loaded reports whether it existed. labels are the
// label names key's values belong to, so a warning can name one. The warnings
// storeNewSeries captures under the lock are logged after the lock is
// released, so slog handler code never runs under the metric lock.
func (s *series) loadOrStore[V any](m map[labelKey]V, key *labelKey, makeV func() V) (v V, loaded bool) {
	s.mu.RLock()
	v, loaded = m[*key]
	s.mu.RUnlock()
	if loaded {
		return v, true
	}
	var w seriesWarnings
	v, loaded, w = s.storeNewSeries(m, key, makeV)
	if w.san {
		slog.Warn("measure: label value contained invalid UTF-8; sanitized with U+FFFD",
			"label_index", w.sanAt)
	}
	if w.card {
		slog.Warn("measure: labeled metric series count crossed threshold; possible label-cardinality explosion",
			"series", cardinalityWarnThreshold)
	}
	return v, loaded
}

// seriesWarnings carries the warning captures storeNewSeries takes under the
// write lock so loadOrStore can emit the corresponding slog warnings after the
// lock is released.
type seriesWarnings struct {
	sanAt int  // index of the first sanitized label value
	san   bool // sanitization created a new series
	card  bool // this insert was the metric's first crossing of cardinalityWarnThreshold
}

// sanitizeLabelKey runs sanitizeUTF8 over each of key's values, rewriting them
// in place. It returns the index of the first value it changed, which a
// warning names by its label, never by its value, and whether any changed.
func sanitizeLabelKey(key *labelKey) (at int, changed bool) {
	for i, v := range key {
		san, ch := sanitizeUTF8(v)
		if !ch {
			continue
		}
		key[i] = san
		if !changed {
			at = i
		}
		changed = true
	}
	return at, changed
}

// storeNewSeries sanitizes key in place and inserts it under the write lock,
// double-checked. A raw invalid-UTF-8 key is never stored, so such records
// always take this slow path onto the sanitized series. The warnings are
// captured under the lock, so exactly one inserter reports each event; the
// cardinality latch keeps the warning one-time per metric across a Delete and
// a re-crossing.
func (s *series) storeNewSeries[V any](m map[labelKey]V, key *labelKey, makeV func() V) (v V, loaded bool, w seriesWarnings) {
	sanAt, sanitized := sanitizeLabelKey(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, loaded = m[*key]; loaded {
		return v, true, seriesWarnings{}
	}
	v = makeV()
	m[*key] = v
	if sanitized {
		w.san = true
		w.sanAt = sanAt
	}
	if len(m) == cardinalityWarnThreshold && !s.cardWarned {
		s.cardWarned = true
		w.card = true
	}
	return v, false, w
}

// deleteSeries removes the series for labelVals from m under the write lock.
// The lookup key is sanitized to valid UTF-8 exactly as recording sanitizes it
// (sanitizeLabelKey), so Delete called with the original raw values removes
// the series recording created. Shared by the three labeled Delete methods.
func (s *series) deleteSeries[V any](m map[labelKey]V, labels []string, values [][]string, labelVals []string) {
	key := labelKeyFor(labels, values, labelVals)
	sanitizeLabelKey(&key)
	s.mu.Lock()
	delete(m, key)
	s.mu.Unlock()
}

// sortLabelKeys sorts label keys lexicographically.
func sortLabelKeys(keys []labelKey) {
	slices.SortFunc(keys, func(a, b labelKey) int { return slices.Compare(a[:], b[:]) })
}

// sortedLabelKeys snapshots the keys of vals under the series read lock and
// returns them sorted lexicographically. Callers hold no lock on entry.
func (s *series) sortedLabelKeys[V any](vals map[labelKey]V) []labelKey {
	s.mu.RLock()
	keys := make([]labelKey, 0, len(vals))
	for k := range vals {
		keys = append(keys, k)
	}
	s.mu.RUnlock()
	sortLabelKeys(keys)
	return keys
}

// buildLabelString builds a sorted, spec-escaped label string from labels and key.
func buildLabelString(labels []string, key *labelKey) string {
	return renderLabels(labelsFor(labels, key))
}
