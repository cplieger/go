package callgate

import (
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/cplieger/go/httpclient"
)

const (
	maxAuthFailures = 3
	// curveFirst and curveMax bound the curve a hold with no stated end and
	// a cooldown follow, doubling per repeat. GitHub asks for at least a
	// minute after a limit with no stated end:
	// https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api
	curveFirst = time.Minute
	curveMax   = 15 * time.Minute
	maxHold    = 24 * time.Hour
	// coolThreshold Transient failures inside coolWindow start a cooldown.
	coolThreshold = 5
	coolWindow    = 10 * time.Minute
)

// authCooldowns[n-1] is the wait after the nth unattributed refusal.
var authCooldowns = [maxAuthFailures - 1]time.Duration{5 * time.Minute, 30 * time.Minute}

// curve is the step'th wait on the curve.
func curve(step int) time.Duration {
	d := curveFirst
	for range step {
		if d >= curveMax {
			break
		}
		d *= 2
	}
	return min(d, curveMax)
}

type cooling struct {
	until  time.Time
	window []time.Time
	step   int
	status int
	cause  httpclient.Cause
}

// reason names the last Transient failure's cause.
func (c *cooling) reason(service string) string {
	switch c.cause {
	case httpclient.CauseDNS:
		return service + " does not resolve"
	case httpclient.CauseRefused:
		return service + " refused the connection"
	case httpclient.CauseTLS:
		return service + " failed the TLS handshake"
	case httpclient.CauseReset:
		return service + " reset the connection"
	case httpclient.CauseTimeout:
		return service + " timed out"
	case httpclient.CauseTooLarge:
		return service + " sent a body over the limit"
	}
	if c.status != 0 {
		return service + " answered " + strconv.Itoa(c.status)
	}
	return service + " failed"
}

// succeeded is a success under key: the upstream answered, so the
// credential's count, the cooldown and both curves start over, and the gate
// owes no trial read unless a curve hold another call started still runs;
// g.mu is held.
func (g *Gate) succeeded(key [32]byte) {
	if c := g.lookup(key); c != nil {
		c.failures = 0
	}
	g.cool.until, g.cool.step = time.Time{}, 0
	g.holdStep = 0
	now := time.Now()
	if !g.trial.after.After(now) {
		g.trial.after = time.Time{}
	}
	g.publish(now)
}

// hold is a Limited answer: it holds the pool the answer names until the end
// it states, else the whole gate until that end or on the curve. A ScopeGroup
// answer holds the gate's group instead, and a secondary (no Pool) that
// another member drew inside the minute holds the group too; g.mu is held.
func (g *Gate) hold(cfg *Config, a Answer) {
	now := time.Now()
	if a.Scope == ScopeGroup && g.group != nil {
		g.moveGroup(g.group.hold(a, now, g.logger, g.name))
		g.publish(now)
		return
	}
	secondary := a.Pool == "" || a.Scope == ScopeGroup
	pool, end := g.holdEnd(cfg, a, secondary, now)
	maps.DeleteFunc(g.holds, func(_ string, u time.Time) bool { return !u.After(now) })
	if end.After(g.holds[pool]) {
		g.holds[pool] = end
	}
	if secondary && a.Scope == ScopeGate && g.group != nil && g.left() == nil {
		if h, held := g.group.corroborate(g, a, now, g.logger); held {
			g.moveGroup(h)
		}
	}
	g.publish(now)
}

// holdEnd is the pool a holds and the hold's end. One with no stated end
// holds the whole service on the curve and owes a trial, or, meeting a
// running whole-service hold, owes the trial at that hold's end; a
// whole-service stated end owes none unless a curve hold runs past it;
// g.mu is held.
func (g *Gate) holdEnd(cfg *Config, a Answer, secondary bool, now time.Time) (string, time.Time) {
	pool := a.Pool
	if secondary || cfg.PoolOf == nil {
		// With no PoolOf no attempt names a pool, so only a whole-service
		// hold refuses.
		pool = ""
	}
	end, stated := statedEnd(a, now)
	switch {
	case !stated && g.holds[""].After(now):
		// A burst's later answers meet the hold its first one started; a
		// stated one owed no trial, but this answer named no end.
		if g.trial.after.Before(g.holds[""]) {
			g.trial.after = g.holds[""]
		}
	case !stated:
		pool, end = "", now.Add(curve(g.holdStep))
		g.holdStep++
		g.trial.after = end
	}
	end = capHold(end, now, g.logger, g.name)
	if stated && pool == "" && !end.Before(g.trial.after) {
		g.trial.after = time.Time{}
	}
	return pool, end
}

// statedEnd is the end a Limited answer states: its RetryAfter, else its
// Reset when later than now.
func statedEnd(a Answer, now time.Time) (time.Time, bool) {
	switch {
	case a.RetryAfter > 0:
		return now.Add(a.RetryAfter), true
	case a.Reset.After(now):
		return a.Reset, true
	}
	return time.Time{}, false
}

// capHold cuts end to maxHold from now, logging the cut, since an end that
// far out is more likely a misread answer than a real limit.
func capHold(end, now time.Time, logger *slog.Logger, gate string) time.Time {
	if limit := now.Add(maxHold); end.After(limit) {
		logger.Warn("callgate: a hold past 24 hours was cut to 24 hours", "gate", gate, "until", end)
		return limit
	}
	return end
}

// latestHold is the running hold that ends last, zero when none runs.
func (g *Gate) latestHold(now time.Time) (pool string, until time.Time) {
	for p, u := range g.holds {
		if u.After(now) && (u.After(until) || u.Equal(until) && p == "") {
			pool, until = p, u
		}
	}
	return pool, until
}

// heldFor is the end of the hold that refuses an attempt on pool: the whole
// service's, the pool's own, and for an attempt naming no pool any pool's,
// since the gate cannot tell it draws elsewhere.
func (g *Gate) heldFor(pool string, now time.Time) (time.Time, bool) {
	until := g.wholeHold(now)
	if pool == "" {
		if _, u := g.latestHold(now); u.After(until) {
			until = u
		}
	} else if u := g.holds[pool]; u.After(until) {
		until = u
	}
	return until, until.After(now)
}

// transient is a Transient answer for a live binding under a live caller;
// g.mu is held.
func (g *Gate) transient(a Answer) {
	now := time.Now()
	c := &g.cool
	c.window = slices.DeleteFunc(c.window, func(t time.Time) bool { return now.Sub(t) >= coolWindow })
	c.window = append(c.window, now)
	c.cause, c.status = a.Cause, a.Status
	if len(c.window) >= coolThreshold {
		if until := now.Add(curve(c.step)); until.After(c.until) {
			c.until = until
		}
		c.step++
		c.window = c.window[:0]
	}
	g.publish(now)
}

// refused is a Refused answer for a live binding's credential, returning
// the save a disable needs; g.mu is held.
func (g *Gate) refused(b *Binding, a Answer) *disableSave {
	c := g.credential(b.key)
	now := time.Now()
	n := c.failures + 1
	var s *disableSave
	switch {
	case a.Attributed:
		s = g.disable(b, c, refusalReason("refused", a))
	case n < maxAuthFailures:
		c.failures, c.authUntil = n, now.Add(authCooldowns[n-1])
	default:
		s = g.disable(b, c, refusalReason("refused "+strconv.Itoa(maxAuthFailures)+" times", a))
	}
	g.publish(now)
	return s
}

// refusalReason is a record's Reason, built from the answer's status alone:
// the upstream's text never reaches the record.
func refusalReason(what string, a Answer) string {
	if a.Status != 0 {
		what += ": answered " + strconv.Itoa(a.Status)
	}
	return what
}
