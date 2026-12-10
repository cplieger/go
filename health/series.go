package health

import (
	"cmp"
	"slices"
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
// one whose code is not in the list is dropped. The result is sorted by code,
// then id, one entry per pair, active if any condition for it is.
func (cs Codes) Series(active []Condition, configured map[string][]string) []Series {
	state := make(map[Series]bool)
	subject := make(map[string]string, len(cs))
	for _, c := range cs {
		subject[c.Name] = c.Subject
		if c.Subject == "" {
			state[Series{Code: c.Name}] = false
			continue
		}
		for _, id := range configured[c.Subject] {
			state[Series{Code: c.Name, ID: id}] = false
		}
	}
	for _, c := range active {
		sub, ok := subject[c.Code]
		if !ok {
			continue
		}
		id := c.ID
		if sub == "" {
			id = ""
		}
		state[Series{Code: c.Code, ID: id}] = true
	}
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
