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

func (Path) MaxBytes() int { return 512 }

// Paths is a query list of at most eight paths.
type Paths []Path

func (Paths) MaxItems() int { return 8 }

// Genres is a query list of at most two genres.
type Genres []Genre

func (Genres) MaxItems() int { return 2 }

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

// UnboundListQuery is a list with no MaxItems.
type UnboundListQuery struct {
	Tags []string `json:"tags,omitempty"`
}

// PointerListQuery holds a list behind a pointer.
type PointerListQuery struct {
	Path *Paths `json:"path"`
}

// NoItems declares a MaxItems of zero.
type NoItems []string

func (NoItems) MaxItems() int { return 0 }

// NoItemsQuery holds a list that takes no value.
type NoItemsQuery struct {
	Tags NoItems `json:"tags,omitempty"`
}

// ListParams holds a list in a path.
type ListParams struct {
	IDs Paths `json:"ids"`
}

// CountedPaths declares both list bounds.
type CountedPaths []Path

func (CountedPaths) MaxItems() int { return 4 }

func (CountedPaths) Count() (lo, hi int) { return 1, 4 }

// CountedQuery holds a list with a Count.
type CountedQuery struct {
	Path CountedPaths `json:"path,omitempty"`
}

// PathLists is a list whose element is a list.
type PathLists []Paths

func (PathLists) MaxItems() int { return 2 }

// NestedListQuery holds a list of lists.
type NestedListQuery struct {
	Groups PathLists `json:"groups,omitempty"`
}

// PathPtrs is a list of pointers.
type PathPtrs []*Path

func (PathPtrs) MaxItems() int { return 2 }

// PointerElemQuery holds a list of pointers.
type PointerElemQuery struct {
	Path PathPtrs `json:"path,omitempty"`
}

// Limit is a MaxItems on a type that is not a slice.
type Limit int

func (Limit) MaxItems() int { return 3 }

// LimitQuery holds a scalar declaring MaxItems.
type LimitQuery struct {
	Limit Limit `json:"limit,omitempty"`
}

// PathsBody carries a query list type in a JSON body.
type PathsBody struct {
	Path Paths `json:"path"`
}
