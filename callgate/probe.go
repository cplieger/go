package callgate

import (
	"context"
	"time"

	"github.com/cplieger/go/masked"
)

// Probe runs fn, the connection test of credential, as a Person call in the
// slots, neither taking nor waiting for the trial. Only a whole-service or
// group hold refuses it; the gate still refuses fn's attempt on a held pool, or
// one naming no pool while a pool is held. Of its failures it learns only a
// Limited answer. A pass ends the credential's wait and a cooldown, resets its
// count and deletes the records naming it (cleared true). A failed fn, or a
// record that cannot be read, checked or deleted, returns that error and
// clears nothing.
func (g *Gate) Probe(ctx context.Context, credential masked.Secret, fn func(context.Context) error) (cleared bool, err error) {
	result, took := resultError, time.Duration(0)
	defer func() { g.observeCall(Person, result, took) }()
	err = g.admitProbe(ctx)
	if err == nil {
		err = g.slots.acquire(ctx, true)
		if err != nil {
			err = g.stopped(err)
			result = refusalResult(err)
			return false, err
		}
		defer g.slots.release()
		err = g.admitProbe(ctx)
	}
	if err != nil {
		result = refusalResult(err)
		return false, err
	}
	cfg := g.config()
	seen := callOf(g, nil, &cfg, false)
	start := time.Now()
	err = fn(context.WithValue(context.WithValue(ctx, classKey, Person), sentKey, seen))
	took = time.Since(start)
	if err == nil {
		result = resultOK
		return g.clearRecord(ctx, &cfg, credential)
	}
	re, refused := refusalIn(err)
	var a Answer
	if !refused {
		a = cfg.answer(err)
	}
	if a.Kind == Limited {
		tr := seen.trail()
		g.limit(a, &tr.last)
	}
	switch {
	case ctx.Err() != nil:
		result = resultCanceled
		return false, ctx.Err()
	case refused:
		result = string(re.Code)
		return false, err
	}
	result = kindResult(a.Kind)
	return false, err
}

// admitProbe is Probe's admission, ctx's end first, under g.mu.
func (g *Gate) admitProbe(ctx context.Context) error {
	g.mu.Lock()
	defer g.unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := g.leftRefusal(g.cfg.Service, false); err != nil {
		return err
	}
	now := time.Now()
	if until := g.wholeHold(now); until.After(now) {
		return g.refuse(CodeHeld, until)
	}
	return nil
}
