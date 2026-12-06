package callgate

import (
	"errors"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cplieger/go/masked"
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
	stopErr   error
	// writeStore is the first WriteCap.Store the gate ran with, kept
	// through a Config with no WriteCap, so its count is never swapped.
	writeStore WriteStore
	// stop closes when the gate leaves its Set, after stopErr is set.
	stop    chan struct{}
	records chan struct{} // the records lock: see lockRecords
	// unstored is each refusal kept off in memory while its record is
	// written, and after a failed write until Probe or Forget clears it.
	unstored  map[[32]byte]*disableSave
	logger    *slog.Logger
	ends      *time.Timer          // fires at published.Until, which is a change too
	group     *group               // nil outside a group
	holds     map[string]time.Time // by pool; "" holds the whole service
	published State
	// name keys the log lines and the observer's calls: Service, or the key
	// for a gate of a Set.
	name string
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
	cool     cooling
	holdStep int // the whole-service curve's step
	// obs is read-held while an observer runs, so leaving the Set waits
	// for it and silent then holds every later call back.
	obs    sync.RWMutex
	mu     sync.Mutex
	writes writes
	latest [32]byte // the newest binding's credential key
	silent bool
	// draining is set while one goroutine delivers pending: see drain.
	draining bool
}

// credState is one credential's memory; disabled mirrors a stored record
// whose fingerprint matches it, and reason is that record's Reason.
type credState struct {
	authUntil time.Time
	reason    string
	failures  int
	key       [32]byte
	checked   bool // the first call compared it with the stored records
	disabled  bool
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

// State is what the service's row shows.
type State struct {
	Until  time.Time
	Health Health
	Code   StateCode
	Reason string
	// Group names the group whose hold this is, empty for the gate's own.
	Group string
}

const (
	maxCredentials = 4 // per service; the least recently used goes first
	// maxRecords bounds a gate's stored records, so an app that forgets no
	// credential still keeps a bounded store.
	maxRecords = 64
	// busyWait refuses a credential's first call while its record cannot be
	// read or checked, so a disabled key is never sent on a guess.
	busyWait = 5 * time.Second
)

// New builds a gate. It refuses a Config with no Classify, Disables or
// Service, a Service outside the code grammar, no Destinations or an entry
// that is not an absolute http or https URL with a host and no userinfo,
// query, fragment or dot segment, a TimeCap with no Window, a
// negative Cap or a PoolCap value not above 0, and a WriteCap with no Store,
// no window or a window whose Limit or Window is not above 0.
func New(cfg Config) (*Gate, error) { //nolint:gocritic // hugeParam: read once at construction, and a value keeps the caller's config unshared
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return build(&cfg, cfg.Service, cfg.Service, nil), nil
}

// build is a gate over a validated cfg, keyed name, its records under
// storeName, in grp when not nil.
func build(cfg *Config, name, storeName string, grp *group) *Gate {
	stop := make(chan struct{})
	g := &Gate{holds: map[string]time.Time{}, slots: slots{free: maxInFlight, stop: stop}, name: name, storeName: storeName, group: grp, stop: stop, records: make(chan struct{}, 1), unstored: map[[32]byte]*disableSave{}}
	g.set(cfg)
	if cfg.WriteCap != nil {
		g.writeStore = cfg.WriteCap.Store
	}
	g.published = State{Health: HealthOK}
	return g
}

func (g *Gate) set(cfg *Config) {
	g.cfg = cfg.owned()
	g.logger = cfg.Logger
	if g.logger == nil {
		g.logger = slog.Default()
	}
}

// Reconfigure replaces the gate's Config, validated as New validates it, or
// refuses it and keeps the old one. A call already admitted keeps the Config
// it was admitted under; the next start reads the new one. Service,
// Disables and the WriteCap.Store the gate first ran with cannot change on a
// live gate, a Config with no WriteCap between included, and a Config
// changing one is refused naming it.
func (g *Gate) Reconfigure(cfg Config) error { //nolint:gocritic // hugeParam: New's Config, read once, and a value keeps the caller's config unshared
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
	g.publish(time.Now())
	return nil
}

// Bind binds credential, the zero Secret for a service with none, and makes
// it the newest binding. The gate never reveals the credential: only the
// DisableStore's Hasher reads it.
func (g *Gate) Bind(credential masked.Secret) *Binding {
	key := credential.Key()
	g.mu.Lock()
	g.credential(key)
	g.latest = key
	g.publish(time.Now())
	g.unlock()
	return &Binding{g: g, credential: credential, key: key}
}

// Release refuses every later call and attempt on b with a binding_released
// refusal wrapping ErrReleased; calls still running learn only their Limited
// answers. It never blocks.
func (b *Binding) Release() { b.released.Store(true) }

// State returns the service's state now: a disabled credential first, then a
// cooldown, the credential's wait, the latest hold and the time cap.
func (g *Gate) State() State {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.stateAt(time.Now())
}

// credential returns key's state, creating it, and marks it most recently
// used; g.mu is held.
func (g *Gate) credential(key [32]byte) *credState {
	i := slices.IndexFunc(g.creds, func(c *credState) bool { return c.key == key })
	var c *credState
	if i >= 0 {
		c = g.creds[i]
		g.creds = slices.Delete(g.creds, i, i+1)
	} else {
		c = &credState{key: key}
	}
	g.creds = slices.Insert(g.creds, 0, c)
	if len(g.creds) > maxCredentials {
		g.creds = g.creds[:maxCredentials]
	}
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

// setDisabled makes key's mirror match a stored record with reason, or
// none when off.
func (g *Gate) setDisabled(key [32]byte, on bool, reason string) {
	if c := g.lookup(key); c != nil {
		c.disabled, c.reason = on, reason
	}
}

func (g *Gate) stateAt(now time.Time) State {
	latest := g.lookup(g.latest)
	switch s := g.unstored[g.latest]; {
	case s != nil:
		reason := "the credential was " + s.reason
		if s.failed {
			reason += " (not stored)"
		}
		return State{Health: HealthDisabled, Code: StateCredentialDisabled, Reason: reason}
	case latest != nil && latest.disabled:
		return State{Health: HealthDisabled, Code: StateCredentialDisabled, Reason: "the credential was " + latest.reason}
	case g.cool.until.After(now):
		return State{Health: HealthDegraded, Code: StateUnreachable, Until: g.cool.until, Reason: g.cool.reason(g.cfg.Service)}
	case latest != nil && latest.authUntil.After(now):
		return State{Health: HealthDegraded, Code: StateCredentialWait, Until: latest.authUntil, Reason: "the credential was refused; retrying after a wait"}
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
	s := g.stateAt(now)
	if old := g.published; s.Health == old.Health && s.Code == old.Code && s.Reason == old.Reason && s.Group == old.Group && s.Until.Equal(old.Until) {
		return
	}
	g.published = s
	if g.cfg.Observer.State != nil {
		g.pending = append(g.pending, s)
	}
	g.armEnd(s.Until.Sub(now))
}

// armEnd republishes the state after d, when the published state's Until
// passes with no call to notice it; d not above 0, or a gate out of its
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
		pending, name, observe := g.pending, g.name, g.cfg.Observer.State
		g.pending = nil
		g.mu.Unlock()
		g.obs.RLock()
		if observe != nil && !g.silent {
			for _, s := range pending {
				observe(name, s)
			}
		}
		g.obs.RUnlock()
		g.mu.Lock()
	}
	g.draining = false
	g.mu.Unlock()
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
