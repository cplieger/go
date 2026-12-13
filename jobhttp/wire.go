package jobhttp

import (
	"encoding/json"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/scheduler/v3"
)

// Trigger is who asked for a job. Its constants are the scheduler's values;
// an app registers Trigger, JobState, Result and LineState with
// wiregen.StringEnum, so its schema closes the four sets, each listed by its
// Values.
type Trigger string

// The triggers.
const (
	TriggerSchedule = Trigger(scheduler.TriggerSchedule)
	TriggerAPI      = Trigger(scheduler.TriggerAPI)
	TriggerAdmin    = Trigger(scheduler.TriggerAdmin)
)

// Values answers the triggers, in the document's order.
func (Trigger) Values() []string {
	return []string{string(TriggerSchedule), string(TriggerAPI), string(TriggerAdmin)}
}

// JobState is a job's state.
type JobState string

// The job states.
const (
	StateQueued  JobState = scheduler.StateQueued
	StateRunning JobState = scheduler.StateRunning
	StateEnded   JobState = scheduler.StateEnded
)

// Values answers the job states, in the document's order.
func (JobState) Values() []string {
	return []string{string(StateQueued), string(StateRunning), string(StateEnded)}
}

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

// Values answers the results, in the document's order.
func (Result) Values() []string {
	return []string{
		string(ResultOK), string(ResultPartial), string(ResultFailed),
		string(ResultCancelled), string(ResultSkipped), string(ResultInterrupted),
	}
}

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

// Values answers the line states, in the document's order.
func (LineState) Values() []string {
	return []string{string(LineQueued), string(LineRunning), string(LineDone), string(LineSkipped), string(LineReview)}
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
	Position  *Count     `json:"position,omitempty"`
	Phase     string     `json:"phase,omitempty"`
	Step      *Step      `json:"step,omitempty"`
	Done      *Count     `json:"done,omitempty"`
	Total     *Count     `json:"total,omitempty"`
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
	N  Count `json:"n"`
	Of Count `json:"of"`
}

// Reason is one reason of a job's end.
type Reason struct {
	Code    string `json:"code"`
	Subject string `json:"subject,omitempty"`
}

// LineCounts counts a batch's lines by state.
type LineCounts struct {
	Queued  Count `json:"queued"`
	Running Count `json:"running"`
	Done    Count `json:"done"`
	Skipped Count `json:"skipped"`
	Review  Count `json:"review"`
}

// Line is one batch line.
//
//nolint:govet // fieldalignment: the declaration order is the wire's member order.
type Line struct {
	Item   LineNumber      `json:"item"`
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

// Count is a count a job answer carries, 0 to 2^53 - 1, the largest
// integer a JavaScript number holds exactly.
type Count int64

// maxCount is Count's upper end.
const maxCount = 1<<53 - 1

// Range bounds a Count.
func (Count) Range() (lo, hi int64) { return 0, maxCount }

// countOf answers n as a Count, clamped into its Range: Run.Progress takes
// any int.
func countOf(n int) Count { return Count(min(max(int64(n), 0), maxCount)) }

// KindName is a kind filter, at most 64 bytes.
type KindName string

// Bytes bounds a KindName.
func (KindName) Bytes() (lo, hi int) { return 1, 64 }

// JobID is a job's id in a path, at most 64 bytes.
type JobID string

// Bytes bounds a JobID.
func (JobID) Bytes() (lo, hi int) { return 1, 64 }

// LineNumber is a batch line's index, 0 to 499.
type LineNumber int

// Range bounds a LineNumber.
func (LineNumber) Range() (lo, hi int64) { return 0, 499 }

// KindSet is a read's kind filter, sent as one kind parameter per kind,
// 1 to 32 distinct kinds. It is a set: httpwire sorts it and drops repeats
// before the handler, so its order and repeats change nothing in the answer
// or in the cursor it binds.
type KindSet []KindName

// Count bounds a KindSet.
func (KindSet) Count() (lo, hi int) { return 1, 32 }

// Set marks a KindSet a set.
func (KindSet) Set() bool { return true }

// ListQuery is jobs.list's query.
type ListQuery struct {
	Kind KindSet `json:"kind,omitempty"`
	httpwire.Page
}

// HistoryQuery is jobs.history's query.
type HistoryQuery struct {
	Kind KindSet `json:"kind,omitempty"`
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
