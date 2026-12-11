package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"
)

// Records stores one record per job; every method is safe for concurrent use.
// The store owns the record's times: it stamps each from its own clock in the
// write that records it, and ignores the times r carries.
type Records interface {
	// Insert writes a new record holding key, stamping QueuedAt and the key's
	// Until (QueuedAt plus its Window), and answers it. With a key it first
	// looks the key up and, when a record holds it, answers that record and
	// true without writing (a keyed resend), whatever its Fingerprint: the
	// executor compares it. A key whose Until has passed is absent; a zero
	// Window never passes. It answers ErrCapacity when no record may make
	// room.
	Insert(ctx context.Context, r Record, key *Key) (Record, bool, error)
	// Put writes r over the stored record at the stored Rev plus one, whatever
	// r.Rev says, unless the stored record has ended; then it writes nothing
	// and answers nil. A stored skipped line that r holds in review stays
	// skipped, so a Dismiss survives a running batch's writes. It stamps
	// StartedAt as the record first runs and the At of each phase r newly
	// reached, keeping QueuedAt and every earlier stamp.
	Put(ctx context.Context, r Record) error
	// End writes e unless the record already has an end (one written in the
	// job's own commit) and answers the stored record either way.
	End(ctx context.Context, id ID, e End) (Record, error)
	// Get answers the record of id, false when there is none.
	Get(ctx context.Context, id ID) (Record, bool, error)
	// ByKey answers the record holding the idempotency key of credential on
	// row, whatever its Fingerprint, false once that key's Until has passed;
	// a zero Window never passes.
	ByKey(ctx context.Context, credential, row, key string) (Record, bool, error)
	// Dismiss moves line of id from review to skipped, keeping its reason and
	// facts, and moves Rev. A line in range that is not in review writes
	// nothing and answers nil; ErrUnknownLine names a line outside the
	// record's, ErrUnknownJob an unknown id.
	Dismiss(ctx context.Context, id ID, line int) error
	// Live answers the queued and running records and the live view's ended
	// ones at now.
	Live(ctx context.Context, now time.Time) ([]Record, error)
	// History answers the page of the ended records of kinds (none for every
	// kind; order and repeats change nothing; kinds is not modified), newest first. Total is the
	// exact count over the set at that read; a store that cannot count
	// exactly does not satisfy Records. It answers an error for a Limit below
	// 1, and one matching ErrCursorInvalid for a cursor it cannot use.
	History(ctx context.Context, kinds []Kind, page Page) (List[Record], error)
	// LastEnds answers each kind and scope's last moving end, scheduled or
	// not: the end of a job that started and did not end cancelled or
	// interrupted, the one LastEnd.Supersedes puts last among its ends. A
	// store keeps it apart from the record it came from, so pruning and the
	// record bound never delete it, for up to 10,000 scopes, the oldest
	// going first.
	LastEnds(ctx context.Context) (map[ScheduledScope]LastEnd, error)
}

// Page asks History for one page. Cursor is "" for the first page, else a
// NextCursor or PrevCursor History answered for the same kinds: a NextCursor
// asks for the Limit records after its page, and a PrevCursor, with
// Backward, the Limit records before its page, or the first page when fewer
// precede it.
type Page struct {
	Cursor   string
	Limit    int
	Backward bool
}

// List is one History page, in httpwire.List's fields. Offset counts the
// records before the first item, and Total is the exact count of records
// matching the query at that read. NextCursor is "" exactly when the page
// ends at Total, PrevCursor "" exactly when Offset is 0. A cursor is an
// opaque position of at most 1,024 bytes, which the caller may seal.
type List[T any] struct {
	NextCursor, PrevCursor string
	Items                  []T
	Offset, Total          int64
}

// ErrCursorInvalid is matched (errors.Is) by History's error for a cursor it
// cannot use: stale, handed out for other kinds or direction, or malformed.
// A store wraps its own position error in it, so a caller maps one sentinel
// whatever store answers. The three causes are one error on purpose: a store
// adds no sentinel to tell them apart, since a caller holding a bad cursor
// can only start again from the first page.
var ErrCursorInvalid = errors.New("scheduler: page cursor invalid")

// The record states.
const (
	StateQueued  = "queued"
	StateRunning = "running"
	StateEnded   = "ended"
)

// Record is one stored job: Job's fields with the payload as JSON, plus its
// life.
type Record struct {
	QueuedAt, StartedAt, EndedAt time.Time

	End *End
	Key *Key // the start's idempotency slot, when it had one

	ID      ID
	Kind    Kind
	Scope   string
	Trigger Trigger
	Owner   string
	State   string // StateQueued, StateRunning or StateEnded
	// Proposal is the id a Proposes kind's Run.Propose held; "" otherwise.
	Proposal ProposalID
	Phase    Phase

	Payload json.RawMessage
	Phases  []PhaseAt // each distinct phase reached with its first time, at most 32
	Lines   []Line    // a batch's, one per item

	Step struct{ N, Of int }
	Rev  uint64 // Insert writes the one sent; each write of Put, End or Dismiss moves it by one
}

// PhaseAt is the first time a job reached a phase.
type PhaseAt struct {
	At    time.Time
	Phase Phase
}

// LastEnd is a kind and scope's last moving end.
type LastEnd struct {
	At     time.Time
	Result Result
}

// Supersedes reports whether l, an end of the same kind and scope as have,
// is its last end over have: the later At, then at one instant the one whose
// work was not done, failed before skipped and partial before ok, so the
// order the ends were written or noted in never decides.
func (l LastEnd) Supersedes(have LastEnd) bool {
	if !l.At.Equal(have.At) {
		return l.At.After(have.At)
	}
	return tieRank(l.Result) < tieRank(have.Result)
}

// tieRank orders the moving results of ends at one instant, the least last.
func tieRank(r Result) int {
	switch r {
	case ResultFailed:
		return 0
	case ResultSkipped:
		return 1
	case ResultPartial:
		return 2
	default:
		return 3
	}
}

// ScheduledScope names one kind and scope: the key of LastEnds.
type ScheduledScope struct {
	Kind  Kind
	Scope string
}

// Key is a start's idempotency slot: the credential, the row's name, the key
// the client sent, its request's fingerprint and the row's window. Until is
// stamped by Records.Insert; the value a caller sets is ignored. Start answers
// ErrKeyMismatch to a start whose key is held under another Fingerprint.
type Key struct {
	Until                time.Time
	Credential, Row, Key string
	Window               time.Duration
	Fingerprint          [32]byte
}

// answers reports whether k, a record's key, is req's and inside its window
// at now, as Records.ByKey matches it.
func (k *Key) answers(req *Key, now time.Time) bool {
	return k != nil && req != nil && k.Credential == req.Credential && k.Row == req.Row && k.Key == req.Key &&
		(k.Window == 0 || k.Until.After(now))
}

// clone deep-copies r, so the copy shares none of its slices or pointers.
func (r *Record) clone() Record {
	c := *r
	c.Payload = slices.Clone(r.Payload)
	c.Phases = slices.Clone(r.Phases)
	if r.Lines != nil {
		c.Lines = make([]Line, len(r.Lines))
		for i, l := range r.Lines {
			l.Facts = slices.Clone(l.Facts)
			c.Lines[i] = l
		}
	}
	if r.End != nil {
		e := *r.End
		e.Reasons = slices.Clone(e.Reasons)
		e.Facts = slices.Clone(e.Facts)
		c.End = &e
	}
	if r.Key != nil {
		k := *r.Key
		c.Key = &k
	}
	return c
}
