// Package arbforms holds a table whose bodies draw their request forms: a
// request-only body whose request form differs from its answer form and
// holds a type both directions carry, a recursive type a request reaches
// through a request-only wrapper, a request union, a request union one case
// of which holds a counted list of itself, a union both directions carry
// whose request form ties another type's request form, and a struct whose
// capped draw must hold a counted list.
package arbforms

import (
	"net/http"
	"reflect"
	"time"

	"github.com/cplieger/go/httpwire"
)

// Name is a bounded string.
type Name string

// Bytes bounds a Name in UTF-8 bytes.
func (Name) Bytes() (lo, hi int) { return 1, 16 }

// Item is one row, alike in both directions.
type Item struct {
	Name Name `json:"name"`
}

// Shared crosses both ways: a nil pointer is required in an answer and
// optional in a request, so its two forms differ.
type Shared struct {
	Hint *string `json:"hint"`
}

// Files is one to three names.
type Files []Name

// Count bounds Files.
func (Files) Count() (lo, hi int) { return 1, 3 }

// Limit is a bounded integer.
type Limit int

// Range bounds a Limit.
func (Limit) Range() (lo, hi int64) { return 1, 500 }

// Create is a request body only: its pointer may be left out and is never
// null, its map may be null, and it holds Shared's request form.
type Create struct {
	Item   *Item             `json:"item"`
	Labels map[string]string `json:"labels"`
	Files  Files             `json:"files"`
	Tags   []string          `json:"tags,omitempty"`
	Shared Shared            `json:"shared"`
	Limit  Limit             `json:"limit"`
	At     time.Time         `json:"at"`
}

// Node reaches itself through a pointer: an answer writes next as null, a
// request leaves it out.
type Node struct {
	Next *Node `json:"next"`
	V    int32 `json:"v"`
}

// Chain is a request body only that holds Node's request form.
type Chain struct {
	Head Node `json:"head"`
}

// Stored is a stored path.
type Stored struct {
	Path string `json:"path"`
}

// Checked is a request union: gone requires stored, unchanged leaves it out
// or sends it.
type Checked struct {
	State  string  `json:"state"`
	Stored *Stored `json:"stored,omitempty"`
}

type checkedGone struct {
	Stored Stored `json:"stored"`
}

type checkedUnchanged struct {
	Stored *Stored `json:"stored,omitempty"`
}

// Cases names Checked's cases.
func (Checked) Cases() (string, map[string]reflect.Type) {
	return "state", map[string]reflect.Type{"gone": reflect.TypeFor[checkedGone](), "unchanged": reflect.TypeFor[checkedUnchanged]()}
}

// Forest is a request union whose grove case holds one or two Forests.
type Forest struct {
	Kind  string `json:"kind"`
	Trees Trees  `json:"trees,omitempty"`
	Label Name   `json:"label,omitempty"`
}

// Trees is one or two Forests.
type Trees []Forest

// Count bounds Trees.
func (Trees) Count() (lo, hi int) { return 1, 2 }

type forestLeaf struct {
	Label Name `json:"label,omitempty"`
}

type forestGrove struct {
	Trees Trees `json:"trees"`
}

// Cases names Forest's cases.
func (Forest) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"grove": reflect.TypeFor[forestGrove](), "leaf": reflect.TypeFor[forestLeaf]()}
}

// Event is a union both directions carry: its hint case holds Shared, so
// its request form holds SharedInput.
type Event struct {
	Kind   string  `json:"kind"`
	Shared *Shared `json:"shared,omitempty"`
	Note   Name    `json:"note,omitempty"`
}

type eventHint struct {
	Shared Shared `json:"shared"`
}

type eventNote struct {
	Note Name `json:"note,omitempty"`
}

// Cases names Event's cases.
func (Event) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"hint": reflect.TypeFor[eventHint](), "note": reflect.TypeFor[eventNote]()}
}

// EventBatch is a request body only that holds Event's request form.
type EventBatch struct {
	Events []Event `json:"events"`
}

// Grove holds one or two sprouts, each of which may hold a grove, so its
// capped draw holds one sprout that holds none.
type Grove struct {
	Kids Kids `json:"kids"`
}

// Kids is one or two sprouts.
type Kids []Sprout

// Count bounds Kids.
func (Kids) Count() (lo, hi int) { return 1, 2 }

// Sprout may hold a grove.
type Sprout struct {
	Up   *Grove `json:"up"`
	Name Name   `json:"name"`
}

// Loop's next is promoted through an embedded pointer: an answer may leave
// it out, a request must send it, so only the request form has no finite
// value.
type Loop struct {
	*LoopBody
}

// LoopBody is the struct Loop embeds.
type LoopBody struct {
	Next Loop `json:"next"`
}

// public admits every row.
var public = httpwire.Access{Class: httpwire.Public}

// Table answers a fresh, underived table of the rows.
func Table() *httpwire.Table {
	c, err := httpwire.NewCatalog()
	if err != nil {
		panic(err)
	}
	item := reflect.TypeFor[Item]()
	return &httpwire.Table{
		Catalog: c,
		Prefix:  "/api",
		Areas: []httpwire.Area{
			{Name: "chains", Description: "Chains of nodes."},
			{Name: "checks", Description: "Checked paths."},
			{Name: "events", Description: "Events of hints and notes."},
			{Name: "forests", Description: "Forests of groves and leaves."},
			{Name: "groves", Description: "Groves of sprouts."},
			{Name: "items", Description: "The items."},
		},
		Endpoints: []httpwire.Endpoint{
			{
				Name: "items.send", Method: http.MethodPost, Path: "/items/send", Access: public,
				Summary: "Send an item", Description: "Answers a fixed item.",
				Request: reflect.TypeFor[Create](), Response: item,
			},
			{
				Name: "items.shared", Method: http.MethodGet, Path: "/items/shared", Access: public,
				Summary: "Read the shared hint", Description: "Answers an empty hint.",
				Response: reflect.TypeFor[Shared](),
			},
			{
				Name: "chains.send", Method: http.MethodPost, Path: "/chains/send", Access: public,
				Summary: "Send a chain", Description: "Answers the chain's head.",
				Request: reflect.TypeFor[Chain](), Response: reflect.TypeFor[Node](),
			},
			{
				Name: "checks.send", Method: http.MethodPost, Path: "/checks/send", Access: public,
				Summary: "Send a check", Description: "Answers a fixed item.",
				Request: reflect.TypeFor[Checked](), Response: item,
			},
			{
				Name: "forests.send", Method: http.MethodPost, Path: "/forests/send", Access: public,
				Summary: "Send a forest", Description: "Answers a fixed item.",
				Request: reflect.TypeFor[Forest](), Response: item,
			},
			{
				Name: "events.send", Method: http.MethodPost, Path: "/events/send", Access: public,
				Summary: "Send events", Description: "Answers a fixed note.",
				Request: reflect.TypeFor[EventBatch](), Response: reflect.TypeFor[Event](),
			},
			{
				Name: "groves.send", Method: http.MethodPost, Path: "/groves/send", Access: public,
				Summary: "Send a grove", Description: "Answers a fixed item.",
				Request: reflect.TypeFor[Grove](), Response: item,
			},
		},
	}
}

// Dir holds one or two Dirs, so no finite value fills it.
type Dir struct {
	Subs Dirs `json:"subs"`
}

// Dirs is one or two Dirs.
type Dirs []Dir

// Count bounds Dirs.
func (Dirs) Count() (lo, hi int) { return 1, 2 }
