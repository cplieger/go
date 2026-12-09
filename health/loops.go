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

// ErrMisuse is the error NewLoops, Loops.Add and Loops.Run wrap for a call
// the API does not allow: a nil Status, a negative Tick, a nil Also entry, a
// loop id outside the grammar or taken, a lease the loop cannot hold, an Add
// after Run began, or a second Run.
var ErrMisuse = errors.New("health: misuse")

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
	// ping; a per-pass beat is a loop instead. A nil entry is ErrMisuse.
	Also []Signal
	// Tick is how often the owner sets the Status. Every loop's lease must
	// be longer. Zero means 5 seconds; a negative Tick is ErrMisuse.
	Tick time.Duration
}

// NewLoops returns the owner of status's verdict. It wraps ErrMisuse for a
// nil status, a negative Tick or a nil Also entry. It sets nothing until Run.
func NewLoops(status *Status, o LoopsOptions) (*Loops, error) {
	if status == nil {
		return nil, fmt.Errorf("%w: NewLoops with a nil Status", ErrMisuse)
	}
	if o.Tick < 0 {
		return nil, fmt.Errorf("%w: NewLoops with a negative Tick", ErrMisuse)
	}
	for i, s := range o.Also {
		if s == nil {
			return nil, fmt.Errorf("%w: NewLoops with a nil Also[%d]", ErrMisuse, i)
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

// Add registers a loop under id before Run. id is the loop's constant name,
// logged as loop_id: one or more bytes from a-z, 0-9 and _, the grammar of an
// errcode.Code, and unique in l. lease is the loop's deadline: its Duration
// must be longer than both its Interval, the beat tick C delivers, and
// l's Tick. Add wraps ErrMisuse otherwise, or once Run has begun.
func (l *Loops) Add(id string, lease Lease) (*Loop, error) {
	if !validLoopID(id) {
		return nil, fmt.Errorf("%w: Add with a loop id outside a-z, 0-9 and _", ErrMisuse)
	}
	d := lease.Duration()
	switch {
	case d <= 0:
		return nil, fmt.Errorf("%w: Add %s with a lease whose Duration is not positive", ErrMisuse, id)
	case d <= lease.Interval:
		return nil, fmt.Errorf("%w: Add %s with a lease no longer than its Interval", ErrMisuse, id)
	case d <= l.tick:
		return nil, fmt.Errorf("%w: Add %s with a lease no longer than the Loops Tick", ErrMisuse, id)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.run {
		return nil, fmt.Errorf("%w: Add %s after Run began", ErrMisuse, id)
	}
	if _, taken := l.ids[id]; taken {
		return nil, fmt.Errorf("%w: Add %s twice", ErrMisuse, id)
	}
	l.ids[id] = struct{}{}
	lp := &Loop{id: id, lease: d, ticker: time.NewTicker(lease.Interval)}
	l.loops = append(l.loops, lp)
	return lp, nil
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
// out. A second Run wraps ErrMisuse.
func (l *Loops) Run(ctx context.Context) error {
	l.mu.Lock()
	if l.run {
		l.mu.Unlock()
		return fmt.Errorf("%w: a second Run", ErrMisuse)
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

// set reads every loop and Also signal, logs each loop that stalled or
// resumed since the last read, and sets the Status. stalled[i] is when loop
// i was first read stale, zero while it holds its lease.
func (l *Loops) set(loops []*Loop, stalled []time.Time) {
	ok := true
	for i, lp := range loops {
		healthy := lp.Healthy()
		switch {
		case !healthy && stalled[i].IsZero():
			stalled[i] = now()
			l.log().Warn(eventLoopStalled, "loop_id", lp.id, "code", codeLoopStalled)
		case healthy && !stalled[i].IsZero():
			l.log().Info(eventLoopResumed, "loop_id", lp.id, "duration", since(stalled[i]))
			stalled[i] = time.Time{}
		}
		ok = ok && healthy
	}
	for _, s := range l.also {
		if !s.Healthy() {
			ok = false
		}
	}
	l.status.Set(ok)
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

// Loop is one loop Loops.Add registered. It is a Signal: list it in a Check
// with a reason that names the loop.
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

// arm starts the lease at Run's start for a loop that has not beaten since.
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
// later, is within its lease. A loop that has neither beaten nor been armed
// by Run is unhealthy, and so is a nil *Loop.
func (lp *Loop) Healthy() bool {
	if lp == nil {
		return false
	}
	last := lp.last.Load()
	return last != nil && !stale(now().Sub(*last), lp.lease)
}
