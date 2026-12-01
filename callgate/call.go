package callgate

import (
	"context"
	"errors"
	"time"

	"github.com/cplieger/go/httpclient"
	"github.com/cplieger/go/masked"
)

// The results Observer.Call reports beside a refusal's code.
const (
	resultOK       = "ok"
	resultCanceled = "canceled"
	resultError    = "error"
)

type ctxKey uint8

const (
	classKey ctxKey = iota + 1
	priorityKey
	reservationKey
)

// classOf is the class of the call ctx runs under, 0 outside any call.
func classOf(ctx context.Context) Class {
	c, _ := ctx.Value(classKey).(Class)
	return c
}

// Call admits a call of class c, runs fn and learns from its error. A
// refusal, with fn never run, is ErrReleased or a *RefusedError. When ctx
// ended and fn failed, Call returns ctx's error and learns nothing. A
// Deferred answer comes back as an upstream_reserve *RefusedError wrapping
// fn's error; every other error comes back as fn returned it. Once a hold
// with no stated end has passed, the first call runs alone and the rest
// wait for its answer: an answer that is no limit releases them, a limit
// holds again on the next step.
func (b *Binding) Call(ctx context.Context, c Class, fn func(context.Context) error) error {
	end, err := b.run(ctx, c, fn)
	b.g.observeCall(c, end.result, end.took)
	return err
}

// callEnd is how one call ended: its Observer result, fn's time, the answer
// learned from fn's error, and whether fn ran.
type callEnd struct {
	result string
	answer Answer
	took   time.Duration
	ran    bool
}

func (b *Binding) run(ctx context.Context, c Class, fn func(context.Context) error) (callEnd, error) {
	if c < Person || c > Held {
		return callEnd{result: resultError}, errClass
	}
	if _, _, err := b.admit(ctx, c, false); err != nil {
		return callEnd{result: refusalResult(err)}, err
	}
	if c == Background {
		if err := b.g.pace(ctx); err != nil {
			return callEnd{result: resultCanceled}, err
		}
	}
	if c != Held {
		if err := b.g.slots.acquire(ctx, c == Person || ctx.Value(priorityKey) != nil); err != nil {
			return callEnd{result: resultCanceled}, b.g.stopped(err)
		}
		defer b.g.slots.release()
	}
	// The waits may have outlived a hold or a release made meanwhile.
	cfg, run, err := b.admit(ctx, c, true)
	if err != nil {
		return callEnd{result: refusalResult(err)}, err
	}
	var end callEnd
	// Deferred, so a fn that panics still hands its trial on.
	defer func() { b.g.endTrials(run, end.answer, end.result == resultOK) }()
	start := time.Now()
	err = fn(context.WithValue(ctx, classKey, c))
	end = callEnd{took: time.Since(start), ran: true}
	end.result, end.answer, err = b.g.learn(ctx, b, &cfg, err)
	return end, err
}

// admit is the admission rules, the first-call record check included,
// waiting while another call's trial runs. It returns the Config the call
// runs under and, when take is set, the trials it runs.
func (b *Binding) admit(ctx context.Context, c Class, take bool) (Config, trials, error) {
	for {
		cfg, wait, run, err := b.admitOnce(ctx, c, take)
		if err != nil || wait == nil {
			return cfg, run, err
		}
		if err := b.g.waitTrial(ctx, wait); err != nil {
			return Config{}, trials{}, err
		}
	}
}

func (b *Binding) admitOnce(ctx context.Context, c Class, take bool) (Config, <-chan struct{}, trials, error) {
	if b.released.Load() {
		return Config{}, nil, trials{}, ErrReleased
	}
	g := b.g
	if err := g.left(); err != nil {
		return Config{}, nil, trials{}, err
	}
	g.mu.Lock()
	defer g.unlock()
	cred := g.credential(b.key)
	if !cred.checked && !b.credential.IsZero() {
		if err := g.firstCall(ctx, cred, b.credential); err != nil {
			return Config{}, nil, trials{}, err
		}
	}
	now := time.Now()
	if cred.disabled {
		return Config{}, nil, trials{}, g.refuse(CodeCredentialDisabled, time.Time{})
	}
	if until := g.wholeHold(now); until.After(now) {
		return Config{}, nil, trials{}, g.refuse(CodeHeld, until)
	}
	if cred.authUntil.After(now) {
		return Config{}, nil, trials{}, g.refuse(CodeCredentialWait, cred.authUntil)
	}
	if c == Background {
		if g.cool.until.After(now) {
			return Config{}, nil, trials{}, g.refuse(CodeCooling, g.cool.until)
		}
		if until, capped := g.paced(now); capped {
			return Config{}, nil, trials{}, g.refuse(CodePaced, until)
		}
	}
	wait, run := g.gateTrials(now, take)
	if wait != nil {
		return Config{}, wait, trials{}, nil
	}
	return g.cfg, nil, run, nil
}

// refuse is the gate's refusal of code until until; g.mu is held.
func (g *Gate) refuse(code Code, until time.Time) error {
	return &RefusedError{Code: code, Service: g.cfg.Service, Until: until}
}

// firstCall compares the credential's first call with the stored record. A
// nil error admits the call to the remaining rules; g.mu is held.
func (g *Gate) firstCall(ctx context.Context, c *credState, credential masked.Secret) error {
	name := g.name
	rec, found, err := g.cfg.Disables.Disable(ctx, name)
	if err != nil {
		g.logger.ErrorContext(ctx, "callgate: the credential's disable record could not be read", "gate", name, "err", err)
		return g.refuse(CodeCredentialWait, time.Now().Add(busyWait))
	}
	if !found {
		c.checked = true
		return nil
	}
	match, err := g.cfg.Disables.Verify(ctx, rec.Fingerprint, credential)
	if err != nil {
		g.logger.ErrorContext(ctx, "callgate: the credential could not be checked against its disable record", "gate", name, "err", err)
		return g.refuse(CodeCredentialWait, time.Now().Add(busyWait))
	}
	switch {
	case match:
		g.setDisabled(&c.key, rec.Reason)
	case c.key == g.latest:
		// The person replaced the refused credential.
		if err := g.cfg.Disables.DeleteDisable(ctx, name); err != nil {
			g.logger.ErrorContext(ctx, "callgate: a replaced credential's disable record could not be deleted", "gate", name, "err", err)
			return nil
		}
		g.setDisabled(nil, "")
	}
	c.checked = true
	g.publish(time.Now())
	return nil
}

// learn turns fn's error into the call's result, its answer and at most one
// transition. A fn cut by ctx's end teaches nothing, and its answer is a
// Transient one, since what it sent may have run.
func (g *Gate) learn(ctx context.Context, b *Binding, cfg *Config, err error) (string, Answer, error) {
	switch {
	case err == nil:
		if b.live() {
			g.mu.Lock()
			g.succeeded(b.key)
			g.unlock()
		}
		return resultOK, Answer{}, nil
	case ctx.Err() != nil:
		return resultCanceled, Answer{Kind: Transient, Cause: httpclient.CauseOf(ctx.Err())}, ctx.Err()
	}
	if re, ok := errors.AsType[*RefusedError](err); ok {
		// Wrap refused an attempt: nothing was sent.
		return string(re.Code), Answer{}, err
	}
	a := cfg.answer(err)
	switch a.Kind {
	case Deferred:
		return "deferred", a, &RefusedError{Code: CodeReserve, Service: cfg.Service, Until: reserveEnd(cfg, a.Pool), Err: err}
	case Limited:
		// The upstream's limit is the service's, so a released binding's
		// answer still holds it.
		g.mu.Lock()
		g.hold(cfg, a)
		g.unlock()
	case Refused, Transient:
		g.mu.Lock()
		if b.live() {
			if a.Kind == Transient {
				g.transient(a)
			} else if !b.credential.IsZero() {
				g.refused(ctx, b, a)
			}
		}
		g.unlock()
	}
	return kindResult(a.Kind), a, err
}

// answer classifies err. An error past fn's own deadline under a live caller
// is Transient, whatever the classifier reads.
func (c *Config) answer(err error) Answer {
	if errors.Is(err, context.DeadlineExceeded) {
		return Answer{Kind: Transient, Cause: httpclient.CauseTimeout}
	}
	return c.Classify(err)
}

// reserveEnd is the end Budget gives pool, zero when it names none.
func reserveEnd(cfg *Config, pool string) time.Time {
	if cfg.Budget == nil {
		return time.Time{}
	}
	for _, p := range cfg.Budget() {
		if p.Name == pool {
			return p.Reset
		}
	}
	return time.Time{}
}

func kindResult(k Kind) string {
	switch k {
	case Refused:
		return "refused"
	case Limited:
		return "limited"
	case Transient:
		return "transient"
	case Deferred:
		return "deferred"
	}
	return resultError
}

// refusalResult names a call that never ran.
func refusalResult(err error) string {
	if re, ok := errors.AsType[*RefusedError](err); ok {
		return string(re.Code)
	}
	if errors.Is(err, ErrReleased) {
		return "released"
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return resultCanceled
	}
	return resultError
}

func (g *Gate) observeCall(c Class, result string, took time.Duration) {
	g.mu.Lock()
	observe := g.cfg.Observer.Call
	g.mu.Unlock()
	if observe == nil {
		return
	}
	g.obs.RLock()
	defer g.obs.RUnlock()
	if !g.silent {
		observe(g.name, c, result, took)
	}
}

// live reports whether b's answers still teach its gate: b is not released
// and the gate is in its Set. Read under g.mu, so a gate leaving its Set
// meets no record written after its own delete.
func (b *Binding) live() bool { return !b.released.Load() && b.g.left() == nil }

// stopped is err from a wait, ErrRemoved or ErrClosed when the gate left its
// Set during it.
func (g *Gate) stopped(err error) error {
	if errors.Is(err, errLeft) {
		return g.left()
	}
	return err
}
