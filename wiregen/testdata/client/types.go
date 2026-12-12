// Package client provides the endpoint fixtures the client emitter and its
// integration test generate from.
package client

// Genre is a string enum carried in a query.
type Genre string

const (
	KindMovie  Genre = "movie"
	KindSeries Genre = "series"
)

// ItemParams names GET /api/items/{id}'s placeholder.
type ItemParams struct {
	ID string `json:"id"`
}

// OtherParams names its one placeholder other.
type OtherParams struct {
	Other string `json:"other"`
}

// ListQuery is a query of an optional cursor, limit and kind.
type ListQuery struct {
	// Cursor resumes the list after the item it names.
	Cursor string `json:"cursor,omitempty"`
	Kind   Genre  `json:"kind,omitempty"`
	Limit  int32  `json:"limit,omitempty"`
	Fresh  bool   `json:"fresh,omitempty"`
}

// RequiredQuery is a query whose one field is required.
type RequiredQuery struct {
	Key int32 `json:"key"`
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

// NestedQuery has a struct field no URL argument can carry.
type NestedQuery struct {
	Item Item `json:"item"`
}

// OptionalParams has an optional placeholder field.
type OptionalParams struct {
	ID string `json:"id,omitempty"`
}

// BodyQuery has a field named body, which a request body's argument takes.
type BodyQuery struct {
	Body string `json:"body"`
}

// ProtoQuery has optional fields named as members every object inherits.
type ProtoQuery struct {
	Proto string `json:"__proto__,omitempty"`
	Ctor  string `json:"constructor,omitempty"`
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

// UnboundListQuery is a list with no Count.
type UnboundListQuery struct {
	Tags []string `json:"tags,omitempty"`
}

// PointerListQuery holds a list behind a pointer.
type PointerListQuery struct {
	Path *Paths `json:"path"`
}

// NoItems declares a Count that ends at zero.
type NoItems []string

func (NoItems) Count() (lo, hi int) { return 0, 0 }

// NoItemsQuery holds a list that takes no value.
type NoItemsQuery struct {
	Tags NoItems `json:"tags,omitempty"`
}

// ListParams holds a list in a path.
type ListParams struct {
	IDs Paths `json:"ids"`
}

// PathLists is a list whose element is a list.
type PathLists []Paths

func (PathLists) Count() (lo, hi int) { return 1, 2 }

// NestedListQuery holds a list of lists.
type NestedListQuery struct {
	Groups PathLists `json:"groups,omitempty"`
}

// PathPtrs is a list of pointers.
type PathPtrs []*Path

func (PathPtrs) Count() (lo, hi int) { return 1, 2 }

// PointerElemQuery holds a list of pointers.
type PointerElemQuery struct {
	Path PathPtrs `json:"path,omitempty"`
}

// Limit is a Count on a type that is not a slice.
type Limit int

func (Limit) Count() (lo, hi int) { return 1, 3 }

// LimitQuery holds a scalar declaring Count.
type LimitQuery struct {
	Limit Limit `json:"limit,omitempty"`
}

// Values lists Genre's members.
func (Genre) Values() []string {
	return []string{string(KindMovie), string(KindSeries)}
}
