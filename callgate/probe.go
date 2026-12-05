package callgate

import (
	"context"
	"errors"
	"time"

	"github.com/cplieger/go/masked"
)

// Probe runs fn, the connection test of credential, as a Person call in the
// slots, neither taking nor waiting for the trial. Only a whole-service or
// group hold refuses it; Wrap still refuses fn's attempt on a held pool, or
// one naming no pool while a pool is held. Of its failures it learns only a
// Limited answer. A pass ends the credential's wait and a cooldown, resets its
// count and deletes the records naming it (cleared true). A failed fn, or a
// record that cannot be read, checked or deleted, returns that error and
// clears nothing.
func (g *Gate) Probe(ctx context.Context, credential masked.Secret, fn func(context.Context) error) (cleared bool, err error) {
	result, took := resultError, time.Duration(0)
	defer func() { g.observeCall(Person, result, took) }()
	err = g.admitProbe()
	if err == nil {
		err = g.slots.acquire(ctx, true)
		if err != nil {
			err = g.stopped(err)
			result = refusalResult(err)
			return false, err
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
	g.mu.Lock()
	defer g.unlock()
	if err := g.leftRefusal(g.cfg.Service, false); err != nil {
		return err
	}
	now := time.Now()
	if until := g.wholeHold(now); until.After(now) {
		return g.refuse(CodeHeld, until)
	}
	return nil
}
