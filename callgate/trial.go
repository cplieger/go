package callgate

import (
	"context"
	"time"
)

// trial is the half-open read owed once a hold with no stated end has
// passed: one call goes first, and the rest wait for its answer, so a gate
// released by time alone never sends a flood into a limit that still holds.
type trial struct {
	after   time.Time     // the end of the hold it follows; zero when none is owed
	running chan struct{} // closed when the running trial's call ends
}

func (t *trial) due(now time.Time) bool { return !t.after.IsZero() && !now.Before(t.after) }

// trials is which trials one call runs.
type trials struct{ own, group bool }

// gateTrials decides a call's place against the gate's trial and its
// group's: a channel to wait on while another call's trial runs, else the
// trials this call takes, only when take is set (its last admission). g.mu
// is held.
func (g *Gate) gateTrials(now time.Time, take bool) (wait <-chan struct{}, run trials) {
	if t := &g.trial; t.due(now) {
		if t.running != nil {
			return t.running, trials{}
		}
		run.own = take
	}
	if gr := g.group; gr != nil {
		gr.mu.Lock()
		defer gr.mu.Unlock()
		if t := &gr.trial; t.due(now) {
			if t.running != nil {
				return t.running, trials{}
			}
			run.group = take
		}
	}
	if run.own {
		g.trial.running = make(chan struct{})
	}
	if run.group {
		g.group.trial.running = make(chan struct{})
	}
	return nil, run
}

// endTrials ends the trials run ran, with a its call's answer and ok its
// success. A call that got an answer releases them, and a released trial
// clears only the trial it followed: a limit with no stated end has already
// written the next one, the group's included, and so has a hold another
// call or Probe started meanwhile. A call that got no answer (Transient,
// Deferred, its caller left, a panic) hands the trial to the next call.
func (g *Gate) endTrials(run trials, a Answer, ok bool) {
	if !run.own && !run.group {
		return
	}
	now := time.Now()
	released := ok || a.Kind == OK || a.Kind == Refused || a.Kind == Limited
	g.mu.Lock()
	defer g.unlock()
	if run.own {
		finish(&g.trial, released, now)
	}
	if run.group {
		gr := g.group
		if a.Kind == Limited && a.Scope == ScopeGate && a.Pool == "" {
			gr.hold(a, now, g.logger, g.name)
			g.groupMoved = true
		}
		gr.mu.Lock()
		finish(&gr.trial, released, now)
		gr.mu.Unlock()
	}
}

// finish ends t's run; a released t clears its owed trial unless a later
// hold already owes the next one.
func finish(t *trial, released bool, now time.Time) {
	if t.running != nil {
		close(t.running)
		t.running = nil
	}
	if released && !t.after.After(now) {
		t.after = time.Time{}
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
