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
	cfg, err := g.admitProbe(ctx)
	if err == nil {
		if err = g.slots.acquire(ctx, true); err == nil {
			defer g.slots.release()
			cfg, err = g.admitProbe(ctx)
		} else {
			err = g.stopped(err)
		}
	}
	if err != nil {
		result = refusalResult(err)
		return false, err
	}
	seen := callOf(g, nil, &cfg, false)
	start := time.Now()
	err = fn(context.WithValue(context.WithValue(ctx, classKey, Person), sentKey, seen))
	took = time.Since(start)
	if err == nil {
		cleared, err = g.clearRecord(ctx, &cfg, credential)
		switch cerr := ctx.Err(); {
		case err == nil:
			result = resultOK
		case cerr != nil && err == cerr: //nolint:errorlint // identity: clearRecord's own exits return ctx.Err() itself
			result = resultCanceled
		}
		return cleared, err
	}
	re, refused := refusalIn(err)
	tr := seen.trail()
	a, _ := cfg.lesson(err, &tr.last)
	if a.Kind == Limited {
		if !refused {
			// Headers recorded while Classify ran anchor its limit.
			tr = seen.trail()
		}
		g.limit(a, &tr.last)
	}
	switch {
	case ctx.Err() != nil:
		result = resultCanceled
		return false, ctx.Err()
	case refused:
		result = string(re.Code)
	default:
		result = kindResult(a.Kind)
	}
	return false, err
}

// admitProbe is Probe's admission under g.mu, ctx's end first after the
// group lookup, and the Config fn runs under.
func (g *Gate) admitProbe(ctx context.Context) (Config, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	whole := g.wholeHold(now)
	if err := g.ended(ctx, false); err != nil {
		return Config{}, err
	}
	if whole.After(now) {
		return Config{}, g.refuse(CodeHeld, whole)
	}
	return g.cfg, nil
}
