package callgate

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cplieger/go/core/masked"
)

// Gate is one service's admission and learning; an app keeps one per service
// for the process.
type Gate struct {
	trial trial // owed after a hold with no stated end, the gate's or its group's
	// moved is the group hold this gate's learning set, which unlock tells
	// the other members; its set is false when none.
	moved groupHold
	// lastStart is the latest Background start, which Spacing counts from.
	lastStart time.Time
	// starts is the Background calls waiting for their start, in the order
	// they start: WithPriority ones first, each kind in arrival order.
	starts []*starter
	// respaced closes, and repace replaces it, whenever a paced wait's
	// start may have moved: Reconfigure, a new first in starts, a start
	// given back.
	respaced chan struct{}
	// classified closes, and Admitted.hear replaces it, when the last of
	// classifying, the header classifications running, ends.
	classified chan struct{}
	stopErr    error
	// writeStore is the first WriteCap.Store the gate ran with, kept
	// through a Config with no WriteCap, so its count is never swapped.
	writeStore WriteStore
	// stop closes when the gate leaves its Set, after stopErr is set.
	stop    chan struct{}
	records chan struct{} // the records lock: see lockRecords
	// obsIdle, made by joinObservers while observer calls run, closes when
	// the last of them ends.
	obsIdle chan struct{}
	// unstored is each refusal kept off in memory while its record is
	// written, and after a failed write until Probe or Forget clears it.
	unstored map[[32]byte]*disableSave
	ends     *time.Timer          // fires at published.Until, which is a change too
	group    *group               // nil outside a group
	holds    map[string]time.Time // by pool; "" holds the whole service
	// name keys the log lines and the observer's calls: Service, or the key
	// for a gate of a Set.
	name string
	// service is Config.Service, which no Reconfigure changes.
	service string
	// storeName keys the disable records: Service, or Service "/" key in a
	// Set. Service holds no "/", so a Set gate's never meets a New gate's or
	// another Service's in a shared store.
	storeName string
	cfg       Config
	pending   []State      // published while mu was held, for the observer
	creds     []*credState // most recently used first
	spent     []attemptTime
	slots     slots
	// cool is the Transient cooldown: its end, its step on the curve, the
	// failures inside the window and the last one's cause.
	cool        cooling
	published   State
	holdStep    int // the whole-service curve's step
	classifying int
	// obsMu guards observing, the observer calls running, silent, set when
	// the gate leaves its Set, and obsIdle.
	obsMu     sync.Mutex
	observing int
	mu        sync.Mutex
	writes    writes
	latest    [32]byte // the newest binding's credential key
	silent    bool
	// draining is set while one goroutine delivers pending: see drain.
	draining bool
}

// credState is one credential's memory; disabled mirrors a stored record
// whose fingerprint matches it, and cause is that record's.
type credState struct {
	authUntil  time.Time
	fresh      time.Time // a refusal of a call that began before it does not count
	cause      disableCause
	failures   int
	waitStatus int // the status of the refusal that started authUntil
	key        [32]byte
	checked    bool // Bind or a call compared it with the stored records
	disabled   bool
}

// Binding is one credential bound to a gate.
type Binding struct {
	g          *Gate
	credential masked.Secret
	released   atomic.Bool
	key        [32]byte
}

// Health is a service's health on its row.
type Health string

// The healths.
const (
	HealthOK       Health = "ok"
	HealthDegraded Health = "degraded"
	HealthDisabled Health = "disabled"
)

// StateCode names why a service is not ok; the app uses it as its
// condition code.
type StateCode string

// The state codes.
const (
	StateHeld               StateCode = "held"                // a pool held
	StateSlowed             StateCode = "slowed"              // the whole service held
	StateUnreachable        StateCode = "unreachable"         // cooling after transient failures
	StateCredentialWait     StateCode = "credential_wait"     //nolint:gosec // G101: a state code, not a credential
	StateCredentialDisabled StateCode = "credential_disabled" //nolint:gosec // G101: a state code, not a credential
	StatePaced              StateCode = "paced"               // Background at the time cap
)

// State is what the service's row shows: the worst state, and each pool's.
type State struct {
	Until  time.Time
	Health Health
	Code   StateCode
	// Reason is the row's display text, never something to match: switch
	// on Code, Disable and Status.
	Reason string
	// Group names the group whose hold this is, empty for the gate's own.
	Group string
	// Pools lists Config.Budget's pools in its order, then every other pool
	// held on its own or named by TimeCap.PoolCap, by name.
	Pools []PoolState
	// rest is the row of a pool with no hold or cap of its own.
	rest PoolState
	// Disable is why a credential_disabled credential went off, zero in
	// every other state.
	Disable DisableReason
	// Status is the HTTP status of the answer that turned a
	// credential_disabled credential off, or of the refusal that started a
	// credential_wait; 0 in every other state, or when that answer had none.
	Status int
}

// PoolState is one pool's row: what holds it, coded as State is (held, or
// slowed for a whole-service hold, Group naming a group's), or paced at its
// PoolCap, and the figures Config.Budget reports for it.
type PoolState struct {
	Reset     time.Time // Budget's reset, zero when unknown
	Until     time.Time
	Name      string
	Health    Health
	Code      StateCode
	Reason    string
	Group     string
	Remaining int  // Budget's figure
	Limit     int  // Budget's figure
	Reported  bool // Budget lists the pool; false leaves its figures unknown
}

const (
	maxCredentials = 4 // per service, beside those with a refusal counted; the least recently used goes first
	// maxRecords bounds a gate's stored records, so an app that forgets no
	// credential still keeps a bounded store.
	maxRecords = 64
	// busyWait refuses a call while its credential's record cannot be read
	// or checked, so a disabled key is never sent on a guess.
	busyWait = 5 * time.Second
)

// New builds a gate. It refuses a Config with no Classify, Disables or
// Service, a Service outside the code grammar, a TimeCap with no Window, a
// negative Cap or a PoolCap value not above 0, and a WriteCap with no Store,
// no window or a window whose Limit or Window is not above 0.
func New(cfg Config) (*Gate, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return build(&cfg, cfg.Service, cfg.Service, nil), nil
}

// build is a gate over a validated cfg, keyed name, its records under
// storeName, in grp when not nil.
func build(cfg *Config, name, storeName string, grp *group) *Gate {
	stop := make(chan struct{})
	g := &Gate{holds: map[string]time.Time{}, slots: slots{free: maxInFlight, stop: stop}, name: name, service: cfg.Service, storeName: storeName, group: grp, stop: stop, records: make(chan struct{}, 1), respaced: make(chan struct{}), classified: make(chan struct{}), unstored: map[[32]byte]*disableSave{}}
	g.set(cfg)
	if cfg.WriteCap != nil {
		g.writeStore = cfg.WriteCap.Store
	}
	g.published = State{Health: HealthOK, rest: PoolState{Health: HealthOK}}
	return g
}

// set makes cfg the gate's, with slog.Default() for a nil Logger; g.mu is
// held or the gate is not yet built.
func (g *Gate) set(cfg *Config) {
	g.cfg = cfg.owned()
	if g.cfg.Logger == nil {
		g.cfg.Logger = slog.Default()
	}
}

// Reconfigure replaces the gate's Config, validated as New validates it, or
// refuses it and keeps the old one. A call already admitted keeps the Config
// it was admitted under; the next start reads the new one. Service,
// Disables and the WriteCap.Store the gate first ran with cannot change on a
// live gate, a Config with no WriteCap between included, and a Config
// changing one is refused naming it.
func (g *Gate) Reconfigure(cfg Config) error {
	if err := cfg.validate(); err != nil {
		return err
	}
	g.mu.Lock()
	defer g.unlock()
	switch old := g.cfg; {
	case cfg.Service != old.Service:
		return errors.New("callgate: Reconfigure cannot change Service on a live gate")
	case cfg.Disables != old.Disables:
		return errors.New("callgate: Reconfigure cannot change Disables on a live gate")
	case cfg.WriteCap != nil && g.writeStore != nil && cfg.WriteCap.Store != g.writeStore:
		return errors.New("callgate: Reconfigure cannot change WriteCap.Store on a live gate")
	}
	if cfg.WriteCap != nil && g.writeStore == nil {
		g.writeStore = cfg.WriteCap.Store
	}
	g.set(&cfg)
	g.repace()
	g.publish(time.Now())
	return nil
}

// Bind binds credential, the zero Secret for a service with none, makes it
// the newest binding, and checks it against the stored disable records, so
// State and the observer report a stored disable before Bind returns. A store
// that cannot be read or checked, or ctx ending first, is logged, and the
// credential's first call checks again, refused with a credential_wait until
// a check succeeds. Bind never returns an error and never waits past ctx. The
// gate never reveals the credential: only the DisableStore's Hasher reads it.
func (g *Gate) Bind(ctx context.Context, credential masked.Secret) *Binding {
	key := credential.Key()
	g.mu.Lock()
	g.credential(key)
	g.latest = key
	logger := g.cfg.Logger
	g.mu.Unlock()
	b := &Binding{g: g, credential: credential, key: key}
	if err := b.checkRecord(ctx); err != nil && !errors.Is(err, errUnchecked) {
		logger.ErrorContext(ctx, msgRecordsUnread, "gate", g.name, "err_class", storeErrClass(err))
	}
	// Publishing only after the check keeps a stored-disabled replacement
	// from reading ok to the observer between two disabled states.
	g.mu.Lock()
	g.publish(time.Now())
	g.unlock()
	return b
}

// Release refuses every later call and attempt on b with a binding_released
// refusal wrapping ErrReleased; calls still running learn only their Limited
// answers. It never blocks.
func (b *Binding) Release() { b.released.Store(true) }

// State returns the service's state now for the newest binding's credential:
// a disabled credential first, then a cooldown, the credential's wait, the
// latest hold and the time cap, and each pool's row. A stored disable shows
// from the Bind that checked it, so a gate built after a restart reports it
// before any call. [Binding.State] answers for another binding's credential.
// It calls Config.Budget with no gate lock held.
func (g *Gate) State() State {
	g.mu.Lock()
	s, budget := g.stateAt(time.Now(), g.latest), g.cfg.Budget
	g.mu.Unlock()
	return s.withBudget(budgetOf(budget))
}

// State returns [Gate.State] worked out for b's credential instead of the
// newest binding's, in the same order, and keeps answering after Release.
// A credential the gate no longer remembers among its four answers as one
// with no record until a call or a Bind of it reloads the stored records.
// It calls Config.Budget with no gate lock held.
func (b *Binding) State() State {
	g := b.g
	g.mu.Lock()
	s, budget := g.stateAt(time.Now(), b.key), g.cfg.Budget
	g.mu.Unlock()
	return s.withBudget(budgetOf(budget))
}

// budgetOf is budget's pools, none when budget is nil.
func budgetOf(budget func() []Pool) []Pool {
	if budget == nil {
		return nil
	}
	return budget()
}

// withBudget is s with budget's pools first, each with its figures, then
// s's other rows; the slice is new, so a caller's edit never reaches the gate.
func (s State) withBudget(budget []Pool) State {
	rows := make([]PoolState, 0, len(budget)+len(s.Pools))
	for _, p := range budget {
		r := s.rest
		if i := slices.IndexFunc(s.Pools, func(q PoolState) bool { return q.Name == p.Name }); i >= 0 {
			r = s.Pools[i]
		}
		r.Name, r.Reset, r.Remaining, r.Limit, r.Reported = p.Name, p.Reset, p.Remaining, p.Limit, true
		rows = append(rows, r)
	}
	for i := range s.Pools {
		if !slices.ContainsFunc(budget, func(p Pool) bool { return p.Name == s.Pools[i].Name }) {
			rows = append(rows, s.Pools[i])
		}
	}
	s.Pools = rows
	return s
}

// credential returns key's state, creating it, and marks it most recently
// used; g.mu is held.
func (g *Gate) credential(key [32]byte) *credState {
	if c := g.touch(key); c != nil {
		return c
	}
	c := &credState{key: key}
	g.creds = slices.Insert(g.creds, 0, c)
	if len(g.creds) > maxCredentials {
		g.forgetOne()
	}
	return c
}

// forgetOne drops the least recently used credential with no refusal counted, since one that
// has some would be sent again and again. Past maxRecords the oldest goes in any case.
// g.mu is held.
func (g *Gate) forgetOne() {
	now := time.Now()
	for i := len(g.creds) - 1; i > 0; i-- {
		if c := g.creds[i]; c.failures == 0 && !c.authUntil.After(now) || len(g.creds) > maxRecords {
			g.creds = slices.Delete(g.creds, i, i+1)
			return
		}
	}
}

// touch marks key's remembered state most recently used and returns it, nil
// when the gate does not remember key; g.mu is held.
func (g *Gate) touch(key [32]byte) *credState {
	i := slices.IndexFunc(g.creds, func(c *credState) bool { return c.key == key })
	if i < 0 {
		return nil
	}
	c := g.creds[i]
	g.creds = slices.Insert(slices.Delete(g.creds, i, i+1), 0, c)
	return c
}

// lookup returns key's state without creating or touching it.
func (g *Gate) lookup(key [32]byte) *credState {
	for _, c := range g.creds {
		if c.key == key {
			return c
		}
	}
	return nil
}

// setDisabled makes key's mirror match a stored record with cause, or none
// when off.
func (g *Gate) setDisabled(key [32]byte, on bool, cause disableCause) {
	if c := g.lookup(key); c != nil {
		c.disabled, c.cause = on, cause
	}
}

// stateAt is key's state now, its pool rows without Budget's; g.mu is held.
func (g *Gate) stateAt(now time.Time, key [32]byte) State {
	s := g.summaryAt(now, key)
	s.rest = g.poolRow(now, "")
	var names []string
	for p, u := range g.holds {
		if p != "" && u.After(now) {
			names = append(names, p)
		}
	}
	if g.cfg.TimeCap != nil {
		for p := range g.cfg.TimeCap.PoolCap {
			if !slices.Contains(names, p) {
				names = append(names, p)
			}
		}
	}
	slices.Sort(names)
	for _, p := range names {
		s.Pools = append(s.Pools, g.poolRow(now, p))
	}
	return s
}

// poolRow is pool's row: the hold that ends last of its group's, the
// service's and its own, group first on a tie, else its PoolCap. Pool ""
// is a pool with no hold or cap of its own. g.mu is held.
func (g *Gate) poolRow(now time.Time, pool string) PoolState {
	own, whole, gu := g.holds[pool], g.holds[""], g.groupHold(now)
	if pool == "" {
		own = time.Time{}
	}
	switch {
	case gu.After(now) && !gu.Before(own) && !gu.Before(whole):
		name := g.group.name
		return PoolState{Name: pool, Health: HealthDegraded, Code: StateHeld, Until: gu, Reason: "rate limited across group " + name, Group: name}
	case whole.After(now) && !whole.Before(own):
		return PoolState{Name: pool, Health: HealthDegraded, Code: StateSlowed, Until: whole, Reason: "rate limited"}
	case own.After(now):
		return PoolState{Name: pool, Health: HealthDegraded, Code: StateHeld, Until: own, Reason: "rate limited on " + pool}
	}
	if pool != "" {
		if until, capped := g.poolPaced(now, pool); capped {
			return PoolState{Name: pool, Health: HealthDegraded, Code: StatePaced, Until: until, Reason: "at the response-time cap on " + pool}
		}
	}
	return PoolState{Name: pool, Health: HealthOK}
}

// summaryAt is the worst state now for key's credential; g.mu is held. It
// reads with lookup, since a State call must not evict a remembered credential.
func (g *Gate) summaryAt(now time.Time, key [32]byte) State {
	cred := g.lookup(key)
	switch s := g.unstored[key]; {
	case s != nil:
		reason := s.cause.text()
		if s.failed {
			reason += " (not stored)"
		}
		return State{Health: HealthDisabled, Code: StateCredentialDisabled, Reason: reason, Disable: s.cause.reason, Status: s.cause.status}
	case cred != nil && cred.disabled:
		return State{Health: HealthDisabled, Code: StateCredentialDisabled, Reason: cred.cause.text(), Disable: cred.cause.reason, Status: cred.cause.status}
	case g.cool.until.After(now):
		return State{Health: HealthDegraded, Code: StateUnreachable, Until: g.cool.until, Reason: g.cool.reason(g.cfg.Service)}
	case cred != nil && cred.authUntil.After(now):
		return State{Health: HealthDegraded, Code: StateCredentialWait, Until: cred.authUntil, Reason: "the credential was refused; retrying after a wait", Status: cred.waitStatus}
	}
	pool, until := g.latestHold(now)
	if gu := g.groupHold(now); !gu.IsZero() && !gu.Before(until) {
		name := g.group.name
		return State{Health: HealthDegraded, Code: StateHeld, Until: gu, Reason: "rate limited across group " + name, Group: name}
	}
	if !until.IsZero() {
		if pool == "" {
			return State{Health: HealthDegraded, Code: StateSlowed, Until: until, Reason: "rate limited"}
		}
		return State{Health: HealthDegraded, Code: StateHeld, Until: until, Reason: "rate limited on " + pool}
	}
	if until, capped := g.paced(now); capped {
		return State{Health: HealthDegraded, Code: StatePaced, Until: until, Reason: "at the response-time cap"}
	}
	return State{Health: HealthOK}
}

// publish queues the state for the observer when it changed; g.mu is held,
// and unlock delivers it.
func (g *Gate) publish(now time.Time) {
	s := g.stateAt(now, g.latest)
	if sameState(&s, &g.published) {
		return
	}
	g.published = s
	if g.cfg.Observer.State != nil {
		g.pending = append(g.pending, s)
	}
	next := s.Until
	for i := range len(s.Pools) + 1 {
		u := s.rest.Until
		if i < len(s.Pools) {
			u = s.Pools[i].Until
		}
		if u.After(now) && (!next.After(now) || u.Before(next)) {
			next = u
		}
	}
	g.armEnd(next.Sub(now))
}

// sameState reports whether two states the gate built read alike, so
// publish queues only a change.
func sameState(a, b *State) bool {
	return samePool(stateRow(a), stateRow(b)) && a.Disable == b.Disable && a.Status == b.Status && samePool(a.rest, b.rest) && slices.EqualFunc(a.Pools, b.Pools, samePool)
}

// stateRow is s's summary as a row, for samePool.
func stateRow(s *State) PoolState {
	return PoolState{Until: s.Until, Health: s.Health, Code: s.Code, Reason: s.Reason, Group: s.Group}
}

// samePool reports whether two rows the gate built read alike; Budget's
// figures are added after publish and never compared.
func samePool(a, b PoolState) bool {
	return a.Name == b.Name && a.Health == b.Health && a.Code == b.Code && a.Reason == b.Reason && a.Group == b.Group && a.Until.Equal(b.Until)
}

// armEnd republishes the state after d, when the published state's or a
// pool's Until passes with no call to notice it; d not above 0, or a gate out of its
// Set, is no end. g.mu is held.
func (g *Gate) armEnd(d time.Duration) {
	if g.ends != nil {
		g.ends.Stop()
		g.ends = nil
	}
	if d <= 0 || g.left() != nil {
		return
	}
	g.ends = time.AfterFunc(d, func() {
		g.mu.Lock()
		g.publish(time.Now())
		g.unlock()
	})
}

// unlock releases g.mu, then hands the observer each state published under
// it, so the observer may call back into the gate, and tells the group a
// hold this gate's learning set. A holder of the records lock releases g.mu
// with g.mu.Unlock instead, and unlockRecords delivers.
func (g *Gate) unlock() {
	moved, drain := g.moved, g.claimDrain()
	g.moved = groupHold{}
	g.mu.Unlock()
	if drain {
		g.drain()
	}
	if moved.set {
		g.group.tell(g, moved)
	}
}

// claimDrain makes the caller the observer's one deliverer when states are
// queued and none delivers; g.mu is held.
func (g *Gate) claimDrain() bool {
	if len(g.pending) == 0 || g.draining {
		return false
	}
	g.draining = true
	return true
}

// drain hands the observer the queued states in publication order until
// none is left; the caller claimed it with claimDrain and holds no lock. A
// state published meanwhile, by the observer's own call too, joins the queue.
func (g *Gate) drain() {
	g.mu.Lock()
	for len(g.pending) > 0 {
		pending, name, observe, budget := g.pending, g.name, g.cfg.Observer.State, g.cfg.Budget
		g.pending = nil
		g.mu.Unlock()
		for i := range pending {
			if observe != nil {
				g.observe(func() { observe(name, pending[i].withBudget(budgetOf(budget))) })
			}
		}
		g.mu.Lock()
	}
	g.draining = false
	g.mu.Unlock()
}

// observe runs fn, one observer call, unless the gate left its Set, counted
// so that joinObservers waits for it. No gate lock is held across fn, so an
// observer may call the gate.
func (g *Gate) observe(fn func()) {
	g.obsMu.Lock()
	if g.silent {
		g.obsMu.Unlock()
		return
	}
	g.observing++
	g.obsMu.Unlock()
	defer func() {
		g.obsMu.Lock()
		g.observing--
		if g.observing == 0 && g.obsIdle != nil {
			close(g.obsIdle)
		}
		g.obsMu.Unlock()
	}()
	fn()
}

// moveGroup marks this member's trial with h, the group hold its own
// learning set, and has unlock tell the other members; g.mu is held.
func (g *Gate) moveGroup(h groupHold) {
	g.oweAfterGroup(h)
	g.moved = h
}

// groupHold is the end of g's group's running hold, zero when none runs.
func (g *Gate) groupHold(now time.Time) time.Time {
	if g.group == nil {
		return time.Time{}
	}
	return g.group.heldUntil(now)
}

// wholeHold is the end of the hold that refuses every call: the service's
// own or its group's, whichever is later.
func (g *Gate) wholeHold(now time.Time) time.Time {
	until := g.holds[""]
	if gu := g.groupHold(now); gu.After(until) {
		until = gu
	}
	return until
}
