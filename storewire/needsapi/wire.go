package needsapi

import (
	"cmp"
	"slices"
	"time"

	"github.com/cplieger/go/health/v2"
	"github.com/cplieger/go/httpwire"
)

// Level is how pressing an entry is.
type Level string

// The levels, the most pressing first. A condition that is a problem is broken, and one that
// is a warning is stale.
const (
	Broken Level = "broken"
	Decide Level = "decide"
	Stale  Level = "stale"
)

// Values are the levels, the most pressing first.
func (Level) Values() []string { return []string{string(Broken), string(Decide), string(Stale)} }

// Bytes bounds a level.
func (Level) Bytes() (lo, hi int) { return 1, 16 }

// Codes is what waits, as the app's own type. Its Values list the codes of the app's conditions
// and of its own entries, so the document names each and a page knows which words it needs.
// Its Open answers true, so that an older page shows a new code, and Bytes answers 1 and 64.
type Codes interface {
	~string
	Values() []string
	Open() bool
	Bytes() (lo, hi int)
}

type (
	// Code is one of [Codes] as somebody sends it back.
	Code string
	// ID is which one of its kind, empty where there can be only one.
	ID string
	// Mark is what happened there last. It means nothing to a client: send it back as it
	// came.
	Mark string
)

const maxCode = 64

// Bytes bounds a code.
func (Code) Bytes() (lo, hi int) { return 1, maxCode }

// Bytes bounds an id.
func (ID) Bytes() (lo, hi int) { return 0, 1024 }

// Bytes bounds a mark.
func (Mark) Bytes() (lo, hi int) { return 0, 255 }

// Need is an entry as a page and a program read it. An app with a list of its own embeds
// it in its rows.
type Need[C Codes] struct {
	// Since is when it began. It is left out where nobody can say.
	Since *time.Time `json:"since,omitempty"`
	// MutedAt is left out where nobody has muted it, and MutedUntil where the mute ends only
	// with something new.
	MutedAt    *time.Time `json:"muted_at,omitempty"`
	MutedUntil *time.Time `json:"muted_until,omitempty"`
	Code       C          `json:"code"`
	ID         ID         `json:"id"`
	Mark       Mark       `json:"mark"`
	Level      Level      `json:"level"`
	MutedBy    string     `json:"muted_by,omitempty"`
	// New says that it came up after the person has last seen the list.
	New bool `json:"new"`
}

// Row is a condition of the app in the list.
type Row[C Codes] struct {
	Facts health.Facts `json:"facts,omitempty"`
	Need[C]
}

// List is what waits for a person, the most pressing first and the oldest before the
// others.
type List[C Codes] struct {
	// At is the server's time of this answer, for needs.seen.
	At time.Time `json:"at"`
	httpwire.Counted
	httpwire.List[Row[C]]
}

type (
	codes  []Code
	levels []Level
)

func (codes) Count() (lo, hi int)  { return 1, 32 }
func (codes) Set() bool            { return true }
func (levels) Count() (lo, hi int) { return 1, 3 }
func (levels) Set() bool           { return true }

type query struct {
	Code  codes  `json:"code,omitempty"`
	Level levels `json:"level,omitempty"`
	// New chooses what came up since the caller has last seen the list.
	New bool `json:"new,omitempty"`
	// Muted chooses what is muted in place of what is not.
	Muted bool `json:"muted,omitempty"`
	httpwire.AskCounts
	httpwire.Page
}

// takes reports whether q chooses n, by all its filters but the one named.
func (q *query) takes[C Codes](n *Need[C], but string) bool {
	return (n.MutedAt != nil) == q.Muted && (but == filterNew || n.New || !q.New) &&
		(but == filterCode || len(q.Code) == 0 || slices.Contains(q.Code, Code(n.Code))) &&
		(but == filterLevel || len(q.Level) == 0 || slices.Contains(q.Level, n.Level))
}

const (
	filterCode  = "code"
	filterLevel = "level"
	filterNew   = "new"
)

// Compare orders the list: the most pressing first, and the oldest before the others.
func Compare[C Codes](a, b *Need[C]) int {
	rank := func(n *Need[C]) int { return slices.Index(Level("").Values(), string(n.Level)) }
	since := func(n *Need[C]) time.Time {
		if n.Since == nil {
			return time.Time{}
		}
		return *n.Since
	}
	return cmp.Or(cmp.Compare(rank(a), rank(b)), since(a).Compare(since(b)), cmp.Compare(a.Code, b.Code), cmp.Compare(a.ID, b.ID))
}

// Marked is an entry as somebody has seen it.
type Marked struct {
	Code Code `json:"code"`
	ID   ID   `json:"id"`
	Mark Mark `json:"mark"`
}

// Which is an entry.
type Which struct {
	Code Code `json:"code"`
	ID   ID   `json:"id"`
}

const (
	most    = 500     // entries in one call
	maxBody = 1 << 20 // for that many
)

type (
	marked []Marked
	which  []Which
)

func (marked) Count() (lo, hi int) { return 1, most }
func (which) Count() (lo, hi int)  { return 1, most }

type muteRequest struct {
	// Until is when the mute ends by itself. Without it, it ends when something new happens.
	Until *time.Time `json:"until,omitempty"`
	Needs marked     `json:"needs"`
}

// Muted says what of a request was not muted.
type Muted struct {
	// Refused are the entries that are gone, or where something new has happened since. Read
	// the list again.
	Refused []Which `json:"refused"`
}

type unmuteRequest struct {
	Needs which `json:"needs"`
}

type seenRequest struct {
	// At is the time of the answer of the list that the person saw.
	At time.Time `json:"at"`
}
