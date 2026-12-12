package scheduler

import (
	"maps"
	"slices"
)

// Kind answers a copy of the spec the executor was configured with for k,
// and false for a kind it was not.
func (e *Executor[P]) Kind(k Kind) (KindSpec[P], bool) {
	spec, ok := e.kinds[k]
	if !ok {
		return KindSpec[P]{}, false
	}
	s := *spec
	s.Phases = slices.Clone(s.Phases)
	return s, true
}

// Kinds answers every kind the executor was configured with, sorted, in a
// slice the caller owns, nil for none.
func (e *Executor[P]) Kinds() []Kind {
	return slices.Sorted(maps.Keys(e.kinds))
}

// Records answers the Records the executor was configured with, nil for
// none.
func (e *Executor[P]) Records() Records {
	return e.records
}
