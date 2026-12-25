package job

import (
	"context"
	"errors"
	"time"
)

// JobState is where a job is in its life. New states may come; treat an unknown
// one that has an end time as ended.
type JobState string //nolint:revive // the name goes over the wire, where it stands alone

// The states. A job that has not ended is waiting, running,
// stopping or saving.
const (
	Waiting     JobState = "waiting"
	Running     JobState = "running"
	Stopping    JobState = "stopping"    // cancelled, the work has not returned yet
	Saving      JobState = "saving"      // past the point where a cancel helps
	Done        JobState = "done"        // the work was done
	Partly      JobState = "partly"      // done with a part missing, Code says why
	Failed      JobState = "failed"      // Code says why
	Cancelled   JobState = "cancelled"   // everybody who asked for it left
	Interrupted JobState = "interrupted" // the app stopped or crashed meanwhile
)

// Ended reports whether s is one of the five ends.
func (s JobState) Ended() bool {
	switch s {
	case Waiting, Running, Stopping, Saving:
		return false
	}
	return true
}

// Values lists the states, for a description or a page's words.
func (JobState) Values() []string {
	return []string{string(Waiting), string(Running), string(Stopping), string(Saving), string(Done), string(Partly), string(Failed), string(Cancelled), string(Interrupted)}
}

// The codes this package gives an ended job; the work's own stand beside them.
const (
	CodeFailed    = "failed"     // the work returned an error without a code
	CodeCrashed   = "crashed"    // the work panicked
	CodeTimeLimit = "time_limit" // the kind's Limit passed
)

// Job is one job as a list shows it and a store keeps it.
type Job struct {
	ID      string    `json:"id"`
	Kind    string    `json:"kind"`
	Target  string    `json:"target,omitempty"` // what it works on, such as "sonarr"; "" when the kind has one target
	Starter string    `json:"starter"`          // who started it; the input is theirs, also after they left
	By      []string  `json:"by"`               // who waits for it, ByTime among them when the schedule started or joined it
	State   JobState  `json:"state"`
	Phase   string    `json:"phase,omitempty"` // a code word of the work's own
	Code    string    `json:"code,omitempty"`  // why it ended partly or failed
	Done    int       `json:"done"`
	Total   int       `json:"total"` // 0 while nobody knows
	Asked   time.Time `json:"asked"`
	Started time.Time `json:"started,omitzero"`
	Ended   time.Time `json:"ended,omitzero"`
}

// ByTime stands in Job.By for a start by the kind's Cadence. It never
// leaves a job.
const ByTime = "time"

// Store keeps the records over a restart. Its functions must not call the
// Runner.
type Store interface {
	// Load gives every kept record, in any order. The functions must heed ctx:
	// a job waits for its Save.
	Load(ctx context.Context) ([]Job, error)
	// Save writes r under its ID and deletes the records with the IDs in drop.
	Save(ctx context.Context, r Job, drop []string) error
}

// endError is how work ends other than plainly done.
type endError struct {
	cause error // for the log, never for an answer; may be nil
	code  string
	state JobState // Partly or Failed
}

func (e *endError) Error() string {
	text := string(e.state) + ": " + e.code
	if e.cause != nil {
		text += ": " + e.cause.Error()
	}
	return text
}

func (e *endError) Unwrap() error { return e.cause }

// CodeOf returns the code of an error Fail or Miss made, "" for any other.
func CodeOf(err error) string {
	if e, ok := errors.AsType[*endError](err); ok {
		return e.code
	}
	return ""
}

// Fail is a failure with a code of the work's own.
func Fail(code string, cause error) error { return &endError{state: Failed, code: code, cause: cause} }

// Miss is work that was done with a part missing.
func Miss(code string, cause error) error { return &endError{state: Partly, code: code, cause: cause} }

// What Start, Cancel, Leave and Saving refuse with.
var (
	ErrUnknownKind = errors.New("job: no such kind")
	ErrUnknownJob  = errors.New("job: no such job")
	ErrRunning     = errors.New("job: the same work is waiting or running")
	ErrFull        = errors.New("job: too many jobs are waiting")
	ErrStopped     = errors.New("job: the app is stopping")
	ErrTooLate     = errors.New("job: it is saving its result")
	ErrEnded       = errors.New("job: it has ended")
	ErrCancelled   = errors.New("job: cancelled")
)
