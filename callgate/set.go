package callgate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"sync"
	"time"
)

// Set is the gates a process adds and removes while it runs, one per key:
// what owns the budget the gate paces, such as "installation:<id>" or
// "user:<id>". The key is the gate's name: its disable record and its
// observer's calls carry it, while Service stays the wire's name. Its zero
// value is ready.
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
	// ErrRemoved answers a call on a gate removed from its Set, and every
	// call that was waiting for a slot or its spacing when it was removed.
	ErrRemoved = errors.New("callgate: the gate was removed")
	// ErrClosed answers a call on a gate of a closed Set, the calls that
	// were waiting when it closed, and Add after Close.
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
	g := build(&cfg, key, grp)
	if grp != nil {
		grp.join(g)
	}
	if s.gates == nil {
		s.gates = map[string]*Gate{}
	}
	s.gates[key] = g
	s.mu.Unlock()
	g.mu.Lock()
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

// Remove takes key's gate out of s: every call waiting for a slot or its
// spacing answers ErrRemoved, every later call does too, its group's hold
// stays on the rest of the group, and its disable record is deleted under
// ctx. Calls already running finish, and a refusal they meet writes no
// record. Once Remove returns, the gate's Observer is never called again,
// so the app may delete the gate's series; Remove waits for an observer call
// in progress, so an Observer must not call it. An unknown key is nil. A
// record that cannot be deleted is the error, with the gate removed.
func (s *Set) Remove(ctx context.Context, key string) error {
	s.mu.Lock()
	g := s.gates[key]
	delete(s.gates, key)
	if g != nil && g.group != nil {
		g.group.leave(g)
	}
	s.mu.Unlock()
	if g == nil {
		return nil
	}
	return g.leave(ctx, ErrRemoved, true)
}

// Close stops every gate as Remove does, answering ErrClosed, but keeps
// every disable record, since a refused credential stays refused across a
// restart. Later Adds answer ErrClosed. Close waits for observer calls in
// progress, so an Observer must not call it.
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
		_ = g.leave(context.Background(), ErrClosed, false)
	}
}

// leave stops g with err: its observer silenced first, so a waiter woken
// below reports nothing, then its waiters and its end timer. With
// deleteRecord it deletes g's disable record.
func (g *Gate) leave(ctx context.Context, err error, deleteRecord bool) error {
	g.obs.Lock()
	g.silent = true
	g.obs.Unlock()
	g.mu.Lock()
	g.stopErr = err
	close(g.stop)
	g.armEnd(0)
	g.pending = nil
	st, name := g.cfg.Disables, g.name
	g.mu.Unlock()
	if !deleteRecord {
		return nil
	}
	// Under the records lock, so a save in flight lands before the delete.
	if err := g.lockRecords(ctx); err != nil {
		return fmt.Errorf("callgate: the removed gate's disable record could not be deleted: %w", err)
	}
	defer g.unlockRecords()
	if derr := st.DeleteDisable(ctx, name); derr != nil {
		return fmt.Errorf("callgate: the removed gate's disable record could not be deleted: %w", derr)
	}
	g.mu.Lock()
	g.setDisabled(nil, "")
	g.mu.Unlock()
	return nil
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
// never the other way round.
type group struct {
	until   time.Time // the group's hold
	lastEnd time.Time // the end of the latest group hold
	members map[*Gate]struct{}
	seen    map[*Gate]time.Time // each member's latest secondary limit
	trial   trial
	name    string
	step    int
	mu      sync.Mutex
}

func (gr *group) join(g *Gate) {
	gr.mu.Lock()
	gr.members[g] = struct{}{}
	gr.mu.Unlock()
}

func (gr *group) leave(g *Gate) {
	gr.mu.Lock()
	delete(gr.members, g)
	delete(gr.seen, g)
	gr.mu.Unlock()
}

// corroborate records g's secondary limit and holds the group when another
// member drew one inside the minute, so one gate's burst never holds it.
func (gr *group) corroborate(g *Gate, a Answer, now time.Time, logger *slog.Logger) bool {
	gr.mu.Lock()
	defer gr.mu.Unlock()
	maps.DeleteFunc(gr.seen, func(_ *Gate, at time.Time) bool { return now.Sub(at) >= corroboration })
	other := false
	for m := range gr.seen {
		other = other || m != g
	}
	gr.seen[g] = now
	if other {
		gr.holdLocked(a, now, logger, g.name)
	}
	return other
}

// hold is a ScopeGroup answer on member gate.
func (gr *group) hold(a Answer, now time.Time, logger *slog.Logger, gate string) {
	gr.mu.Lock()
	defer gr.mu.Unlock()
	gr.holdLocked(a, now, logger, gate)
}

// holdLocked holds the group until the answer's stated end, else on its
// backoff, which steps only on a fresh hold after the last one ended and
// never on a success; gr.mu is held.
func (gr *group) holdLocked(a Answer, now time.Time, logger *slog.Logger, gate string) {
	end, stated := statedEnd(a, now)
	if !stated {
		if gr.until.After(now) {
			return
		}
		if !gr.lastEnd.IsZero() && now.Sub(gr.lastEnd) >= groupQuiet {
			gr.step = 0
		}
		end = now.Add(min(groupFirst<<min(gr.step, 6), groupMax))
		gr.step++
		gr.trial.after = end
	}
	end = capHold(end, now, logger, gate)
	if end.After(gr.until) {
		gr.until = end
	}
	if end.After(gr.lastEnd) {
		gr.lastEnd = end
	}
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

// tell republishes every member but from, so each one's observer and end
// timer meet the group's new hold.
func (gr *group) tell(from *Gate) {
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
		m.publish(time.Now())
		m.unlock()
	}
}
