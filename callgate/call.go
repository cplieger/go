package callgate

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/cplieger/go/errcode"
	"github.com/cplieger/go/httpclient/v2"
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
	sentKey
)

// attempts is what g saw of one call's attempts, which its attempts read
// by the classifier, pool mapping and destinations of the Config the call
// was admitted under; b is nil under Probe, and act is set under Act, where
// every attempt that may write needs a known write fact.
type attempts struct {
	g        *Gate
	b        *Binding
	classify func(error) Answer
	poolOf   func(*http.Request) string
	dests    []destination
	tr       trail
	mu       sync.Mutex
	act      bool
}

// callOf is the attempts of a call admitted under cfg on g with b.
func callOf(g *Gate, b *Binding, cfg *Config, act bool) *attempts {
	return &attempts{g: g, b: b, act: act, classify: cfg.Classify, poolOf: cfg.PoolOf, dests: cfg.Destinations.list}
}

// released reports n a call whose binding was released, false for none.
func (n *attempts) released() bool {
	return n != nil && n.b != nil && n.b.released.Load()
}

// trail is the attempts of a call: the last one sent, the last write sent,
// whether another attempt came to g after that write, the least sure
// outcome of the writes another attempt followed, and whether g granted any
// attempt, which may then have been sent.
type trail struct {
	last, write sent
	followed    Outcome
	afterWrite  bool
	granted     bool
}

// sent is one attempt the gate sent: as a write, whether it ran; answered tells
// a response, at its arrival, and what its status teaches, from no answer,
// whose cause is kept. held is a hold its status set at headers, and
// provisional that hold's end when it held its pool provisionally.
type sent struct {
	at          time.Time
	provisional time.Time
	lesson      Answer
	cause       httpclient.Cause
	outcome     Outcome
	ok          bool
	answered    bool
	held        bool
}

// arrive marks an attempt come to the gate, refused or not, rewritten when
// net/http follows the attempt before it with another method. It does that
// only after a 301, 302 or 303, which shows nothing of the write just sent,
// so that write may have run.
func (n *attempts) arrive(rewritten bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.tr.write.ok && !n.tr.afterWrite && rewritten {
		n.tr.write.outcome = OutcomeUnknown
	}
	if n.tr.write.ok && !n.tr.afterWrite {
		n.tr.followed = lessSure(n.tr.followed, n.tr.write.outcome)
	}
	n.tr.afterWrite = n.tr.write.ok
}

// admitted marks an attempt of the call granted; n may be nil.
func (n *attempts) admitted() {
	if n == nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.tr.granted = true
}

// stopError is an attempt's own context's error that the gate answered at
// admission, before the attempt was sent; it unwraps to that error.
type stopError struct{ err error }

func (e *stopError) Error() string { return e.err.Error() }
func (e *stopError) Unwrap() error { return e.err }

// Timeout reports a deadline, for net/http's *url.Error.
func (e *stopError) Timeout() bool { return errors.Is(e.err, context.DeadlineExceeded) }

// stopOf is err, the gate's answer to an attempt on ctx, marked as the gate's
// stop when it is ctx's own error.
func stopOf(ctx context.Context, err error) error {
	if cerr := ctx.Err(); cerr != nil && errors.Is(err, cerr) {
		return &stopError{err: err}
	}
	return err
}

// isStop reports err the gate's stop of an attempt, through single wraps
// only, so an error joined with one keeps its own lesson.
func isStop(err error) bool {
	for ; err != nil; err = errors.Unwrap(err) {
		if _, ok := err.(*stopError); ok { //nolint:errorlint // the loop walks each single wrap; a join is skipped on purpose
			return true
		}
	}
	return false
}

// met is what an attempt sent on pool met, and its status error for a
// non-2xx. A 2xx may have run, since only fn reads whether the upstream
// applied it; so may a status httpclient retries other than 429; any other
// status did not, and no answer is told by its cause as OutcomeOf tells it.
// A 429 teaches a limit on pool with its Retry-After and a retried status a
// Transient answer, both unattributed.
func met(pool string, resp *http.Response, err error) (sent, *httpclient.StatusError) {
	a := sent{ok: true, outcome: OutcomeRefused}
	if err != nil {
		a.cause = httpclient.CauseOf(err)
		if !unsent(a.cause) {
			a.outcome = OutcomeUnknown
		}
		return a, nil
	}
	a.answered, a.at = true, time.Now()
	se, failed := errors.AsType[*httpclient.StatusError](httpclient.CheckStatus(resp))
	switch {
	case !failed:
		a.outcome = OutcomeUnknown
	case errors.Is(se, httpclient.ErrRateLimited):
		a.lesson = Answer{Kind: Limited, Status: se.Code, RetryAfter: se.RetryAfter(), Pool: pool}
	case se.IsTransient():
		a.outcome = OutcomeUnknown
		a.lesson = Answer{Kind: Transient, Status: se.Code}
	}
	return a, se
}

// add records a, a write when write is set.
func (n *attempts) add(write bool, a *sent) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.tr.last = *a
	if write {
		n.tr.write, n.tr.afterWrite = *a, false
	}
}

func (n *attempts) trail() trail {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.tr
}

// classOf is the class of the call ctx runs under, 0 outside any call.
func classOf(ctx context.Context) Class {
	c, _ := ctx.Value(classKey).(Class)
	return c
}

// Call admits a call of class c, runs fn and learns from its error, by the
// rules of docs/admission-and-learning.md. A ctx that ended before fn ran
// answers its own error, and a refusal, with fn never run, is a
// *RefusedError. When ctx ended and fn failed, Call returns ctx's error and
// learns only a limit. A Deferred answer is an upstream_reserve
// *RefusedError wrapping fn's error; any other error is fn's own. fn must
// not call its own gate: a nested Call takes a second slot, and its attempts
// are not the outer call's.
func (b *Binding) Call(ctx context.Context, c Class, fn func(context.Context) error) error {
	end, err := b.run(ctx, c, false, fn)
	b.g.observeCall(c, end.result, end.took)
	return err
}

// callEnd is how one call ended: its Observer result, fn's time, the answer
// learned from fn's error, whether fn ran, whether fn's error is the gate's
// stop of an attempt, and what the gate saw of it.
type callEnd struct {
	result string
	answer Answer
	trail  trail
	took   time.Duration
	ran    bool
	stop   bool
}

// run admits, waits and runs fn on ctx, under Act's contract when act is
// set.
func (b *Binding) run(ctx context.Context, c Class, act bool, fn func(context.Context) error) (callEnd, error) {
	if c < Person || c > Held {
		return callEnd{result: resultError}, errClass
	}
	if _, _, err := b.admit(ctx, c, false, nil); err != nil {
		return callEnd{result: refusalResult(err)}, err
	}
	var paced *starter
	if c == Background {
		var err error
		if paced, err = b.g.queueStart(ctx, ctx.Value(priorityKey) != nil); err != nil {
			return callEnd{result: refusalResult(err)}, err
		}
		defer b.g.leaveStart(paced)
	}
	cfg, run, err := b.admitSlot(ctx, c, paced)
	if err != nil {
		return callEnd{result: refusalResult(err)}, err
	}
	if c != Held {
		defer b.g.slots.release()
	}
	var end callEnd
	// Deferred, so a fn that panics still hands its trial on.
	defer func() { b.g.endTrial(run, end.answer, end.result == resultOK) }()
	if act {
		if cerr := ctx.Err(); cerr != nil {
			b.g.giveBack(paced)
			end.result = resultCanceled
			return end, cerr
		}
		var cancel context.CancelFunc
		ctx, cancel = sendContext(ctx)
		defer cancel()
	}
	seen := callOf(b.g, b, &cfg, act)
	start := time.Now()
	err = fn(context.WithValue(context.WithValue(ctx, classKey, c), sentKey, seen))
	end = callEnd{took: time.Since(start), ran: true, trail: seen.trail(), stop: isStop(err)}
	end.result, end.answer, err = b.g.learn(ctx, b, &cfg, err, &end.trail.last)
	return end, err
}

// errRepace is a final admission that found its Background start not due:
// the call gives its slot back and paces again.
var errRepace = errors.New("callgate: the start is not due")

// admitSlot takes a slot, but for a Held call, and admits the call again,
// since the waits may have outlived a hold or a release made meanwhile.
func (b *Binding) admitSlot(ctx context.Context, c Class, paced *starter) (Config, bool, error) {
	for {
		if c != Held {
			if err := b.g.takeSlot(ctx, c, paced); err != nil {
				return Config{}, false, b.g.stopped(err)
			}
		}
		cfg, run, err := b.admit(ctx, c, true, paced)
		if err == nil {
			return cfg, run, nil
		}
		if c != Held {
			b.g.slots.release()
		}
		if !errors.Is(err, errRepace) {
			return Config{}, false, err
		}
	}
}

// admit is the admission rules, the record check included,
// waiting while another call's trial runs. It returns the Config the call
// runs under and, when take is set, whether it runs the trial; then a
// Background call's paced start is taken too, or errRepace when not due.
func (b *Binding) admit(ctx context.Context, c Class, take bool, paced *starter) (Config, bool, error) {
	for {
		switch err := b.checkRecord(ctx); {
		case errors.Is(err, errUnchecked):
			return Config{}, false, b.g.busy(ctx)
		case err != nil:
			return Config{}, false, err
		}
		cfg, wait, run, err := b.admitOnce(ctx, c, take, paced)
		if err != nil || wait == nil {
			return cfg, run, err
		}
		if err := b.g.waitTrial(ctx, wait); err != nil {
			return Config{}, false, b.g.stopped(err)
		}
	}
}

func (b *Binding) admitOnce(ctx context.Context, c Class, take bool, paced *starter) (cfg Config, wait <-chan struct{}, run bool, err error) {
	g := b.g
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	// The group lookup comes first, so ctx is read under the g.mu hold that
	// takes the trial and the paced start: a start taken for a caller already
	// gone would space the next call from a send that never happens.
	whole := g.wholeHold(now)
	if refusal := g.ended(ctx, b.released.Load()); refusal != nil {
		return Config{}, nil, false, refusal
	}
	cred := g.credential(b.key)
	if wait, err = b.credentialAdmits(cred); wait != nil || err != nil {
		return Config{}, wait, false, err
	}
	if whole.After(now) {
		return Config{}, nil, false, g.refuse(CodeHeld, whole)
	}
	if cred.authUntil.After(now) {
		return Config{}, nil, false, g.refuse(CodeCredentialWait, cred.authUntil)
	}
	if c == Background {
		if g.cool.until.After(now) {
			return Config{}, nil, false, g.refuse(CodeCooling, g.cool.until)
		}
		if until, capped := g.paced(now); capped {
			return Config{}, nil, false, g.refuse(CodePaced, until)
		}
	}
	if paced != nil && !g.startDue(paced) {
		return Config{}, nil, false, errRepace
	}
	if wait, run = g.gateTrials(now, take); wait != nil {
		return Config{}, wait, false, nil
	}
	if paced != nil {
		g.begin(paced, now)
	}
	return g.cfg, nil, run, nil
}

// credentialAdmits refuses a disabled credential, stored or not, and asks
// for the record check again when cred was evicted since it ran; g.mu is
// held.
func (b *Binding) credentialAdmits(cred *credState) (<-chan struct{}, error) {
	g := b.g
	if !cred.checked && !b.credential.IsZero() {
		return recheck, nil
	}
	if cred.disabled || g.unstored[b.key] != nil {
		return nil, g.refuse(CodeCredentialDisabled, time.Time{})
	}
	return nil, nil
}

// refuse is the gate's refusal of code until until.
func (g *Gate) refuse(code errcode.Code, until time.Time) error {
	return &RefusedError{Code: code, Service: g.service, Until: until}
}

// learn turns fn's error into the call's result, its answer and at most one
// transition. A fn cut by ctx's end teaches only a limit (canceledEnd), and
// so does one whose ctx ends in Budget or while it waits to apply a lesson.
// last is the attempt the gate sent last in the call.
func (g *Gate) learn(ctx context.Context, b *Binding, cfg *Config, err error, last *sent) (string, Answer, error) {
	if err == nil {
		if b.live() {
			g.mu.Lock()
			g.succeeded(b.key)
			g.unlock()
		}
		return resultOK, Answer{}, nil
	}
	a, learns := cfg.lesson(err, last)
	if a.Kind == Limited {
		// The upstream's limit is the service's, so a released binding's
		// or a cancelled caller's answer still holds it.
		g.limit(a, last)
	}
	switch {
	case ctx.Err() != nil:
		return canceledEnd(ctx, err, a)
	case !learns:
		return refusalResult(err), Answer{}, err
	}
	switch a.Kind {
	case Deferred:
		until := reserveEnd(cfg, a.Pool)
		if ctx.Err() != nil {
			return canceledEnd(ctx, err, a)
		}
		return "deferred", a, &RefusedError{Code: CodeReserve, Service: cfg.Service, Until: until, Err: cause(err)}
	case Refused, Transient:
		if !g.teach(ctx, b, a) {
			return canceledEnd(ctx, err, a)
		}
	case OK, Limited:
		// OK changes no state, and g.limit above learned Limited.
	}
	if isStop(err) {
		return resultCanceled, a, err
	}
	return kindResult(a.Kind), a, err
}

// canceledEnd is the end of a call whose ctx ended before its lesson
// applied: ctx's error, with a Transient answer since what it sent may have
// run, unless err is the gate's stop of an attempt, when a, learned from the
// attempts sent before it, stands.
func canceledEnd(ctx context.Context, err error, a Answer) (string, Answer, error) {
	if !isStop(err) {
		a = Answer{Kind: Transient, Cause: httpclient.CauseOf(ctx.Err())}
	}
	return resultCanceled, a, ctx.Err()
}

// teach applies a, a Refused or Transient answer, for a live b, then writes
// the disable record it needs; false when ctx ended while it waited for
// g.mu, which applies nothing.
func (g *Gate) teach(ctx context.Context, b *Binding, a Answer) bool {
	var s *disableSave
	g.mu.Lock()
	if ctx.Err() != nil {
		g.mu.Unlock()
		return false
	}
	if b.live() {
		if a.Kind == Transient {
			g.transient(a)
		} else if !b.credential.IsZero() {
			s = g.refused(b, a)
		}
	}
	g.unlock()
	if s != nil {
		g.save(ctx, s)
	}
	return true
}

// lesson is the answer a call learns from fn's error, false for nothing. A
// refusal from the gate, or the end of an attempt it stopped unsent, teaches
// nothing itself, and the attempt sent before it, which fn never saw, is
// learned from what it met; no answer may have run.
func (c *Config) lesson(err error, last *sent) (Answer, bool) {
	if _, ok := refusalIn(err); !ok && !isStop(err) {
		return c.answer(err), true
	}
	switch {
	case !last.ok:
		return Answer{}, false
	case last.answered:
		return last.lesson, last.lesson.Kind != 0
	}
	return Answer{Kind: Transient, Unsure: true, Cause: last.cause}, true
}

// answer classifies err. An error past fn's own deadline under a live caller
// is Transient unless the classifier reads a limit in it, as in a decoded
// quota error joined with the deadline.
func (c *Config) answer(err error) Answer {
	a := c.Classify(err)
	if a.Kind != Limited && errors.Is(err, context.DeadlineExceeded) {
		return Answer{Kind: Transient, Cause: httpclient.CauseTimeout}
	}
	return a
}

// reserveEnd is the end Budget gives pool, zero when it names none.
func reserveEnd(cfg *Config, pool string) time.Time {
	for _, p := range budgetOf(cfg.Budget) {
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
	case OK:
		return resultError
	}
	return resultError
}

// refusalResult names a call that never ran.
func refusalResult(err error) string {
	if re, ok := refusalIn(err); ok {
		return string(re.Code)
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
	if observe != nil {
		g.observe(func() { observe(g.name, c, result, took) })
	}
}

// live reports whether b's answers still teach its gate: b is not released
// and the gate is in its Set. Read under g.mu, so a gate leaving its Set
// meets no record written after its own delete.
func (b *Binding) live() bool { return !b.released.Load() && b.g.left() == nil }

// stopped is err from a wait, the gate_removed refusal when the gate left
// its Set during it.
func (g *Gate) stopped(err error) error {
	if errors.Is(err, errLeft) {
		return g.leftRefusal(false)
	}
	return err
}

// ended is the answer every admission gives first: ctx's error once ctx has
// ended, then the refusal of a released binding or a gate out of its Set.
func (g *Gate) ended(ctx context.Context, released bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return g.leftRefusal(released)
}

// leftRefusal is the refusal of a call or attempt on a released binding or a
// gate that left its Set, nil for neither.
func (g *Gate) leftRefusal(released bool) error {
	if released {
		return &RefusedError{Code: CodeBindingReleased, Service: g.service, Err: ErrReleased}
	}
	if gone := g.left(); gone != nil {
		return &RefusedError{Code: CodeGateRemoved, Service: g.service, Err: gone}
	}
	return nil
}
