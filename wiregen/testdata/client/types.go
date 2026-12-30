// Package client provides the endpoint fixtures the client emitter and its
// integration test generate from.
package client

// Genre is a string enum carried in a query.
type Genre string

const (
	KindMovie  Genre = "movie"
	KindSeries Genre = "series"
)

// Bytes bounds a genre carried in a URL.
func (Genre) Bytes() (lo, hi int) { return 0, 16 }

// ItemID is an item's path value.
type ItemID string

// Bytes bounds an item id.
func (ItemID) Bytes() (lo, hi int) { return 0, 64 }

// Cursor names the item a list resumes after.
type Cursor string

// Bytes bounds a cursor.
func (Cursor) Bytes() (lo, hi int) { return 0, 128 }

// Count is a small count a query carries.
type Count int32

// Range bounds a count.
func (Count) Range() (lo, hi int64) { return 0, 1000 }

// ItemParams names GET /api/items/{id}'s placeholder.
type ItemParams struct {
	ID ItemID `json:"id"`
}

// OtherParams names its one placeholder other.
type OtherParams struct {
	Other ItemID `json:"other"`
}

// ListQuery is a query of an optional cursor, limit and kind.
type ListQuery struct {
	// Cursor resumes the list after the item it names.
	Cursor Cursor `json:"cursor,omitempty"`
	Kind   Genre  `json:"kind,omitempty"`
	Limit  Count  `json:"limit,omitempty"`
	Fresh  bool   `json:"fresh,omitempty"`
}

// RequiredQuery is a query whose one field is required.
type RequiredQuery struct {
	Key Count `json:"key"`
}

// Item is a response row.
type Item struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// StartRequest is a job start's body.
type StartRequest struct {
	Item string `json:"item"`
}

// Job is a job start's answer.
type Job struct {
	ID string `json:"id"`
}

// ErrorBody is every non-2xx JSON body.
type ErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Position is an event frame's data.
type Position struct {
	Rev int32 `json:"rev"`
}

// Tick is a second event frame's data.
type Tick struct {
	At int32 `json:"at"`
}

// BodyQuery has a field named body, which a request body's argument takes.
type BodyQuery struct {
	Body Cursor `json:"body"`
}

// ProtoQuery has an optional field named as a member every object inherits.
type ProtoQuery struct {
	Ctor Cursor `json:"constructor,omitempty"`
}

// Path is one path a list query names.
type Path string

func (Path) Bytes() (lo, hi int) { return 0, 512 }

// Paths is a query list of at most eight paths.
type Paths []Path

func (Paths) Count() (lo, hi int) { return 1, 8 }

// Genres is a query list of at most two genres.
type Genres []Genre

func (Genres) Count() (lo, hi int) { return 1, 2 }

// GenreSet is a query set of one or two genres.
type GenreSet []Genre

func (GenreSet) Count() (lo, hi int) { return 1, 2 }
func (GenreSet) Set() bool           { return true }

// GenreSetQuery filters by a set of genres.
type GenreSetQuery struct {
	Kind GenreSet `json:"kind"`
}

// PathsQuery filters by any of up to eight paths.
type PathsQuery struct {
	// Path names a path to match; each value is one parameter.
	Path Paths  `json:"path,omitempty"`
	Kind Genres `json:"kind,omitempty"`
}

// RequiredPathsQuery takes at least one path.
type RequiredPathsQuery struct {
	Path Paths `json:"path"`
}

// Tags is a query list of at most four paths, whose Count admits none.
type Tags []Path

func (Tags) Count() (lo, hi int) { return 0, 4 }

// RequiredTagsQuery takes a required Tags and an optional one.
type RequiredTagsQuery struct {
	Tags Tags `json:"tags"`
	More Tags `json:"more,omitempty"`
}

// Values lists Genre's members.
func (Genre) Values() []string {
	return []string{string(KindMovie), string(KindSeries)}
}
