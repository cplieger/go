package scheduler

import (
	"errors"
	"io"
	"os"
	"strings"
	"time"
)

// RunRecord is one completed scheduled run: when it completed and whether it
// succeeded.
type RunRecord struct {
	Time time.Time
	OK   bool
}

// FailurePolicy selects how LastRun treats a last run that completed but
// failed. It is a required parameter so every consumer states the choice
// explicitly.
type FailurePolicy int

const (
	// RetryFailed treats a failed run as leaving the schedule stale, so a
	// restart after a failure fires the startup run again: an operator who
	// fixes a bad configuration and recreates the container gets immediate
	// feedback.
	RetryFailed FailurePolicy = iota
	// CountFailed treats any completed run as holding its slot, leaving the
	// retry to the next due instant. For jobs whose failed passes are
	// themselves expensive enough that a restart must not repeat them early.
	CountFailed
)

// Stamp records when a scheduled run last completed, and whether it
// succeeded, in a single file. On storage that outlives the process, LastRun
// passed as LoopOptions.Last keeps RunLoop's schedule across a restart; see
// ExampleStamp. A record lost or torn by a crash reads as unknown, and unknown
// reads as no run, so corruption costs one extra startup run and never a
// skipped schedule. Keep the file where untrusted local users cannot write:
// it is created following symlinks and replaced in place.
type Stamp struct {
	path string
}

// NewStamp returns a Stamp backed by the file at path. The file is created on
// the first Record call; a missing file reads as no run ever recorded.
func NewStamp(path string) *Stamp {
	return &Stamp{path: path}
}

// Record replaces the stamp with the current time and ok as the last
// completed run. Single writer by contract: no lock, no fsync. A failure is
// an *Error; its message names no path.
func (s *Stamp) Record(ok bool) error {
	outcome := "failed"
	if ok {
		outcome = "ok"
	}
	line := time.Now().UTC().Format(time.RFC3339Nano) + " " + outcome + "\n"
	if err := os.WriteFile(s.path, []byte(line), 0o600); err != nil {
		return fileFault("write stamp file", err)
	}
	return nil
}

// stampMaxBytes bounds a stamp record; a longer file is not one Record
// wrote, so its prefix is never parsed.
const stampMaxBytes = 96

// Last reads the most recent record. known is false when no run was ever
// recorded, or the record is unreadable, torn, malformed or longer than a
// record — all of which
// LastRun answers as no run.
func (s *Stamp) Last() (rec RunRecord, known bool) {
	f, err := os.Open(s.path) // #nosec G304 -- caller-supplied trusted stamp path
	if err != nil {
		return RunRecord{}, false
	}
	defer func() { _ = f.Close() }()

	buf := make([]byte, stampMaxBytes+1)
	n, rerr := f.ReadAt(buf, 0)
	if (rerr != nil && !errors.Is(rerr, io.EOF)) || n > stampMaxBytes {
		return RunRecord{}, false
	}
	fields := strings.Fields(string(buf[:n]))
	if len(fields) != 2 {
		return RunRecord{}, false
	}
	t, perr := time.Parse(time.RFC3339Nano, fields[0])
	if perr != nil {
		return RunRecord{}, false
	}
	switch fields[1] {
	case "ok":
		return RunRecord{Time: t, OK: true}, true
	case "failed":
		return RunRecord{Time: t, OK: false}, true
	default:
		return RunRecord{}, false
	}
}

// qualifying returns the record LastRun answers: an unknown record
// never qualifies, and RetryFailed discounts a failure. Panics on a
// FailurePolicy outside the declared constants.
func (s *Stamp) qualifying(policy FailurePolicy) (RunRecord, bool) {
	if policy != RetryFailed && policy != CountFailed {
		panic("scheduler: FailurePolicy outside the declared constants")
	}
	rec, known := s.Last()
	if !known || (policy == RetryFailed && !rec.OK) {
		return RunRecord{}, false
	}
	return rec, true
}

// LastRun answers when the last run that qualifies under policy completed,
// for LoopOptions.Last: zero when none does, and now for a record dated after
// now (a restored volume, a stepped clock), so such a record costs at most one
// cadence. Panics on a FailurePolicy outside the declared constants.
func (s *Stamp) LastRun(policy FailurePolicy) time.Time {
	rec, ok := s.qualifying(policy)
	if !ok {
		return time.Time{}
	}
	if now := time.Now(); rec.Time.After(now) {
		return now
	}
	return rec.Time
}
