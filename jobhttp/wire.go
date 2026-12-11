package jobhttp

import (
	"encoding/json"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/scheduler/v3"
)

// Trigger is who asked for a job. Its constants are the scheduler's values;
// an app registers Trigger, JobState, Result and LineState with
// wiregen.StringEnum, so its schema closes the four sets.
type Trigger string

// The triggers.
const (
	TriggerSchedule = Trigger(scheduler.TriggerSchedule)
	TriggerAPI      = Trigger(scheduler.TriggerAPI)
	TriggerAdmin    = Trigger(scheduler.TriggerAdmin)
)

// JobState is a job's state.
type JobState string

// The job states.
const (
	StateQueued  JobState = scheduler.StateQueued
	StateRunning JobState = scheduler.StateRunning
	StateEnded   JobState = scheduler.StateEnded
)

// Result is how a job ended.
type Result string

// The results.
const (
	ResultOK          = Result(scheduler.ResultOK)
	ResultPartial     = Result(scheduler.ResultPartial)
	ResultFailed      = Result(scheduler.ResultFailed)
	ResultCancelled   = Result(scheduler.ResultCancelled)
	ResultSkipped     = Result(scheduler.ResultSkipped)
	ResultInterrupted = Result(scheduler.ResultInterrupted)
)

// LineState is how far one batch line got.
type LineState string

// The line states.
const (
	LineQueued  = LineState(scheduler.LineQueued)
	LineRunning = LineState(scheduler.LineRunning)
	LineDone    = LineState(scheduler.LineDone)
	LineSkipped = LineState(scheduler.LineSkipped)
	LineReview  = LineState(scheduler.LineReview)
)

// JobList is jobs.list's answer.
type JobList struct {
	Jobs []Job `json:"jobs"`
}

// Stopping is jobs.cancel's answer: true while the job has still to return.
type Stopping struct {
	Stopping bool `json:"stopping"`
}

// Job is a job as jobs.list and a start row answer it.
//
//nolint:govet // fieldalignment: the declaration order is the wire's member order.
type Job struct {
	JobCore
	// Lines is a batch's line counts.
	Lines *LineCounts `json:"lines,omitempty"`
}

// JobCore is the members every job answer carries. Position (queued jobs
// only), Done, Total and Until (running jobs only) come from the executor's
// live part, so a job that is not live carries none of them.
//
//nolint:govet // fieldalignment: the declaration order is the wire's member order.
type JobCore struct {
	ID        string     `json:"id"`
	Kind      string     `json:"kind"`
	Scope     string     `json:"scope"`
	Trigger   Trigger    `json:"trigger"`
	State     JobState   `json:"state"`
	Position  *int       `json:"position,omitempty"`
	Phase     string     `json:"phase,omitempty"`
	Step      *Step      `json:"step,omitempty"`
	Done      *int       `json:"done,omitempty"`
	Total     *int       `json:"total,omitempty"`
	Until     *time.Time `json:"until,omitempty"`
	Result    Result     `json:"result,omitempty"`
	Reasons   []Reason   `json:"reasons,omitempty"`
	CoveredBy string     `json:"covered_by,omitempty"`
	QueuedAt  time.Time  `json:"queued_at"`
	StartedAt *time.Time `json:"started_at,omitempty"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
	Proposal  string     `json:"proposal,omitempty"`
}

// Ended is a job as jobs.history answers it: its phase times and its end's
// facts beside the members of Job.
type Ended struct {
	Job
	Phases []PhaseAt       `json:"phases,omitempty"`
	Facts  json.RawMessage `json:"facts,omitempty"`
}

// Detail is a job as jobs.get answers it, its batch lines one by one.
type Detail struct {
	JobCore
	Lines  []Line          `json:"lines,omitempty"`
	Phases []PhaseAt       `json:"phases,omitempty"`
	Facts  json.RawMessage `json:"facts,omitempty"`
}

// Step is step N of the kind's M phases.
type Step struct {
	N  int `json:"n"`
	Of int `json:"of"`
}

// Reason is one reason of a job's end.
type Reason struct {
	Code    string `json:"code"`
	Subject string `json:"subject,omitempty"`
}

// LineCounts counts a batch's lines by state.
type LineCounts struct {
	Queued  int `json:"queued"`
	Running int `json:"running"`
	Done    int `json:"done"`
	Skipped int `json:"skipped"`
	Review  int `json:"review"`
}

// Line is one batch line.
//
//nolint:govet // fieldalignment: the declaration order is the wire's member order.
type Line struct {
	Item   int             `json:"item"`
	State  LineState       `json:"state"`
	Reason string          `json:"reason,omitempty"`
	Facts  json.RawMessage `json:"facts,omitempty"`
}

// PhaseAt is the first time a job reached a phase.
//
//nolint:govet // fieldalignment: the declaration order is the wire's member order.
type PhaseAt struct {
	Phase string    `json:"phase"`
	At    time.Time `json:"at"`
}

// KindName is a kind filter, at most 64 bytes.
type KindName string

// MaxBytes bounds a KindName.
func (KindName) MaxBytes() int { return 64 }

// JobID is a job's id in a path, at most 64 bytes.
type JobID string

// MaxBytes bounds a JobID.
func (JobID) MaxBytes() int { return 64 }

// LineNumber is a batch line's index, 0 to 499.
type LineNumber int

// Range bounds a LineNumber.
func (LineNumber) Range() (lo, hi int64) { return 0, 499 }

// ListQuery is jobs.list's query.
type ListQuery struct {
	Kind KindName `json:"kind,omitempty"`
}

// HistoryQuery is jobs.history's query.
type HistoryQuery struct {
	Kind KindName `json:"kind,omitempty"`
	httpwire.Page
}

// JobParams names a job in a path.
type JobParams struct {
	ID JobID `json:"id"`
}

// LineParams names a batch line in a path.
type LineParams struct {
	ID JobID      `json:"id"`
	N  LineNumber `json:"n"`
}
