package health

import (
	"cmp"
	"log/slog"
	"slices"
	"sync"
)

// Series is one sample of an app's <prefix>_condition{code, id} gauge
// family: 1 while Active, 0 otherwise.
type Series struct {
	Code, ID string
	Active   bool
}

// Series turns the derived conditions into the family's series, every code
// seeded. A code with no Subject yields the one series id "", which an
// active condition of that code sets whatever its ID. A code with a
// Subject yields one series for each id in configured[Subject], so a
// configured instance sits at 0 and its series goes when the instance does.
// An active condition is emitted active even when its id is not configured;
// one whose code is not in the list is dropped. An id that is not a ValidID,
// configured or active, is emitted as the id "invalid". Series logs
// health.series.invalid_id at WARN, naming the code and never the id, when a
// code first has such an id, and again only after a call in which it had
// none, so a fault that persists across scrapes warns once. The result is
// sorted by code, then id, one entry per pair, active if any condition for it
// is.
func (cs Codes) Series(active []Condition, configured map[string][]string) []Series {
	state := make(map[Series]bool)
	subject := make(map[string]string, len(cs))
	var ids seriesIDs
	for _, c := range cs {
		subject[c.Name] = c.Subject
		if c.Subject == "" {
			state[Series{Code: c.Name}] = false
			continue
		}
		for _, id := range configured[c.Subject] {
			state[Series{Code: c.Name, ID: ids.of(c.Name, id)}] = false
		}
	}
	for _, c := range active {
		sub, ok := subject[c.Code]
		if !ok {
			continue
		}
		id := ""
		if sub != "" {
			id = ids.of(c.Code, c.ID)
		}
		state[Series{Code: c.Code, ID: id}] = true
	}
	ids.warn(cs)
	out := make([]Series, 0, len(state))
	for s, on := range state {
		s.Active = on
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b Series) int {
		return cmp.Or(cmp.Compare(a.Code, b.Code), cmp.Compare(a.ID, b.ID))
	})
	return out
}

// seriesIDs maps a condition id to its series id, noting each code that had
// an id outside the grammar.
type seriesIDs struct{ invalid []string }

// of is id when it is a ValidID, and invalidID otherwise.
func (s *seriesIDs) of(code, id string) string {
	if ValidID(id) {
		return id
	}
	if !slices.Contains(s.invalid, code) {
		s.invalid = append(s.invalid, code)
	}
	return invalidID
}

// warnedInvalid holds each code Series has warned about whose last call
// still had an invalid id. It is process-wide because Codes is a plain list
// with no state of its own, rebuilt on every scrape.
var warnedInvalid = struct {
	codes map[string]bool
	sync.Mutex
}{codes: make(map[string]bool)}

// warn logs eventInvalidID for each code of cs that has an invalid id now and
// had none at its last call, naming the code and never the id, and forgets
// each code of cs that has none now.
func (s *seriesIDs) warn(cs Codes) {
	warnedInvalid.Lock()
	defer warnedInvalid.Unlock()
	for _, c := range cs {
		if !slices.Contains(s.invalid, c.Name) {
			delete(warnedInvalid.codes, c.Name)
			continue
		}
		if !warnedInvalid.codes[c.Name] {
			warnedInvalid.codes[c.Name] = true
			slog.Warn(eventInvalidID, "code", c.Name)
		}
	}
}
