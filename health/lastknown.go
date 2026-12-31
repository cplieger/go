package health

import (
	"maps"
	"slices"
	"sync"
)

// LastKnown keeps the conditions that nobody can judge now, so a problem does
// not look solved because the store that knows about it went away. Put it into
// the one function that derives an app's conditions: the status page, the
// metric family and the log then say the same. It keeps them in memory, so
// after a restart it knows nothing. The zero LastKnown is ready for use, also
// by several goroutines at once.
type LastKnown struct {
	last []Condition
	mu   sync.Mutex
}

// Fill answers active, everything that is wrong now, and behind it each
// condition of the call before that active does not have and whose code is in
// unknown, the codes that could not be asked this time. Such a condition stays,
// with the facts it had, until active has it again or a call no longer names its
// code. A code stands for all its instances, those of another source too.
//
// Of two calls at the same time the one that ends last is kept.
func (k *LastKnown) Fill(active []Condition, unknown ...string) []Condition {
	k.mu.Lock()
	defer k.mu.Unlock()
	all := slices.Clone(active)
	for i := range k.last {
		was := &k.last[i]
		if slices.Contains(unknown, was.Code) && !slices.ContainsFunc(active, was.sameInstance) {
			all = append(all, *was)
		}
	}
	k.last = slices.Clone(all)
	for i := range k.last {
		k.last[i].Facts = maps.Clone(k.last[i].Facts)
	}
	return all
}

// sameInstance reports that d is about the same thing as c.
func (c *Condition) sameInstance(d Condition) bool { return c.Code == d.Code && c.ID == d.ID }
