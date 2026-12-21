package callgate

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sync"
	"time"

	"github.com/cplieger/go/masked"
)

// Set is the gates a process adds and removes while it runs, one per key:
// what owns the budget the gate paces, such as "installation:<id>" or
// "user:<id>". The key names the gate to its observer and log lines, its
// disable records are kept under Service "/" key, and Service stays the
// wire's name. Its zero value is ready.
type Set struct {
	gates  map[string]*Gate
	groups map[string]*group
	mu     sync.Mutex
	closed bool
}

// AddOption sets how Set.Add joins a gate.
type AddOption func(*addOptions)

type addOptions struct {
	group   string
	grouped bool
}

// InGroup puts the gate in the group name, in a key's grammar: the actor
// its members act for, such as "app:<app_id>". The group holds every member
// on a ScopeGroup answer, or when two members draw a secondary limit inside
// one minute.
func InGroup(name string) AddOption {
	return func(o *addOptions) { o.group, o.grouped = name, true }
}

var (
	// ErrRemoved is what a gate_removed refusal of a gate removed from its
	// Set wraps, and Forget's answer on that gate.
	ErrRemoved = errors.New("callgate: the gate was removed")
	// ErrClosed is what a gate_removed refusal of a gate of a closed Set
	// wraps, Forget's answer on that gate, and Add's after Close.
	ErrClosed = errors.New("callgate: the set was closed")
)

// maxKey bounds a Set key: 128 bytes.
const maxKey = 1 << 7

// Add builds key's gate from cfg, validated as New validates it, and adds
// it. key is 1 to 128 bytes of lowercase ASCII letters, digits, "_", ":" and
// "/"; a key already in s is refused. A gate added to a held group is held
// with it.
func (s *Set) Add(key string, cfg Config, opts ...AddOption) (*Gate, error) { //nolint:gocritic // hugeParam: New's Config, read once, and a value keeps the caller's config unshared
	var o addOptions
	for _, opt := range opts {
		opt(&o)
	}
	if !isSetKey(key) {
		return nil, fmt.Errorf("callgate: Set key %q is not 1 to %d bytes of lowercase letters, digits, underscores, colons and slashes", key, maxKey)
	}
	if o.grouped && !isSetKey(o.group) {
		return nil, fmt.Errorf("callgate: group %q is not 1 to %d bytes of lowercase letters, digits, underscores, colons and slashes", o.group, maxKey)
	}
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	switch {
	case s.closed:
		s.mu.Unlock()
		return nil, ErrClosed
	case s.gates[key] != nil:
		s.mu.Unlock()
		return nil, fmt.Errorf("callgate: Set already holds a gate for %q", key)
	}
	var grp *group
	if o.grouped {
		grp = s.group(o.group)
	}
	g := build(&cfg, key, cfg.Service+"/"+key, grp)
	var heldUntil time.Time
	if grp != nil {
		heldUntil = grp.join(g, time.Now())
	}
	if s.gates == nil {
		s.gates = map[string]*Gate{}
	}
	s.gates[key] = g
	s.mu.Unlock()
	g.mu.Lock()
	// The joiner never heard how the running hold began, so it owes a
	// trial at its end whether that end was stated or not.
	g.trial.after = heldUntil
	g.publish(time.Now())
	g.unlock()
	return g, nil
}

// group returns the group name, creating it; s.mu is held. A group outlives
// its gates, so a gate added later meets a hold already running.
func (s *Set) group(name string) *group {
	if s.groups == nil {
		s.groups = map[string]*group{}
	}
	grp := s.groups[name]
	if grp == nil {
		grp = &group{name: name, members: map[*Gate]struct{}{}, seen: map[*Gate]time.Time{}}
		s.groups[name] = grp
	}
	return grp
}

// Get returns key's gate.
func (s *Set) Get(key string) (*Gate, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g, ok := s.gates[key]
	return g, ok
}

// Remove takes key's gate out of s: every call waiting for a slot, its
// spacing or a trial answers a gate_removed refusal wrapping ErrRemoved, as
// does every later call and attempt; its group's hold stays on the rest of
// the group. Its disable records stay, so the key added again still refuses
// them; ForgetRecord deletes them while no gate holds the key. Calls already
// running finish, and a refusal they meet writes no record. Once Remove
// returns, the gate's Observer is never called again; Remove waits for an
// observer call in progress, so an Observer must not call it.
func (s *Set) Remove(key string) {
	s.mu.Lock()
	g := s.gates[key]
	delete(s.gates, key)
	if g != nil && g.group != nil {
		g.group.leave(g)
	}
	s.mu.Unlock()
	if g != nil {
		g.leave(ErrRemoved)
		g.joinObservers()
	}
}

// Forget is Gate.Forget on key's gate, which deletes credential's records
// and clears what the live gate remembers of it. A key s does not hold is an
// error: a removed key, or one not added since a restart, is forgotten with
// ForgetRecord.
func (s *Set) Forget(ctx context.Context, key string, credential masked.Secret) error {
	g, ok := s.Get(key)
	if !ok {
		if err := ctx.Err(); err != nil {
			return err
		}
		return fmt.Errorf("callgate: Set holds no gate for %q; forget its records with ForgetRecord", key)
	}
	return g.Forget(ctx, credential)
}

// Close stops every gate as Remove does, answering ErrClosed. Later Adds
// answer ErrClosed. Close waits for observer calls in progress, so an
// Observer must not call it.
func (s *Set) Close() {
	s.mu.Lock()
	s.closed = true
	gates := s.gates
	s.gates = nil
	for _, g := range gates {
		if g.group != nil {
			g.group.leave(g)
		}
	}
	s.mu.Unlock()
	for _, g := range gates {
		g.leave(ErrClosed)
	}
	for _, g := range gates {
		g.joinObservers()
	}
}

// leave stops g with err: its observer silenced first, so a waiter woken
// below reports nothing, then its waiters, so an observer call waiting on
// the gate returns, and its end timer.
func (g *Gate) leave(err error) {
	g.obsMu.Lock()
	g.silent = true
	g.obsMu.Unlock()
	g.mu.Lock()
	g.stopErr = err
	close(g.stop)
	g.armEnd(0)
	g.pending = nil
	g.mu.Unlock()
}

// joinObservers waits for the observer calls running when g left its Set.
func (g *Gate) joinObservers() {
	g.obsMu.Lock()
	var idle chan struct{}
	if g.observing > 0 {
		idle = make(chan struct{})
		g.obsIdle = idle
	}
	g.obsMu.Unlock()
	if idle != nil {
		<-idle
	}
}

// left is the error a gate out of its Set answers, nil while it is in one.
func (g *Gate) left() error {
	select {
	case <-g.stop:
		return g.stopErr
	default:
		return nil
	}
}

func isSetKey(s string) bool {
	if s == "" || len(s) > maxKey {
		return false
	}
	for i := range len(s) {
		switch b := s[i]; {
		case b >= 'a' && b <= 'z', b >= '0' && b <= '9', b == '_', b == ':', b == '/':
		default:
			return false
		}
	}
	return true
}

const (
	// groupFirst and groupMax bound a group's backoff for a hold with no
	// stated end, doubling per fresh hold; a hold more than groupQuiet after
	// the last one ended starts it over.
	groupFirst = time.Minute
	groupMax   = time.Hour
	groupQuiet = time.Hour
	// corroboration is how close two members' secondary limits must come for
	// the group to hold: GitHub names no owner for a secondary limit, so one
	// member's limit shows nothing about the others.
	corroboration = time.Minute
)

// group is gates that act for one actor. Its lock is taken under a gate's,
// never the other way round. It keeps no trial: each member owes its own
// after a group hold (oweAfterGroup).
type group struct {
	until   time.Time // the group's hold
	lastEnd time.Time // the end of the latest group hold
	members map[*Gate]struct{}
	seen    map[*Gate]time.Time // each member's latest secondary limit
	name    string
	step    int
	mu      sync.Mutex
}

// groupHold is what one group limit tells each member's trial: end is the
// hold's end, or with no stated end the running hold's; set is false for
// no hold at all.
type groupHold struct {
	end         time.Time
	stated, set bool
}

// join adds g and returns the end of the group's running hold, zero when
// none runs.
func (gr *group) join(g *Gate, now time.Time) time.Time {
	gr.mu.Lock()
	defer gr.mu.Unlock()
	gr.members[g] = struct{}{}
	if gr.until.After(now) {
		return gr.until
	}
	return time.Time{}
}

func (gr *group) leave(g *Gate) {
	gr.mu.Lock()
	delete(gr.members, g)
	delete(gr.seen, g)
	gr.mu.Unlock()
}

// corroborate records g's secondary limit and holds the group when another
// member drew one inside the minute, so one gate's burst never holds it.
func (gr *group) corroborate(g *Gate, a Answer, now time.Time) (groupHold, bool) {
	gr.mu.Lock()
	defer gr.mu.Unlock()
	maps.DeleteFunc(gr.seen, func(_ *Gate, at time.Time) bool { return now.Sub(at) >= corroboration })
	other := false
	for m := range gr.seen {
		other = other || m != g
	}
	gr.seen[g] = now
	if !other {
		return groupHold{}, false
	}
	return gr.holdLocked(a, now), true
}

// hold is a ScopeGroup answer on a member gate.
func (gr *group) hold(a Answer, now time.Time) groupHold {
	gr.mu.Lock()
	defer gr.mu.Unlock()
	return gr.holdLocked(a, now)
}

// holdLocked holds the group until the answer's stated end, else on its
// backoff, which steps only on a fresh hold after the last one ended and
// never on a success. One with no stated end meeting a running hold adds no
// hold, and every member owes a trial at that hold's end; gr.mu is held.
func (gr *group) holdLocked(a Answer, now time.Time) groupHold {
	end, stated := statedEnd(a, now)
	if !stated {
		if gr.until.After(now) {
			return groupHold{end: gr.until, set: true}
		}
		if !gr.lastEnd.IsZero() && now.Sub(gr.lastEnd) >= groupQuiet {
			gr.step = 0
		}
		end = now.Add(min(groupFirst<<min(gr.step, 6), groupMax))
		gr.step++
	}
	if end.After(gr.until) {
		gr.until = end
	}
	if end.After(gr.lastEnd) {
		gr.lastEnd = end
	}
	return groupHold{end: end, stated: stated, set: true}
}

// heldUntil is the group's hold end, zero when none runs.
func (gr *group) heldUntil(now time.Time) time.Time {
	gr.mu.Lock()
	defer gr.mu.Unlock()
	if gr.until.After(now) {
		return gr.until
	}
	return time.Time{}
}

// tell marks every member but from with h and republishes it, so each
// one's trial, observer and end timer meet the group's new hold. It runs
// with no gate's lock held, so it takes each member's alone.
func (gr *group) tell(from *Gate, h groupHold) {
	gr.mu.Lock()
	others := make([]*Gate, 0, len(gr.members))
	for m := range gr.members {
		if m != from {
			others = append(others, m)
		}
	}
	gr.mu.Unlock()
	for _, m := range others {
		m.mu.Lock()
		m.oweAfterGroup(h)
		m.publish(time.Now())
		m.unlock()
	}
}
