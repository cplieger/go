package callgate

import (
	"context"
	"time"
)

// trial is the half-open read owed once a hold with no stated end, the
// gate's own or its group's, has passed: one call goes first, and the rest wait for its answer, so a gate
// released by time alone never sends a flood into a limit that still holds.
type trial struct {
	after   time.Time     // the end of the hold it follows; zero when none is owed
	running chan struct{} // closed when the running trial's call ends
}

func (t *trial) due(now time.Time) bool { return !t.after.IsZero() && !now.Before(t.after) }

// gateTrials decides a call's place against the gate's trial: a channel to
// wait on while another call's trial runs, else whether this call takes the
// trial, only when take is set (its last admission). g.mu is held.
func (g *Gate) gateTrials(now time.Time, take bool) (wait <-chan struct{}, run bool) {
	t := &g.trial
	if !t.due(now) {
		return nil, false
	}
	if t.running != nil {
		return t.running, false
	}
	if take {
		t.running = make(chan struct{})
	}
	return nil, take
}

// endTrial ends the trial a call ran, with a its answer and ok its success.
// A call that got an answer releases the gate, and clears only the trial it
// followed: a limit with no stated end has already written the next one,
// and so has a hold another call, Probe or the group started meanwhile. A
// call that got no answer (Transient, Deferred, its caller left, a panic)
// hands the trial to the next call.
func (g *Gate) endTrial(run bool, a Answer, ok bool) {
	if !run {
		return
	}
	now := time.Now()
	released := ok || a.Kind == OK || a.Kind == Refused || a.Kind == Limited
	g.mu.Lock()
	defer g.unlock()
	t := &g.trial
	close(t.running)
	t.running = nil
	if released && !t.after.After(now) {
		t.after = time.Time{}
	}
}

// oweAfterGroup is a group hold's mark on this member's trial: with no
// stated end the member owes one at h.end, a later end winning; a stated
// end clears a trial owed no later, as holdEnd does for the gate's own
// hold. g.mu is held.
func (g *Gate) oweAfterGroup(h groupHold) {
	switch {
	case !h.stated:
		if g.trial.after.Before(h.end) {
			g.trial.after = h.end
		}
	case !h.end.Before(g.trial.after):
		g.trial.after = time.Time{}
	}
}

// waitTrial waits for another call's trial to end; the gate leaving its Set
// ends the wait too.
func (g *Gate) waitTrial(ctx context.Context, wait <-chan struct{}) error {
	select {
	case <-wait:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-g.stop:
		return g.stopErr
	}
}
