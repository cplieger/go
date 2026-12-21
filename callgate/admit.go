package callgate

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"
)

// Attempt is one attempt a client library's attempt hook reports: Pool is
// the pool it draws on, "" for none, and Known false when the app cannot
// tell whether it writes.
type Attempt struct {
	Pool         string
	Write, Known bool
}

// Admitted is an attempt Admit let through, which Done completes.
type Admitted struct {
	start    time.Time
	g        *Gate
	seen     *attempts
	classify func(error) Answer
	pool     string
	once     sync.Once
	heard    sync.Once
	write    bool
}

// errNoAnswer is a dispatched attempt Done was told no status for.
var errNoAnswer = errors.New("callgate: the attempt met no answer")

// Admit admits one attempt a client library's hook is about to send, for a
// client the gate's Wrap cannot carry. It answers ctx's error once ctx has
// ended, before any refusal (docs/admission-and-learning.md). It refuses
// with a *RefusedError on a left gate or a released binding, inside Act one
// of unknown write fact, one on a held pool or, for a Background call, past
// its pool's time cap, and a write the WriteCap refuses, by Attempt's fact,
// never WriteCap.Mutates. On either error the attempt must not be sent. A
// counted write is committed before Admit answers. A call's class rides ctx. The client must
// not retry: the gate's hold is the retry policy.
func (g *Gate) Admit(ctx context.Context, a Attempt) (*Admitted, error) {
	cfg := g.config()
	seen := g.attemptsOf(ctx)
	if seen != nil {
		seen.arrive(false)
	}
	return g.admit(ctx, &cfg, seen, a, a.Write || !a.Known, "")
}

// Headers reports the attempt's answer once its status and headers arrive,
// before its body is read: a limit holds at once with its Retry-After, as
// Config.Classify documents. Done's status is then not read. Only the first
// Headers counts.
func (a *Admitted) Headers(status int, header http.Header) {
	a.heard.Do(func() { a.answered(&http.Response{StatusCode: status, Header: header}, nil) })
}

// Done completes the attempt once: a dispatched one adds its time since
// Admit to the time cap's window, and an attempt never dispatched adds
// nothing. Unless Headers reported it, status is its answer's, 0 for none:
// a limit holds at once, as Config.Classify documents, Act tells from it
// whether a write may have run, and a call that ends on a refusal learns
// from it. A second Done does nothing.
func (a *Admitted) Done(dispatched bool, status int) {
	a.once.Do(func() {
		if !dispatched {
			return
		}
		a.heard.Do(func() {
			if status == 0 {
				a.answered(nil, errNoAnswer)
			} else {
				a.answered(&http.Response{StatusCode: status, Header: http.Header{}}, nil)
			}
		})
		a.count()
	})
}

// count adds the attempt's time since Admit to the time cap's window.
func (a *Admitted) count() {
	a.g.count(a.pool, a.start)
}

// answered records what the attempt met for the call it runs under, and
// holds on a limit it met before anything else is sent, whether or not its
// call ever learns.
func (a *Admitted) answered(resp *http.Response, err error) {
	s, se := met(a.pool, resp, err)
	if se != nil {
		a.hear(&s, se)
	}
	if a.seen != nil {
		a.seen.add(a.write, &s)
	}
}

// hear classifies se, counted in g.classifying so that grant waits for it,
// and holds on the limit it reads in the same lock that ends the count,
// recording on s the hold set, which the call's own answer is reconciled
// with (Gate.limit).
func (a *Admitted) hear(s *sent, se error) {
	g := a.g
	g.mu.Lock()
	g.classifying++
	g.mu.Unlock()
	var l Answer
	classified := false
	defer func() {
		g.mu.Lock()
		if classified {
			a.hold(s, l)
		}
		g.classifying--
		if g.classifying == 0 {
			close(g.classified)
			g.classified = make(chan struct{})
		}
		g.unlock()
	}()
	l = a.classify(se)
	classified = true
}

// hold is hear's hold on l, the classifier's answer; g.mu is held.
func (a *Admitted) hold(s *sent, l Answer) {
	switch {
	case l.Kind == Limited:
		s.lesson = l
		a.g.hold(l, true)
	case s.lesson.Kind == Limited && s.lesson.Pool != "" && s.lesson.RetryAfter == 0:
		s.provisional = a.g.holdPool(s.lesson.Pool)
	case s.lesson.Kind == Limited:
		a.g.hold(s.lesson, true)
	default:
		return
	}
	s.held = true
}

// attemptsOf is the call ctx runs under on g, nil for none.
func (g *Gate) attemptsOf(ctx context.Context) *attempts {
	seen, _ := ctx.Value(sentKey).(*attempts)
	if seen != nil && seen.g != g {
		return nil
	}
	return seen
}

// admit is the rules per attempt in their order, seen being the call the
// attempt runs under, counts whether the write cap counts it and method its
// method for the log, "" for none.
func (g *Gate) admit(ctx context.Context, cfg *Config, seen *attempts, a Attempt, counts bool, method string) (*Admitted, error) {
	// Before the write cap's commit, so an ended attempt counts no write.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := g.leftRefusal(cfg.Service, seen.released()); err != nil {
		return nil, err
	}
	if seen != nil && seen.act && !a.Known {
		return nil, g.writeUnclassified(ctx, method)
	}
	if err := g.admitState(ctx, a.Pool); err != nil {
		return nil, err
	}
	if wc := cfg.WriteCap; wc != nil && counts {
		if err := g.commit(ctx, wc, cfg.Service); err != nil {
			return nil, err
		}
	}
	if err := g.grant(ctx, cfg.Service, seen, a.Pool); err != nil {
		return nil, err
	}
	classify := cfg.Classify
	if seen != nil {
		classify = seen.classify
	}
	return &Admitted{g: g, seen: seen, classify: classify, pool: a.Pool, write: a.Write, start: time.Now()}, nil
}

// grant is an attempt's last check, after the write cap's commit: under
// g.mu on every pass it answers ctx's end, then the gate's leaving or the
// binding's release, then waits out the header classifications already
// running and refuses the attempt on a hold any of them set. A send granted
// is not recalled, so a limit read after the grant reaches only later
// attempts.
func (g *Gate) grant(ctx context.Context, svc string, seen *attempts, pool string) error {
	for {
		g.mu.Lock()
		err := ctx.Err()
		if err == nil {
			err = g.leftRefusal(svc, seen.released())
		}
		if err != nil {
			g.mu.Unlock()
			return err
		}
		if g.classifying == 0 {
			until, held := g.heldFor(pool, time.Now())
			var err error
			if held {
				err = g.refuse(CodeHeld, until)
			}
			g.unlock()
			return err
		}
		wait := g.classified
		g.mu.Unlock()
		if err := waitFor(ctx, wait, g.stop); err != nil {
			return g.stopped(err)
		}
	}
}

// admitState is the rules per attempt that read the service's state.
func (g *Gate) admitState(ctx context.Context, pool string) error {
	g.mu.Lock()
	defer g.unlock()
	now := time.Now()
	if until, held := g.heldFor(pool, now); held {
		return g.refuse(CodeHeld, until)
	}
	if classOf(ctx) == Background {
		if until, capped := g.poolPaced(now, pool); capped {
			return g.refuse(CodePaced, until)
		}
	}
	return nil
}

// writeUnclassified logs and refuses an attempt inside Act whose write fact is
// unknown.
func (g *Gate) writeUnclassified(ctx context.Context, method string) error {
	g.mu.Lock()
	svc, name, logger := g.cfg.Service, g.name, g.logger
	g.mu.Unlock()
	attrs := []any{"gate", name}
	if method != "" {
		attrs = append(attrs, "method", method)
	}
	logger.ErrorContext(ctx, "callgate: an attempt inside Act was refused before it was sent: it may write, and whether it does is not known", attrs...)
	return &RefusedError{Code: CodeWriteUnclassified, Service: svc, Err: ErrWriteUnclassified}
}
