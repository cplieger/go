package health

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"sync/atomic"
	"time"

	"github.com/cplieger/go/core/textsafe"
)

// The events a ConditionLog writes, part of the module's API: an alert may key
// on them, so a rename waits for a major release.
const (
	eventConditionBegan   = "condition.state.began"
	eventConditionChanged = "condition.state.changed"
	eventConditionStands  = "condition.state.stands"
	eventConditionEnded   = "condition.state.ended"
)

// ConditionLog writes an app's conditions into its log: a line when one
// begins, when it changes and when it ends. docs/conditions.md, "The log",
// has the lines and the alert rule that reads them. It keeps what it has
// written in memory, so after a restart each condition that stands begins once
// more. It belongs to the one loop that derives the conditions: two calls of
// Record must not overlap, or a begin could reach the log after its end. The
// zero ConditionLog is not usable.
type ConditionLog struct {
	logger   *slog.Logger
	detail   func(code string) string
	codes    map[string]Code
	standing map[conditionKey]standing
	red      atomic.Pointer[map[string]bool] // the codes that Checks fails
	names    []string
	repeat   time.Duration
}

// ConditionLogOptions configures NewConditionLog.
type ConditionLogOptions struct {
	// Logger receives the lines; nil means slog.Default at the time of each
	// line.
	Logger *slog.Logger
	// Detail answers the sentence for a person that stands in the lines of a
	// code: what it means for them, or what helps. "" leaves it out of the
	// line, and healthtest.CheckDetail finds each code that has none. Nil is
	// no sentence at all. Checks gives it to whoever asks /healthz, so it holds
	// no path, host or name of this installation.
	Detail func(code string) string
	// Repeat is how often a condition that stands is written again, for an app
	// whose alert rules read its log: such a rule sees a condition only while
	// a line of it lies inside the rule's range. The repeat has the level of the
	// line it repeats, so that it arrives wherever that one did. Zero is never; a
	// negative Repeat is refused.
	Repeat time.Duration
}

// conditionKey tells one condition from another.
type conditionKey struct{ code, id string }

// standing is a condition as Record saw it last, and when it was written last.
type standing struct {
	since, written time.Time
	facts          Facts
	unhealthy      bool
}

// conditionStep is what a line says of its condition.
type conditionStep int

const (
	stepBegan conditionStep = iota
	stepChanged
	stepStands
	stepEnded
)

// conditionLine is one line that Record has to write.
type conditionLine struct {
	conditionKey
	facts Facts
	stood time.Duration
	step  conditionStep
}

// NewConditionLog returns the log of the conditions of codes, the app's list.
func NewConditionLog(codes Codes, o ConditionLogOptions) (*ConditionLog, error) {
	if o.Repeat < 0 {
		return nil, errors.New("health: NewConditionLog with a negative Repeat")
	}
	l := &ConditionLog{
		logger: o.Logger, detail: o.Detail, repeat: o.Repeat,
		codes: make(map[string]Code, len(codes)), standing: map[conditionKey]standing{}, names: codes.Names(),
	}
	for _, c := range codes {
		l.codes[c.Name] = c
	}
	return l, nil
}

// Record compares active, everything that is wrong now, with the call before,
// and writes what is new. Call it each time the app derives its conditions.
//
// unknown names the codes that could not be asked this time, such as those of a
// store that cannot be read. A condition of such a code that is not in active
// stays as it was: that nobody could ask does not say that it is over. Its only
// line is the repeat, or an alert rule over the log would end during a long
// outage.
//
// Codes and ids are taken as Series takes them: a condition whose code is not in
// the list is left out, one of a code with no Subject has the id "", and an id
// that is not a ValidID is written as "INVALID". A condition with a zero Since
// began at the first call that had it.
func (l *ConditionLog) Record(active []Condition, unknown ...string) {
	lines := l.compare(active, unknown)
	red := map[string]bool{}
	for i := range active { // also the second of two alike, of which compare keeps the first
		red[active[i].Code] = red[active[i].Code] || active[i].Unhealthy
	}
	for key, is := range l.standing {
		red[key.code] = red[key.code] || is.unhealthy
	}
	l.red.Store(&red)
	for _, line := range lines {
		l.write(&line)
	}
}

// Checks are the checks of /healthz on the conditions, one for each code of the list, with the
// name of the code as its name. The reason is the name too, with the sentence of
// ConditionLogOptions.Detail behind a colon. A check fails while a condition of its code stands that is
// Unhealthy, as the last Record saw it. So it asks no store, and before the first Record all of
// them pass. The conditions KeyFileMissing, KeyFileForeign, KeyFileOlder and KeyFileUnusable are
// Unhealthy by themselves. Any goroutine may ask; each check reads for itself, so an answer given
// during a Record can mix two looks.
func (l *ConditionLog) Checks() []Check {
	checks := make([]Check, len(l.names))
	for i, name := range l.names {
		reason := name
		if l.detail != nil {
			if s := l.detail(name); s != "" {
				reason += ": " + s
			}
		}
		checks[i] = Check{Name: name, Reason: reason, Signal: SignalFunc(func() bool {
			red := l.red.Load()
			return red == nil || !(*red)[name]
		})}
	}
	return checks
}

// compare takes active as what stands now, and answers the lines that this
// gives, by code and id.
func (l *ConditionLog) compare(active []Condition, unknown []string) []conditionLine {
	at, seen := now(), make(map[conditionKey]bool, len(active))
	var lines []conditionLine
	for i := range active {
		code, listed := l.codes[active[i].Code]
		key := conditionKey{code: code.Name}
		if code.Subject != "" {
			if key.id = active[i].ID; !ValidID(key.id) {
				key.id = invalidID
			}
		}
		if !listed || seen[key] {
			continue
		}
		seen[key] = true
		if line, says := l.take(key, &active[i], at); says {
			lines = append(lines, line)
		}
	}
	for key, was := range l.standing {
		line := conditionLine{conditionKey: key, facts: was.facts, stood: at.Sub(was.since), step: stepEnded}
		switch {
		case seen[key]:
			continue
		case !slices.Contains(unknown, key.code):
			delete(l.standing, key)
		case l.due(&was, at):
			line.step, was.written = stepStands, at
			l.standing[key] = was
		default:
			continue
		}
		lines = append(lines, line)
	}
	slices.SortFunc(lines, func(a, b conditionLine) int {
		return cmp.Or(cmp.Compare(a.code, b.code), cmp.Compare(a.id, b.id))
	})
	return lines
}

// due reports that a condition that stands is to be written again at at.
func (l *ConditionLog) due(was *standing, at time.Time) bool {
	return l.repeat > 0 && at.Sub(was.written) >= l.repeat
}

// take keeps c, which stands at at, and answers its line where it has one.
func (l *ConditionLog) take(key conditionKey, c *Condition, at time.Time) (line conditionLine, says bool) {
	was, stood := l.standing[key]
	is := standing{since: c.Since, written: at, facts: maps.Clone(c.Facts), unhealthy: c.Unhealthy || l.codes[key.code].unhealthy}
	if is.since.IsZero() {
		if is.since = at; stood {
			is.since = was.since
		}
	}
	code := l.codes[key.code]
	line = conditionLine{conditionKey: key, facts: is.facts, stood: at.Sub(is.since)}
	switch says = true; {
	case !stood:
		line.step = stepBegan
	case !code.sameState(is.facts, was.facts):
		line.step = stepChanged
	case l.due(&was, at):
		line.step = stepStands
	default:
		is.written, says = was.written, false
	}
	l.standing[key] = is
	return line, says
}

// sameState reports that the facts of a condition say the same in a and b. A
// Reading moves by itself, so a change in one says nothing new.
func (c *Code) sameState(a, b Facts) bool {
	return !slices.ContainsFunc(c.Facts, func(s FactSpec) bool { return !s.Reading && !bytes.Equal(a[s.Name], b[s.Name]) })
}

// write writes one line.
func (l *ConditionLog) write(line *conditionLine) {
	logger, bad, stands := l.logger, l.codes[line.code].Level, 1
	if logger == nil {
		logger = slog.Default()
	}
	if line.step == stepEnded {
		stands = 0
	}
	attrs := []slog.Attr{
		slog.String("code", line.code), slog.String("id", line.id), slog.String("condition_level", string(bad)),
		slog.Int("standing", stands), slog.Int64("stood_seconds", int64(max(line.stood, 0)/time.Second)),
	}
	if l.detail != nil {
		if s := l.detail(line.code); s != "" {
			attrs = append(attrs, slog.String("detail", s))
		}
	}
	if facts := factAttrs(line.facts); len(facts) > 0 {
		attrs = append(attrs, slog.GroupAttrs("facts", facts...))
	}
	level := slog.LevelWarn
	if bad == LevelProblem {
		level = slog.LevelError
	}
	ctx := context.Background()
	switch line.step {
	case stepBegan:
		logger.LogAttrs(ctx, level, eventConditionBegan, attrs...)
	case stepChanged:
		logger.LogAttrs(ctx, level, eventConditionChanged, attrs...)
	case stepStands:
		logger.LogAttrs(ctx, level, eventConditionStands, attrs...)
	case stepEnded:
		logger.LogAttrs(ctx, slog.LevelInfo, eventConditionEnded, attrs...)
	}
}

// factAttrs are the facts by name. A text can come from outside the app, so it
// is written as such.
func factAttrs(f Facts) []slog.Attr {
	attrs := make([]slog.Attr, 0, len(f))
	for _, name := range slices.Sorted(maps.Keys(f)) {
		if v, ok := f.Number(name); ok {
			attrs = append(attrs, slog.Float64(name, v))
		} else if s, ok := f.Text(name); ok {
			attrs = append(attrs, slog.Any(name, textsafe.NewUntrusted(s)))
		}
	}
	return attrs
}
