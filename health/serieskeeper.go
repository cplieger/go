package health

import (
	"slices"
	"sync"
)

// SeriesKeeper turns an app's conditions into the series of its condition
// family as [Codes.Series] does, and keeps the last value of what nobody can
// judge now, so an alert that fires over a condition does not end because the
// store that knows about it went away. It is safe for concurrent use. The zero
// SeriesKeeper has no codes and gives no series.
type SeriesKeeper struct {
	codes Codes
	last  []Series
	mu    sync.Mutex
}

// NewSeriesKeeper returns the keeper for codes, the app's list. Make one per
// registry, and give it every read: what it keeps is its last answer.
func NewSeriesKeeper(codes Codes) *SeriesKeeper { return &SeriesKeeper{codes: codes} }

// Series answers what [Codes.Series] does for active and configured, but for the
// codes that unknown names, those that could not be asked this time. Every
// series such a code had in the answer before is there again with its value,
// also when configured no longer has its id. It is active at once when active
// has the condition. A series that no answer had yet is as Codes.Series gives
// it: after a restart 0, and none at all for an id that is not in configured.
// Of two calls at the same time the one that ends last is kept.
func (k *SeriesKeeper) Series(active []Condition, configured map[string][]string, unknown ...string) []Series {
	now := k.codes.Series(active, configured) // it logs, so not under the lock
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, was := range k.last {
		if !slices.Contains(unknown, was.Code) {
			continue
		}
		at, found := slices.BinarySearchFunc(now, was, compareSeries)
		if !found {
			now = slices.Insert(now, at, was)
			continue
		}
		now[at].Active = now[at].Active || was.Active
	}
	k.last = slices.Clone(now)
	return now
}
