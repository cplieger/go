package callgate

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/cplieger/go/core/errcode"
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

// attempts is what g saw of one call's attempts, which are judged by cfg, the Config
// the call was admitted under; b is nil under Probe, and act is set under Act, where
// every attempt that may write needs a known write fact.
type attempts struct {
	g    *Gate
	b    *Binding
	cfg  *Config
	tr   trail
	open int // attempts let through and not ended yet
	mu   sync.Mutex
	act  bool
	over bool // fn has returned
}

// callOf is the attempts of a call admitted under cfg on g with b.
func callOf(g *Gate, b *Binding, cfg *Config, act bool) *attempts {
	return &attempts{g: g, b: b, act: act, cfg: cfg}
}

// released reports n a call whose binding was released, false for none.
func (n *attempts) released() bool {
	return n != nil && n.b != nil && n.b.released.Load()
}

// trail is the attempts of a call: the last one sent, the last write let through,
// whether another attempt came to g after that write or was still under way beside it,
// the least sure outcome of the writes another attempt followed, and whether any
// attempt came and any was let through.
type trail struct {
	began       time.Time
	last, write sent
	followed    Outcome
	afterWrite  bool
	beside      bool
	came, let   bool
}

// heldBack reports that attempts came and none was let through, so nothing was sent.
func (t *trail) heldBack() bool { return t.came && !t.let }

// sent is one attempt the gate sent: as a write, whether it ran; answered tells
// a response, at its arrival, and what its status teaches, from no answer,
// whose cause is kept. held is a hold its status set at headers, and
// provisional that hold's end when it held its pool provisionally.
type sent struct {
	at          time.Time
	provisional time.Time
	lesson      Answer
	cause       httpclient.Cause
	status      int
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
	if rewritten && !n.tr.afterWrite {
		n.tr.write.outcome = OutcomeUnknown
	}
	n.tr.follow()
	n.tr.came = true
}

// follow keeps what is known of the last write when another attempt comes after it.
func (t *trail) follow() {
	if t.write.ok && !t.afterWrite {
		t.followed = lessSure(t.followed, t.write.outcome)
	}
	t.afterWrite = t.write.ok
}

// errActionOver answers an attempt that a goroutine of fn makes after fn returned, since
// Act has told by then whether the write ran.
var errActionOver = fmt.Errorf("callgate: the action has ended: %w", context.Canceled)

// begin records an attempt the gate lets through. A write may have run from here on:
// fn can return while it is still on its way.
func (n *attempts) begin(write bool) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.act && n.over {
		return errActionOver
	}
	// A write can have been let through since this attempt arrived.
	n.tr.follow()
	if write {
		n.tr.write, n.tr.afterWrite, n.tr.beside = sent{ok: true, outcome: OutcomeUnknown}, false, n.open > 0
	}
	n.open++
	n.tr.let = true
	return nil
}

// end takes an attempt out of those under way. dispatched is false for one its client
// never sent.
func (n *attempts) end(write, dispatched bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.open--
	if write && !dispatched {
		n.tr.write.outcome = OutcomeRefused
	}
}

// met is what an attempt sent on pool met, and its status error for a
// non-2xx. A 2xx may have run, since only fn reads whether the upstream
// applied it; so may a 301, 302 or 303, and a status httpclient retries other
// than 429; any other status did not, and without an answer [httpclient.Unsent]
// tells it.
// A 429 teaches a limit on pool with its Retry-After and a retried status a
// Transient answer, both unattributed.
func met(pool string, resp *http.Response, err error) (sent, *httpclient.StatusError) {
	a := sent{ok: true, outcome: OutcomeRefused}
	if err != nil {
		a.cause = httpclient.CauseOf(err)
		if !httpclient.Unsent(err) {
			a.outcome = OutcomeUnknown
		}
		return a, nil
	}
	a.answered, a.at, a.status = true, time.Now(), resp.StatusCode
	se, failed := errors.AsType[*httpclient.StatusError](httpclient.CheckStatus(resp))
	switch {
	case !failed, redirectsWrite(se.Code):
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
		n.tr.write = *a
	}
}

func (n *attempts) trail() trail {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.tr
}

// finish is the trail of a call whose fn has returned.
func (n *attempts) finish() trail {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.over = true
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

type callEnd struct {
	result string
	answer Answer
	// own is the verdict fn's error gave before ctx's end replaced it; Act
	// decides the write from it.
	own   verdict
	trail trail
	took  time.Duration
	ran   bool
}

type verdict struct {
	err    error
	result string
	answer Answer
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
	end = callEnd{took: time.Since(start), ran: true, trail: seen.finish()}
	end.trail.began = start
	v, own := b.g.learn(ctx, b, &cfg, err, &end.trail)
	end.result, end.answer, end.own = v.result, v.answer, own
	return end, v.err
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

// learn turns fn's error into the call's verdict and at most one
// transition. A call whose ctx it sees ended teaches only a limit and
// answers canceledEnd, unless a refusal or Transient lesson applied first.
// tr is what the gate saw of the call's attempts.
func (g *Gate) learn(ctx context.Context, b *Binding, cfg *Config, err error, tr *trail) (v, own verdict) {
	if err == nil {
		if b.live() {
			g.mu.Lock()
			g.succeeded(b.key)
			g.unlock()
		}
		return verdict{result: resultOK}, verdict{result: resultOK}
	}
	a, learns := cfg.lesson(err, tr)
	if a.Kind == Limited {
		// The upstream's limit is the service's, so a released binding's
		// or a cancelled caller's answer still holds it.
		g.limit(a, &tr.last)
	}
	own = verdict{result: kindResult(a.Kind), answer: a, err: err}
	switch {
	case !learns:
		own = verdict{result: refusalResult(err), err: err}
	case a.Kind == Deferred:
		re := &RefusedError{Code: CodeReserve, Service: cfg.Service, Err: cause(err)}
		if ctx.Err() == nil {
			re.Until = reserveEnd(cfg, a.Pool)
		}
		own.err = re
	case (a.Kind == Refused || a.Kind == Transient) && ctx.Err() == nil:
		if g.teach(ctx, b, a, tr.began) {
			// A lesson applied stands, however ctx ends after it.
			return own, own
		}
	}
	if cerr := ctx.Err(); cerr != nil {
		return canceledEnd(cerr, doubted(err, a)), own
	}
	return own, own
}

// canceledEnd is the verdict of a call whose ctx ended with err after fn
// ran: err, and a Transient answer, since what it sent may have run.
func canceledEnd(err error, unsure bool) verdict {
	return verdict{result: resultCanceled, answer: Answer{Kind: Transient, Cause: httpclient.CauseOf(err), Unsure: unsure}, err: err}
}

// doubted reports a's Unsure for err, never for a gate refusal: doubt
// learned from an earlier attempt belongs to that attempt.
func doubted(err error, a Answer) bool {
	_, gated := refusalIn(err)
	return a.Unsure && !gated
}

// teach applies a, a Refused or Transient answer of a call that began then, to b's gate, and reports
// false when it applied nothing: for a b that is not live, a Refused for b's
// zero credential, or a ctx read ended under g.mu, whose wait can outlast
// ctx. A disable applies in memory before any record write.
func (g *Gate) teach(ctx context.Context, b *Binding, a Answer, began time.Time) bool {
	var s *disableSave
	g.mu.Lock()
	if ctx.Err() != nil {
		g.mu.Unlock()
		return false
	}
	applied := b.live() && (a.Kind == Transient || !b.credential.IsZero())
	if applied {
		if a.Kind == Transient {
			g.transient(a)
		} else {
			s = g.refused(b, a, began)
		}
	}
	g.unlock()
	if s != nil {
		g.save(ctx, s)
	}
	return applied
}

// lesson is the answer a call learns from fn's error, false for nothing. A
// refusal from the gate teaches nothing itself: the call learns what the
// latest recorded attempt met, and one with no answer may have run. The end of an
// attempt's own time teaches nothing either while the gate has let none through.
func (c *Config) lesson(err error, tr *trail) (Answer, bool) {
	if _, refused := refusalIn(err); !refused {
		a := c.answer(err)
		if tr.heldBack() && ctxEnded(err) && a.Kind == Transient {
			return Answer{}, false
		}
		return a, true
	}
	switch last := &tr.last; {
	case !last.ok:
		return Answer{}, false
	case last.answered:
		return last.lesson, last.lesson.Kind != 0
	}
	return Answer{Kind: Transient, Unsure: true, Cause: tr.last.cause}, true
}

// answer classifies err. An error past fn's own deadline under a live caller
// is Transient unless the classifier reads a limit in it, as in a decoded
// quota error joined with the deadline.
func (c *Config) answer(err error) Answer {
	a := c.Classify(err)
	if a.Kind != Limited && errors.Is(err, context.DeadlineExceeded) {
		return Answer{Kind: Transient, Cause: httpclient.CauseTimeout, Unsure: a.Unsure}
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

func refusalResult(err error) string {
	if re, ok := refusalIn(err); ok {
		return string(re.Code)
	}
	if ctxEnded(err) {
		return resultCanceled
	}
	return resultError
}

func ctxEnded(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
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
