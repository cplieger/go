package health

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"sync"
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
// more. A ConditionLog is safe for concurrent use; the zero one is not usable.
type ConditionLog struct {
	logger   *slog.Logger
	detail   func(code string) string
	codes    map[string]Code
	standing map[conditionKey]standing
	repeat   time.Duration
	mu       sync.Mutex
}

// ConditionLogOptions configures NewConditionLog.
type ConditionLogOptions struct {
	// Logger receives the lines; nil means slog.Default at the time of each
	// line.
	Logger *slog.Logger
	// Detail answers the sentence for a person that stands in the lines of a
	// code: what it means for them, or what helps. "" leaves it out of the
	// line, and healthtest.CheckDetail finds each code that has none. Nil is
	// no sentence at all.
	Detail func(code string) string
	// Repeat is how often a condition that stands is written again, for an app
	// whose alert rules read its log: such a rule sees a condition only while
	// a line of it lies inside the rule's range. Zero is never; a negative
	// Repeat is refused.
	Repeat time.Duration
}

// conditionKey tells one condition from another.
type conditionKey struct{ code, id string }

// standing is a condition as Record saw it last, and when it was written last.
type standing struct {
	since, written time.Time
	facts          Facts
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
		codes: make(map[string]Code, len(codes)), standing: map[conditionKey]standing{},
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
// stays as it was, without a line: that nobody could ask does not say that it is
// over.
//
// A condition whose code is not in the list is left out, as Series does, and an
// id that is not a ValidID is written as "INVALID". A condition with a zero
// Since began at the first call that had it.
func (l *ConditionLog) Record(active []Condition, unknown ...string) {
	for _, line := range l.compare(active, unknown) {
		l.write(&line)
	}
}

// compare takes active as what stands now, and answers the lines that this
// gives, by code and id.
func (l *ConditionLog) compare(active []Condition, unknown []string) []conditionLine {
	l.mu.Lock()
	defer l.mu.Unlock()
	at, seen := now(), make(map[conditionKey]bool, len(active))
	var lines []conditionLine
	for i := range active {
		key := conditionKey{active[i].Code, active[i].ID}
		if key.id != "" && !ValidID(key.id) {
			key.id = invalidID
		}
		if _, listed := l.codes[key.code]; !listed || seen[key] {
			continue
		}
		seen[key] = true
		if line, says := l.take(key, &active[i], at); says {
			lines = append(lines, line)
		}
	}
	for key, was := range l.standing {
		if !seen[key] && !slices.Contains(unknown, key.code) {
			delete(l.standing, key)
			lines = append(lines, conditionLine{conditionKey: key, facts: was.facts, stood: at.Sub(was.since), step: stepEnded})
		}
	}
	slices.SortFunc(lines, func(a, b conditionLine) int {
		return cmp.Or(cmp.Compare(a.code, b.code), cmp.Compare(a.id, b.id))
	})
	return lines
}

// take keeps c, which stands at at, and answers its line where it has one. mu is
// held.
func (l *ConditionLog) take(key conditionKey, c *Condition, at time.Time) (line conditionLine, says bool) {
	was, stood := l.standing[key]
	is := standing{since: c.Since, written: at, facts: maps.Clone(c.Facts)}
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
	case l.repeat > 0 && at.Sub(was.written) >= l.repeat:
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
	stays := func(f Facts) Facts {
		f = maps.Clone(f)
		for i := range c.Facts {
			if c.Facts[i].Reading {
				delete(f, c.Facts[i].Name)
			}
		}
		return f
	}
	return maps.EqualFunc(stays(a), stays(b), func(x, y json.RawMessage) bool { return bytes.Equal(x, y) })
}

// write writes one line, with no lock held.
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
		logger.LogAttrs(ctx, slog.LevelInfo, eventConditionStands, attrs...)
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
