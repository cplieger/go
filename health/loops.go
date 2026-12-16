package health

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// defaultLoopsTick is the Tick a zero LoopsOptions.Tick means.
const defaultLoopsTick = 5 * time.Second

// loopsLeaseCycles is how many of its own ticks the owner may miss before
// the lease Loops.Lease returns runs out.
const loopsLeaseCycles = 3

// The events Loops logs, part of the module's API: an alert may key on them,
// so a rename waits for a major release.
const (
	eventLoopStalled = "health.loop.stalled"
	eventLoopResumed = "health.loop.resumed"
	codeLoopStalled  = "loop_stalled"
)

// Loops owns a Status for a service with several event-driven loops: once
// NewLoops has it, Loops is its only writer. Every tick it sets the Status
// healthy only while every loop beat within its lease and every
// LoopsOptions.Also signal is healthy, and logs each loop that stalls or
// resumes, so a stopped loop names itself. docs/status.md, "Several work
// loops", says how a level verdict and a per-pass beat move into it. A Loops
// is safe for concurrent use; the zero Loops is not usable.
type Loops struct {
	status *Status
	logger *slog.Logger
	also   []Signal
	ids    map[string]struct{}
	loops  []*Loop
	tick   time.Duration
	mu     sync.Mutex
	run    bool
}

// LoopsOptions configures NewLoops.
type LoopsOptions struct {
	// Logger receives the loop events; nil means slog.Default at the time of
	// each line.
	Logger *slog.Logger
	// Also holds level verdicts ANDed into every Set, values that turn false
	// by themselves when their cause fails, such as a supervisor's last
	// ping; a per-pass beat is a loop instead. A nil entry is refused.
	Also []Signal
	// Tick is how often the owner sets the Status, and so how late it reads
	// a stall. Zero means 5 seconds; a negative Tick is refused.
	Tick time.Duration
}

// NewLoops returns the owner of status's verdict. It refuses a nil status, a
// negative Tick or a nil Also entry, and sets nothing until Run.
func NewLoops(status *Status, o LoopsOptions) (*Loops, error) {
	if status == nil {
		return nil, errors.New("health: NewLoops with a nil Status")
	}
	if o.Tick < 0 {
		return nil, errors.New("health: NewLoops with a negative Tick")
	}
	for i, s := range o.Also {
		if s == nil {
			return nil, fmt.Errorf("health: NewLoops with a nil Also[%d]", i)
		}
	}
	tick := o.Tick
	if tick == 0 {
		tick = defaultLoopsTick
	}
	return &Loops{
		status: status,
		logger: o.Logger,
		also:   slices.Clone(o.Also),
		ids:    map[string]struct{}{},
		tick:   tick,
	}, nil
}

// LoopSpec is one loop for Loops.AddAll.
type LoopSpec struct {
	// ID is the loop's constant name, logged as loop_id: one or more bytes
	// from a-z, 0-9 and _, the grammar of an errcode.Code, and unique in the
	// Loops.
	ID string
	// Lease is the loop's deadline. Its Duration must be longer than its
	// Interval, the beat tick C delivers, or a turning loop would read stale
	// between beats.
	Lease Lease
}

// Add registers one loop before Run. It is AddAll of one LoopSpec, with the
// same refusals.
func (l *Loops) Add(id string, lease Lease) (*Loop, error) {
	loops, err := l.AddAll(LoopSpec{ID: id, Lease: lease})
	if err != nil {
		return nil, err
	}
	return loops[0], nil
}

// AddAll registers every spec's loop before Run, all or none, and returns the
// loops in spec order. It refuses the whole batch, registering nothing, when a
// spec breaks LoopSpec's rules, an id repeats within specs or is already
// taken, or Run has begun. Zero specs register nothing and return no loops,
// and are still refused once Run has begun. The after-Run refusal names no
// loop, since it refuses the batch as a whole.
func (l *Loops) AddAll(specs ...LoopSpec) ([]*Loop, error) {
	leases := make([]time.Duration, len(specs))
	for i, sp := range specs {
		if !validLoopID(sp.ID) {
			return nil, fmt.Errorf("health: loop id %q outside a-z, 0-9 and _", sp.ID)
		}
		d := sp.Lease.Duration()
		switch {
		case d <= 0:
			return nil, fmt.Errorf("health: loop %s with a lease whose Duration is not positive", sp.ID)
		case d <= sp.Lease.Interval:
			return nil, fmt.Errorf("health: loop %s with a lease no longer than its Interval", sp.ID)
		}
		leases[i] = d
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.run {
		return nil, errors.New("health: a loop registered after Run began")
	}
	batch := make(map[string]struct{}, len(specs))
	for _, sp := range specs {
		_, taken := l.ids[sp.ID]
		_, repeated := batch[sp.ID]
		if taken || repeated {
			return nil, fmt.Errorf("health: loop %s registered twice", sp.ID)
		}
		batch[sp.ID] = struct{}{}
	}
	// Tickers start only once nothing can refuse the batch, so a refusal
	// leaves none running.
	loops := make([]*Loop, len(specs))
	for i, sp := range specs {
		l.ids[sp.ID] = struct{}{}
		loops[i] = &Loop{id: sp.ID, lease: leases[i], ticker: time.NewTicker(sp.Lease.Interval)}
	}
	l.loops = append(l.loops, loops...)
	return loops, nil
}

// validLoopID reports whether id is in errcode.Code's grammar, checked here
// so health keeps to the standard library.
func validLoopID(id string) bool {
	if id == "" {
		return false
	}
	for i := range len(id) {
		switch b := id[i]; {
		case b >= 'a' && b <= 'z', b >= '0' && b <= '9', b == '_':
		default:
			return false
		}
	}
	return true
}

// Run sets the Status at once and then on every Tick until ctx ends, then
// stops every loop's C and returns ctx.Err(). It blocks in the caller's
// goroutine and starts none. Each loop's lease counts from Run's start until
// its first Beat. Call BeginDrain on the Status before ending ctx, so the
// shutdown reads unhealthy at once rather than when the owner's lease runs
// out. A second Run is refused.
func (l *Loops) Run(ctx context.Context) error {
	l.mu.Lock()
	if l.run {
		l.mu.Unlock()
		return errors.New("health: a second Loops.Run")
	}
	l.run = true
	loops := l.loops
	l.mu.Unlock()

	defer func() {
		for _, lp := range loops {
			lp.ticker.Stop()
		}
	}()
	start := now()
	for _, lp := range loops {
		lp.arm(start)
	}
	stalled := make([]time.Time, len(loops))
	l.set(loops, stalled)
	t := time.NewTicker(l.tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			l.set(loops, stalled)
		}
	}
}

// set reads every loop and Also signal, records the Status's verdict, logs
// each loop that stalled or resumed since the last read, and then writes the
// Status's own lines, so a log write that blocks never holds the verdict
// back and a blocked Status logger never holds the loop events back.
// stalled[i] is when loop i was first read stale, zero while it holds its
// lease.
func (l *Loops) set(loops []*Loop, stalled []time.Time) {
	ok := true
	var events []loopEvent
	for i, lp := range loops {
		healthy := lp.Healthy()
		switch {
		case !healthy && stalled[i].IsZero():
			stalled[i] = now()
			events = append(events, loopEvent{id: lp.id})
		case healthy && !stalled[i].IsZero():
			events = append(events, loopEvent{id: lp.id, resumed: true, after: since(stalled[i])})
			stalled[i] = time.Time{}
		}
		ok = ok && healthy
	}
	for _, s := range l.also {
		if !s.Healthy() {
			ok = false
		}
	}
	mark := l.status.record(ok)
	for _, e := range events {
		if e.resumed {
			l.log().Info(eventLoopResumed, "loop_id", e.id, "duration", e.after)
		} else {
			l.log().Warn(eventLoopStalled, "loop_id", e.id, "code", codeLoopStalled)
		}
	}
	l.status.flushTo(mark)
}

// loopEvent is a loop's stall, or its resume after a stall that lasted after.
type loopEvent struct {
	id      string
	after   time.Duration
	resumed bool
}

func (l *Loops) log() *slog.Logger {
	if l.logger != nil {
		return l.logger
	}
	return slog.Default()
}

// Lease is the owner's own lease, three of its Ticks, for the Status's Fresh
// on /healthz and WithMaxAge in the healthcheck, so an owner that stopped
// setting the Status fails too.
func (l *Loops) Lease() Lease {
	return Lease{Interval: l.tick, Cycles: loopsLeaseCycles}
}

// Loop is one loop Loops.Add or Loops.AddAll registered. It is a Signal: list
// it in a Check with a reason that names the loop. The zero Loop is not usable
// and reads unhealthy; use the one Add or AddAll returns.
type Loop struct {
	ticker *time.Ticker
	last   atomic.Pointer[time.Time]
	id     string
	lease  time.Duration
}

var _ Signal = (*Loop)(nil)

// C delivers the loop's beat tick, every Interval of its lease. An
// event-driven loop selects on it in the same wait that receives its events
// and beats after every wake, so an idle loop still beats and only a loop
// that stopped turning goes stale. A per-pass loop beats after each pass and
// never reads C. C stops delivering once Run returns, so a loop also selects
// on the context that ends Run.
func (lp *Loop) C() <-chan time.Time { return lp.ticker.C }

// Beat records a turn of the loop. Call it after every wake of the loop's
// wait, an event or a tick of C, or after each pass of a per-pass loop.
func (lp *Loop) Beat() {
	t := now()
	lp.last.Store(&t)
}

// arm counts the lease from Run's start unless the loop beat at or after it,
// so a Beat that lands while Run starts is never overwritten.
func (lp *Loop) arm(start time.Time) {
	for {
		prev := lp.last.Load()
		if prev != nil && !prev.Before(start) {
			return
		}
		if lp.last.CompareAndSwap(prev, &start) {
			return
		}
	}
}

// Healthy reports whether the loop's last Beat, or Run's start when that is
// later, is within its lease. Before Run starts, a loop that has not beaten
// is unhealthy, and so is a nil or zero Loop at any time.
func (lp *Loop) Healthy() bool {
	if lp == nil {
		return false
	}
	last := lp.last.Load()
	return last != nil && lp.lease > 0 && !stale(now().Sub(*last), lp.lease)
}

// heldAt reports whether lp, whose last beat was last, holds its lease at
// the time at.
func (lp *Loop) heldAt(last *time.Time, at time.Time) bool {
	return lp != nil && last != nil && lp.lease > 0 && !stale(at.Sub(*last), lp.lease)
}
