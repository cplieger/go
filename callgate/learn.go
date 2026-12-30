package callgate

import (
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/cplieger/go/httpclient/v2"
)

const (
	maxAuthFailures = 3
	// curveFirst and curveMax bound the curve a hold with no stated end and
	// a cooldown follow, doubling per repeat. GitHub asks for at least a
	// minute after a limit with no stated end:
	// https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api
	curveFirst = time.Minute
	curveMax   = 15 * time.Minute
	// coolThreshold Transient failures inside coolWindow, with no success between
	// them, start a cooldown.
	coolThreshold = 5
	coolWindow    = 10 * time.Minute
)

// authCooldowns[n-1] is the wait after the nth refusal in a row.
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
	default:
		if c.status != 0 {
			return service + " answered " + strconv.Itoa(c.status)
		}
		return service + " failed"
	}
}

// succeeded is a success under key: the upstream answered, so the
// credential's count, the failures counted towards a cooldown, the cooldown and
// both curves start over, and the gate
// owes no trial read unless a curve hold another call started still runs;
// g.mu is held.
func (g *Gate) succeeded(key [32]byte) {
	if c := g.lookup(key); c != nil {
		c.failures = 0
	}
	g.cool.until, g.cool.step, g.cool.window = time.Time{}, 0, g.cool.window[:0]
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
// another member drew inside the minute holds the group too, unless a is not
// fresh: a limit an attempt's own hold already counted; g.mu is held.
func (g *Gate) hold(a Answer, fresh bool) {
	now := time.Now()
	if a.Scope == ScopeGroup && g.group != nil {
		g.moveGroup(g.group.hold(a, now))
		g.publish(now)
		return
	}
	secondary := a.Pool == "" || a.Scope == ScopeGroup
	pool, end := g.holdEnd(a, secondary, now)
	maps.DeleteFunc(g.holds, func(_ string, u time.Time) bool { return !u.After(now) })
	if end.After(g.holds[pool]) {
		g.holds[pool] = end
	}
	if fresh && secondary && a.Scope == ScopeGate && g.group != nil && g.left() == nil {
		if h, held := g.group.corroborate(g, a, now); held {
			g.moveGroup(h)
		}
	}
	g.publish(now)
}

// holdNow is hold for a caller not holding g.mu.
func (g *Gate) holdNow(a Answer) {
	g.mu.Lock()
	g.hold(a, true)
	g.unlock()
}

// holdPool holds pool alone for the curve's current step, neither stepping
// the curve nor owing a trial, and returns the pool's hold end: an attempt's
// limit with no stated end, which the call's own answer may still widen or
// end sooner when it returns; g.mu is held.
func (g *Gate) holdPool(pool string) time.Time {
	now := time.Now()
	maps.DeleteFunc(g.holds, func(_ string, u time.Time) bool { return !u.After(now) })
	if end := now.Add(curve(g.holdStep)); end.After(g.holds[pool]) {
		g.holds[pool] = end
	}
	g.publish(now)
	return g.holds[pool]
}

// limit holds a, the Limited answer a call ended on after last, its last
// attempt, so one refusal holds once. When last's status held at headers
// with a's pool and scope, an answer with no stated end adds nothing to a
// full hold and widens a provisional one; one with a stated end counts a
// Retry-After from last's arrival, replaces a provisional hold no other
// answer moved, and holds only until an end still ahead.
func (g *Gate) limit(a Answer, last *sent) {
	if !last.held || a.Pool != last.lesson.Pool || a.Scope != last.lesson.Scope {
		g.holdNow(a)
		return
	}
	g.mu.Lock()
	defer g.unlock()
	now := time.Now()
	if _, stated := statedEnd(a, now); !stated {
		if !last.provisional.IsZero() {
			g.hold(a, false)
		}
		return
	}
	if a.RetryAfter > 0 {
		a.Reset, a.RetryAfter = last.at.Add(a.RetryAfter), 0
	}
	if pool := a.Pool; !last.provisional.IsZero() && g.holds[pool].Equal(last.provisional) {
		delete(g.holds, pool)
		g.publish(now)
	}
	if a.Reset.After(now) {
		g.hold(a, false)
	}
}

// holdEnd is the pool a holds and the hold's end. One with no stated end
// holds the whole service on the curve and owes a trial, or, meeting a
// running whole-service hold, owes the trial at that hold's end; a
// whole-service stated end owes none unless a curve hold runs past it;
// g.mu is held.
func (g *Gate) holdEnd(a Answer, secondary bool, now time.Time) (string, time.Time) {
	pool := a.Pool
	if secondary {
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
// the save a disable needs; g.mu is held. One of a call that began before the last
// wait ended counts for nothing: calls refused side by side are one refusal, however
// late each ends.
func (g *Gate) refused(b *Binding, a Answer, began time.Time) *disableSave {
	c := g.credential(b.key)
	now := time.Now()
	if began.Before(c.fresh) {
		return nil
	}
	n := c.failures + 1
	var s *disableSave
	if n < maxAuthFailures {
		c.failures, c.authUntil, c.waitStatus = n, now.Add(authCooldowns[n-1]), a.Status
		c.fresh = c.authUntil
	} else {
		s = g.disable(b, c, disableCause{DisableRepeated, a.Status})
	}
	g.publish(now)
	return s
}

// disableCause is why a credential went off and the status of the answer
// that turned it off: a Record's Reason and Status. The upstream's text never
// reaches it.
type disableCause struct {
	reason DisableReason
	status int
}

// text is c as State.Reason words it.
func (c disableCause) text() string {
	what := "the credential was disabled"
	if c.reason == DisableRepeated {
		what = "the credential was refused " + strconv.Itoa(maxAuthFailures) + " times"
	}
	if c.status != 0 {
		what += ": answered " + strconv.Itoa(c.status)
	}
	return what
}
