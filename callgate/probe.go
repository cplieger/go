package callgate

import (
	"context"
	"errors"
	"time"

	"github.com/cplieger/go/masked"
)

// Probe runs fn, the connection test of credential, as a Person call in the
// slots. A disable, a credential wait or a cooldown never refuses it; a
// whole-service hold does. It neither takes nor waits for the half-open
// trial owed after a curve hold. Of its failures it learns only a Limited
// answer.
// A pass is a success: it ends the credential's wait and resets its count,
// ends a cooldown, and deletes the records naming credential (cleared
// true), so a disabled credential comes back. A failed fn returns its
// error; a record that cannot be read, checked or deleted returns that
// error and clears nothing.
func (g *Gate) Probe(ctx context.Context, credential masked.Secret, fn func(context.Context) error) (cleared bool, err error) {
	result, took := resultError, time.Duration(0)
	defer func() { g.observeCall(Person, result, took) }()
	err = g.admitProbe()
	if err == nil {
		err = g.slots.acquire(ctx, true)
		if err != nil {
			result = resultCanceled
			return false, g.stopped(err)
		}
		defer g.slots.release()
		err = g.admitProbe()
	}
	if err != nil {
		result = refusalResult(err)
		return false, err
	}
	cfg := g.config()
	start := time.Now()
	err = fn(context.WithValue(ctx, classKey, Person))
	took = time.Since(start)
	switch {
	case err == nil:
		result = resultOK
		return g.clearRecord(ctx, &cfg, credential)
	case ctx.Err() != nil:
		result = resultCanceled
		return false, ctx.Err()
	}
	if re, ok := errors.AsType[*RefusedError](err); ok {
		result = string(re.Code)
		return false, err
	}
	a := cfg.answer(err)
	if a.Kind == Limited {
		g.mu.Lock()
		g.hold(&cfg, a)
		g.unlock()
	}
	result = kindResult(a.Kind)
	return false, err
}

func (g *Gate) admitProbe() error {
	if err := g.left(); err != nil {
		return err
	}
	g.mu.Lock()
	defer g.unlock()
	now := time.Now()
	if until := g.wholeHold(now); until.After(now) {
		return g.refuse(CodeHeld, until)
	}
	return nil
}
