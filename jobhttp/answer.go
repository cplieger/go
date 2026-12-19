package jobhttp

import (
	"time"

	"github.com/cplieger/go/scheduler/v3"
)

// coreOf answers the members of rec every job answer carries. live is the
// executor's Live, nil where none is read: Position, Done, Total and Until
// come from the LiveJob of rec's id, so a job absent from it carries none.
// cover reports whether the caller may read every kind, asked only for a
// covered end: the covering job's id, CoveredBy and that reason's Subject,
// is answered only then, since its kind may be one the caller may not read
// (nil: never).
func coreOf(rec *scheduler.Record, live map[scheduler.ID]scheduler.LiveJob, cover func() bool) JobCore {
	c := JobCore{
		ID:       string(rec.ID),
		Kind:     string(rec.Kind),
		Scope:    rec.Scope,
		Trigger:  Trigger(rec.Trigger),
		State:    JobState(rec.State),
		Phase:    string(rec.Phase),
		QueuedAt: rec.QueuedAt,
		Proposal: string(rec.Proposal),
	}
	if rec.Step.Of > 0 {
		c.Step = &Step{N: countOf(rec.Step.N), Of: countOf(rec.Step.Of)}
	}
	c.StartedAt = instant(rec.StartedAt)
	c.EndedAt = instant(rec.EndedAt)
	if rec.End != nil {
		c.Result = Result(rec.End.Result)
		c.Reasons, c.CoveredBy = reasonsOf(rec.End.Reasons, cover)
	}
	l, ok := live[rec.ID]
	if !ok {
		return c
	}
	// The record and live are two reads, and the executor can move the job
	// between them, so only the fields of the record's state are taken: an
	// ended record carries no live part, a queued one only its position.
	switch rec.State {
	case scheduler.StateQueued:
		c.Position = new(countOf(l.Position))
	case scheduler.StateRunning:
		if l.Total > 0 {
			c.Done, c.Total = new(countOf(l.Done)), new(countOf(l.Total))
		}
		c.Until = instant(l.Until)
	}
	return c
}

// reasonsOf answers an end's reasons and the covering job's id, the first
// covered reason's subject. cover is asked once, at the first covered
// reason; when it is nil or answers false, every covered reason's subject
// is blanked and no id is answered.
func reasonsOf(rs []scheduler.Reason, cover func() bool) (out []Reason, coveredBy string) {
	asked, shown := false, false
	for _, r := range rs {
		if r.Code == scheduler.ReasonCovered {
			if !asked {
				asked, shown = true, cover != nil && cover()
			}
			switch {
			case !shown:
				r.Subject = ""
			case coveredBy == "":
				coveredBy = r.Subject
			}
		}
		out = append(out, Reason{Code: r.Code, Subject: r.Subject})
	}
	return out, coveredBy
}

func instant(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func jobOf(rec *scheduler.Record, live map[scheduler.ID]scheduler.LiveJob, cover func() bool) Job {
	j := Job{JobCore: coreOf(rec, live, cover)}
	if len(rec.Lines) > 0 {
		var n LineCounts
		for _, l := range rec.Lines {
			switch l.State {
			case scheduler.LineQueued:
				n.Queued++
			case scheduler.LineRunning:
				n.Running++
			case scheduler.LineDone:
				n.Done++
			case scheduler.LineSkipped:
				n.Skipped++
			case scheduler.LineReview:
				n.Review++
			}
		}
		j.Lines = &n
	}
	return j
}

func phasesOf(rec *scheduler.Record) []PhaseAt {
	if len(rec.Phases) == 0 {
		return nil
	}
	out := make([]PhaseAt, 0, len(rec.Phases))
	for _, p := range rec.Phases {
		out = append(out, PhaseAt{Phase: string(p.Phase), At: p.At})
	}
	return out
}

func factsOf(rec *scheduler.Record) []byte {
	if rec.End == nil {
		return nil
	}
	return rec.End.Facts
}

func endedOf(rec *scheduler.Record, cover func() bool) Ended {
	return Ended{Job: jobOf(rec, nil, cover), Phases: phasesOf(rec), Facts: factsOf(rec)}
}

func detailOf(rec *scheduler.Record, live map[scheduler.ID]scheduler.LiveJob, cover func() bool) Detail {
	d := Detail{JobCore: coreOf(rec, live, cover), Phases: phasesOf(rec), Facts: factsOf(rec)}
	for i, l := range rec.Lines {
		d.Lines = append(d.Lines, Line{Item: LineNumber(i), State: LineState(l.State), Reason: l.Reason, Facts: l.Facts})
	}
	return d
}
