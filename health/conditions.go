package health

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"
)

// Level is how bad a condition is. Every instance of a code stands at the
// code's one Level.
type Level string

// The two levels a condition can stand at.
const (
	LevelProblem Level = "problem"
	LevelWarning Level = "warning"
)

// Values returns the two levels in declaration order, the members a wire
// document lists for a Level. Each call returns a fresh slice.
func (Level) Values() []string {
	return []string{string(LevelProblem), string(LevelWarning)}
}

// Condition is one problem or warning an app serves in its status, in the
// shared wire shape. The app derives its conditions at read time from one
// function and stores none; Codes.Check holds each one to its code in the
// app's tests. It carries no words and no link: the client words a code.
//
//nolint:govet // fieldalignment: the declaration order is the wire's member order.
type Condition struct {
	// Code is the kind, a name from the app's Codes.
	Code string `json:"code"`
	// ID is the instance, "" for a code with no Subject. It becomes a metric
	// label value, so it is an opaque id or a reason code, never user text.
	ID string `json:"id"`
	// Level is the code's Level.
	Level Level `json:"level"`
	// Since is when the condition began, in UTC with whole seconds.
	Since time.Time `json:"since"`
	// Seen is the last earlier observation, in UTC with whole seconds; it
	// stays zero unless the code sets Code.Seen.
	Seen time.Time `json:"seen,omitzero"`
	// Facts are the condition's typed facts, as its code's FactSpecs declare.
	Facts Facts `json:"facts,omitempty"`
}

// FactKind is the kind of value a fact holds.
type FactKind string

// The three fact kinds. A number's name ends in its unit (_bytes, _ms,
// _count, _ratio), an instant's in _at, and a text fact's in neither.
const (
	FactNumber  FactKind = "number"
	FactText    FactKind = "text"
	FactInstant FactKind = "instant"
)

// Values returns the three fact kinds in declaration order, the members a
// wire document lists for a FactKind. Each call returns a fresh slice.
func (FactKind) Values() []string {
	return []string{string(FactNumber), string(FactText), string(FactInstant)}
}

// Text is the value of a text fact.
type Text string

// Facts maps a fact's name to its raw JSON value. Write it only through the
// setters, which allocate the map on first use, and read it through the
// getters, which answer false for an absent fact or a value of another kind.
type Facts map[string]json.RawMessage

// SetNumber sets the number fact name to v. JSON cannot carry NaN or an
// infinity, so for those it deletes the fact instead, and no earlier value
// survives the refused one.
func (f *Facts) SetNumber(name string, v float64) {
	raw, err := json.Marshal(v)
	if err != nil {
		delete(*f, name)
		return
	}
	f.set(name, raw)
}

// SetText sets the text fact name to v.
func (f *Facts) SetText(name string, v Text) {
	f.set(name, quote(string(v)))
}

// SetInstant sets the instant fact name to t, written as RFC 3339 in UTC with
// whole seconds.
func (f *Facts) SetInstant(name string, t time.Time) {
	f.set(name, quote(t.UTC().Truncate(time.Second).Format(time.RFC3339)))
}

func (f *Facts) set(name string, raw json.RawMessage) {
	if *f == nil {
		*f = Facts{}
	}
	(*f)[name] = raw
}

// Number reports the number fact name.
func (f Facts) Number(name string) (float64, bool) {
	return number(f[name])
}

// Text reports the text fact name.
func (f Facts) Text(name string) (string, bool) {
	return text(f[name])
}

// Instant reports the instant fact name: an RFC 3339 string in UTC.
func (f Facts) Instant(name string) (time.Time, bool) {
	return instant(f[name])
}

// quote returns s as a JSON string. Marshalling a string cannot fail.
func quote(s string) json.RawMessage {
	raw, _ := json.Marshal(s)
	return raw
}

func number(raw json.RawMessage) (float64, bool) {
	if len(raw) == 0 || (raw[0] != '-' && (raw[0] < '0' || raw[0] > '9')) {
		return 0, false
	}
	var v float64
	if json.Unmarshal(raw, &v) != nil {
		return 0, false
	}
	return v, true
}

func text(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 || raw[0] != '"' {
		return "", false
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

func instant(raw json.RawMessage) (time.Time, bool) {
	s, ok := text(raw)
	if !ok {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil || t.Location() != time.UTC {
		return time.Time{}, false
	}
	return t, true
}

// FactSpec declares one fact a code's instances carry.
//
//nolint:govet // fieldalignment: the declaration order is the wire's member order.
type FactSpec struct {
	// Name is snake case with its kind's unit suffix.
	Name string   `json:"name"`
	Kind FactKind `json:"kind"`
	// Values is a text fact's closed set, when it has one.
	Values []string `json:"values,omitempty"`
	// Optional lets the fact be absent, for a value that does not exist yet.
	Optional bool `json:"optional,omitempty"`
	// Reading marks a value that moves while the condition stands, so a
	// change in it is not a new state of the condition.
	Reading bool `json:"reading,omitempty"`
	// Meaning is one sentence for the API reference.
	Meaning string `json:"meaning"`
}

// Code declares one kind of condition. An app's API serves its Codes as they
// are, so a client built before a code existed still learns its level,
// urgency and facts.
//
//nolint:govet // fieldalignment: the declaration order is the wire's member order.
type Code struct {
	// Name is snake case and stable; a new name is a release-note line.
	Name string `json:"name"`
	// Subject is what an instance is ("connection", "owner"), the key
	// Series reads in its configured map; "" for a code with no instance.
	Subject string `json:"subject,omitempty"`
	Level   Level  `json:"level"`
	// Urgent puts the code on every screen.
	Urgent bool `json:"urgent"`
	// Seen lets an instance carry Condition.Seen.
	Seen bool `json:"seen"`
	// Facts are the facts an instance carries, in order.
	Facts []FactSpec `json:"facts"`
	// Meaning is one sentence for the API reference, not for the UI.
	Meaning string `json:"meaning"`
}

// Codes is an app's closed list of condition codes, the one list its derive
// tests, its metric series, its API's code row and its client's enum read.
type Codes []Code

// Names returns the code names in list order, a repeated name once. An app
// with a generated client returns it from its code type's Values method.
func (cs Codes) Names() []string {
	names := make([]string, 0, len(cs))
	for _, c := range cs {
		if !slices.Contains(names, c.Name) {
			names = append(names, c.Name)
		}
	}
	return names
}

// unitSuffixes are the closed set of unit suffixes, by the kind they mark.
var unitSuffixes = map[string]FactKind{
	"_bytes": FactNumber,
	"_ms":    FactNumber,
	"_count": FactNumber,
	"_ratio": FactNumber,
	"_at":    FactInstant,
}

// Validate checks the list itself: snake-case names, unique except a repeat
// equal in every field to the earlier code, a known Level and a Meaning on
// every code, and on every fact a snake-case name unique in its code, a known
// Kind, that kind's unit suffix, a Meaning, and Values only on a text fact.
// It returns every problem joined, each naming the code's position and name.
func (cs Codes) Validate() error {
	var errs []error
	first := make(map[string]int, len(cs))
	for i, c := range cs {
		at := fmt.Sprintf("health: codes[%d] %q", i, c.Name)
		if !snakeCase(c.Name) {
			errs = append(errs, fmt.Errorf("%s: name is not snake case", at))
		}
		if j, ok := first[c.Name]; !ok {
			first[c.Name] = i
		} else if !reflect.DeepEqual(cs[j], c) {
			errs = append(errs, fmt.Errorf("%s: name repeats an earlier code, codes[%d], with different fields", at, j))
		}
		if c.Level != LevelProblem && c.Level != LevelWarning {
			errs = append(errs, fmt.Errorf("%s: level is neither problem nor warning", at))
		}
		if c.Meaning == "" {
			errs = append(errs, fmt.Errorf("%s: meaning is empty", at))
		}
		errs = append(errs, validateFacts(at, c.Facts)...)
	}
	return errors.Join(errs...)
}

func validateFacts(at string, specs []FactSpec) []error {
	var errs []error
	seen := make(map[string]bool, len(specs))
	for j, s := range specs {
		fat := fmt.Sprintf("%s: facts[%d] %q", at, j, s.Name)
		if !snakeCase(s.Name) {
			errs = append(errs, fmt.Errorf("%s: name is not snake case", fat))
		}
		if seen[s.Name] {
			errs = append(errs, fmt.Errorf("%s: name repeats an earlier fact", fat))
		}
		seen[s.Name] = true
		switch s.Kind {
		case FactNumber, FactText, FactInstant:
			if unitKind(s.Name) != s.Kind {
				errs = append(errs, fmt.Errorf("%s: name's unit suffix does not match kind %s", fat, s.Kind))
			}
		default:
			errs = append(errs, fmt.Errorf("%s: kind is not number, text or instant", fat))
		}
		if len(s.Values) > 0 && s.Kind != FactText {
			errs = append(errs, fmt.Errorf("%s: values set on a fact that is not text", fat))
		}
		if s.Meaning == "" {
			errs = append(errs, fmt.Errorf("%s: meaning is empty", fat))
		}
	}
	return errs
}

// unitKind is the kind a fact name's unit suffix marks: FactText for a name
// with none.
func unitKind(name string) FactKind {
	for suffix, kind := range unitSuffixes {
		if strings.HasSuffix(name, suffix) {
			return kind
		}
	}
	return FactText
}

// snakeCase reports whether s matches ^[a-z][a-z0-9]*(_[a-z0-9]+)*$.
func snakeCase(s string) bool {
	if s == "" || s[0] < 'a' || s[0] > 'z' || s[len(s)-1] == '_' || strings.Contains(s, "__") {
		return false
	}
	for _, r := range s {
		if r != '_' && (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

// Check holds one derived condition to its code: the code is listed, ID is
// set exactly when the code has a Subject (for data_reach_wide, 1 to 128
// bytes of [a-z0-9._:-]), Level is the code's, Since is set and Seen zero
// unless Code.Seen, both UTC whole seconds, and the facts are exactly the
// declared ones (an Optional one may be absent), each of its kind and inside
// its Values. It returns every problem joined, naming the code and the fact,
// never an ID or a value. An app's derive tests run each condition through it.
func (cs Codes) Check(c Condition) error { //nolint:gocritic // hugeParam: a value lets a test check a condition literal inline
	i := slices.IndexFunc(cs, func(code Code) bool { return code.Name == c.Code })
	if i < 0 {
		return fmt.Errorf("health: condition %q: code is not in the list", c.Code)
	}
	code := cs[i]
	at := fmt.Sprintf("health: condition %q", c.Code)
	var errs []error
	switch {
	case (code.Subject == "") != (c.ID == ""):
		errs = append(errs, fmt.Errorf("%s: id must be set exactly when the code has a subject", at))
	case c.Code == dataReachWide && !reachID(c.ID):
		errs = append(errs, fmt.Errorf("%s: id is not 1 to %d bytes of a-z, 0-9, '.', '_', ':' or '-'", at, maxReachID))
	}
	if c.Level != code.Level {
		errs = append(errs, fmt.Errorf("%s: level is not the code's level %s", at, code.Level))
	}
	if c.Since.IsZero() {
		errs = append(errs, fmt.Errorf("%s: since is zero", at))
	} else if !wireInstant(c.Since) {
		errs = append(errs, fmt.Errorf("%s: since is not UTC with whole seconds", at))
	}
	switch {
	case c.Seen.IsZero():
	case !code.Seen:
		errs = append(errs, fmt.Errorf("%s: seen is set on a code that keeps none", at))
	case !wireInstant(c.Seen):
		errs = append(errs, fmt.Errorf("%s: seen is not UTC with whole seconds", at))
	}
	return errors.Join(append(errs, checkFacts(at, code.Facts, c.Facts)...)...)
}

func wireInstant(t time.Time) bool {
	return t.Location() == time.UTC && t.Nanosecond() == 0
}

func checkFacts(at string, specs []FactSpec, facts Facts) []error {
	var errs []error
	for i := range specs {
		s := &specs[i]
		raw, ok := facts[s.Name]
		if !ok {
			if !s.Optional {
				errs = append(errs, fmt.Errorf("%s: fact %q is missing", at, s.Name))
			}
			continue
		}
		if !ofKind(raw, s) {
			errs = append(errs, fmt.Errorf("%s: fact %q is not a valid %s", at, s.Name, s.Kind))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(facts)) {
		if !slices.ContainsFunc(specs, func(s FactSpec) bool { return s.Name == name }) {
			errs = append(errs, fmt.Errorf("%s: fact %q is not declared", at, name))
		}
	}
	return errs
}

// ofKind reports whether raw holds a value of s's kind, inside s.Values when
// s is a text fact that has them.
func ofKind(raw json.RawMessage, s *FactSpec) bool {
	switch s.Kind {
	case FactNumber:
		_, ok := number(raw)
		return ok
	case FactInstant:
		_, ok := instant(raw)
		return ok
	case FactText:
		v, ok := text(raw)
		return ok && (len(s.Values) == 0 || slices.Contains(s.Values, v))
	}
	return false
}
