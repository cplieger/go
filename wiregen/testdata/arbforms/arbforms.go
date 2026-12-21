// Package arbforms holds a table whose bodies draw their request forms: a
// request-only body whose request form differs from its answer form and
// holds a type both directions carry, a recursive type a request reaches
// through a request-only wrapper, a request union, a request union one case
// of which holds a counted list of itself, a union both directions carry
// whose request form ties another type's request form, a struct whose
// capped draw must hold a counted list, a request union whose case holds
// its typed payload by value, a type both directions carry whose raw
// pointer member only a request draws non-null, a body of binary32 and
// ,string scalars, maps keyed by an enum and by bounded text beside
// counted and one-value sets, a request union whose cases type its raw
// member as a struct only that member reaches, a quoted int32 and a Null,
// and a union both directions carry whose case types its raw member as the
// union itself. The other types are declarations Generate refuses or reads
// apart.
package arbforms

import (
	"encoding/json"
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

// Order is a union whose order case holds its typed payload by value, so a
// request's order case must send it, while an answer's raw slot may leave
// it out.
type Order struct {
	Kind    string          `json:"kind"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

type orderOrder struct {
	Payload Item `json:"payload"`
}

func (Order) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"order": reflect.TypeFor[orderOrder](), "none": reflect.TypeFor[struct{}]()}
}

// Knot's one case holds a Knot as its payload by value, so no finite
// value fills its request form.
type Knot struct {
	Kind    string          `json:"kind"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

type knotKnot struct {
	Payload Knot `json:"payload"`
}

func (Knot) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"knot": reflect.TypeFor[knotKnot]()}
}

// Note's extra is raw JSON behind a pointer: an answer may write it as
// null, a request may leave it out but never send it null, so its two forms
// share one declaration and draw apart.
type Note struct {
	Extra *json.RawMessage `json:"extra,omitempty"`
}

// NoteBatch is a request body only that holds Note's request form, and
// raw JSON whose null is data.
type NoteBatch struct {
	Notes []Note          `json:"notes"`
	Meta  json.RawMessage `json:"meta"`
}

// Mode is a closed set of strings.
type Mode string

// The Mode members.
const (
	ModeFast Mode = "fast"
	ModeSlow Mode = "slow"
)

// Values lists Mode's members, which httpwire's binder holds a Mode to.
func (Mode) Values() []string { return []string{string(ModeFast), string(ModeSlow)} }

// Reading is a request body only of scalars the binder reads by their Go
// type: a binary32 float, and a float, string, enum and integer each
// written as text by ,string.
type Reading struct {
	Temp  float32 `json:"temp"`
	Exact float64 `json:"exact,string"`
	Label string  `json:"label,string"`
	Mode  Mode    `json:"mode,string"`
	Count int64   `json:"count,string"`
}

// Flags is a set of one or two bools.
type Flags []bool

func (Flags) Set() bool { return true }

func (Flags) Count() (lo, hi int) { return 1, 2 }

// Tally is a request body only whose map keys take a domain: Mode's
// members, and Name's bytes.
type Tally struct {
	Votes map[Mode]int32 `json:"votes"`
	Notes map[Name]Name  `json:"notes"`
	Flags Flags          `json:"flags"`
	Ones  Ones           `json:"ones"`
}

// One takes the one value 5.
type One int8

func (One) Range() (lo, hi int64) { return 5, 5 }

// Ones is a set of One, which holds one item at most.
type Ones []One

func (Ones) Set() bool { return true }

// Bools3 is a set of three bools, which no value fills.
type Bools3 []bool

func (Bools3) Set() bool { return true }

func (Bools3) Count() (lo, hi int) { return 3, 3 }

// Triple holds a Bools3.
type Triple struct {
	Bits Bools3 `json:"bits"`
}

// MaybeTriple may leave its Bools3 out.
type MaybeTriple struct {
	Bits *Bools3 `json:"bits,omitempty"`
}

// Letter is one byte of text, of which there are 128.
type Letter string

func (Letter) Bytes() (lo, hi int) { return 1, 1 }

// Letters is a set of more Letters than there are.
type Letters []Letter

func (Letters) Set() bool { return true }

func (Letters) Count() (lo, hi int) { return 129, 200 }

// Alphabet holds Letters.
type Alphabet struct {
	Letters Letters `json:"letters"`
}

// Wide takes 2^20 + 1 values.
type Wide int32

func (Wide) Range() (lo, hi int64) { return 0, 1 << 20 }

// Spans is a set of more Wides than there are.
type Spans []Wide

func (Spans) Set() bool { return true }

func (Spans) Count() (lo, hi int) { return 1<<20 + 2, 1<<20 + 2 }

// Spread holds Spans.
type Spread struct {
	Spans Spans `json:"spans"`
}

// Atlas holds Dirs only as map values, which an empty map leaves out.
type Atlas struct {
	Dirs map[string]Dir `json:"dirs"`
}

// Parcel is a union whose raw contents each case types otherwise: a Box,
// which no request otherwise carries, a quoted int32, or a Null bool.
type Parcel struct {
	Kind     string          `json:"kind"`
	Contents json.RawMessage `json:"contents"`
}

type parcelBox struct {
	Contents Box `json:"contents"`
}

type parcelCount struct {
	Contents int32 `json:"contents,string"`
}

type parcelFlag struct {
	Contents httpwire.Null[bool] `json:"contents"`
}

func (Parcel) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{
		"box":   reflect.TypeFor[parcelBox](),
		"count": reflect.TypeFor[parcelCount](),
		"flag":  reflect.TypeFor[parcelFlag](),
	}
}

// Box is an answer whose label a request may leave out but never sends as
// null, and an answer may write as null.
type Box struct {
	Label *string `json:"label"`
}

// Chainlet is a union whose branch case types its raw next as a Chainlet
// and requires it, so a request's branch recurses and its leaf ends it,
// where an answer's branch ends at the raw next; a leaf's prev makes the
// answer form reach itself too.
type Chainlet struct {
	Kind string          `json:"kind"`
	Next json.RawMessage `json:"next,omitempty"`
	Prev *Chainlet       `json:"prev,omitempty"`
}

type chainletBranch struct {
	Next Chainlet `json:"next"`
}

type chainletLeaf struct {
	Prev *Chainlet `json:"prev,omitempty"`
}

func (Chainlet) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"branch": reflect.TypeFor[chainletBranch](), "leaf": reflect.TypeFor[chainletLeaf]()}
}

// ChainletBatch is a request body only that holds Chainlets.
type ChainletBatch struct {
	Chainlets []Chainlet `json:"chainlets"`
}

// Spiral's one case types its raw next as a Spiral, so no finite value
// fills its request form.
type Spiral struct {
	Kind string          `json:"kind"`
	Next json.RawMessage `json:"next"`
}

type spiralTurn struct {
	Next Spiral `json:"next"`
}

func (Spiral) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"turn": reflect.TypeFor[spiralTurn]()}
}

// Wrapped's cases type its raw v where wiregen cannot plan it: in an
// anonymous case struct, and as a struct the registry does not list.
type Wrapped struct {
	Kind string          `json:"kind"`
	V    json.RawMessage `json:"v"`
}

type wrappedLoose struct {
	V Unlisted `json:"v"`
}

// Unlisted is a struct no registry lists.
type Unlisted struct {
	N int32 `json:"n"`
}

func (Wrapped) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{
		"anon": reflect.TypeFor[struct {
			V int32 `json:"v"`
		}](),
		"loose": reflect.TypeFor[wrappedLoose](),
	}
}

// Deep's case holds its typed payload behind two pointers.
type Deep struct {
	Kind    string          `json:"kind"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

type deepItem struct {
	Payload **Item `json:"payload,omitempty"`
}

func (Deep) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"item": reflect.TypeFor[deepItem]()}
}

// BoxInput is a registered type whose name Box's request form would take
// were it published.
type BoxInput struct {
	Text string `json:"text"`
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
			{Name: "notes", Description: "Notes with raw extras."},
			{Name: "chainlets", Description: "Chains of chainlets."},
			{Name: "orders", Description: "Orders of items."},
			{Name: "parcels", Description: "Parcels of boxes and counts."},
			{Name: "readings", Description: "Scalar readings."},
			{Name: "tallies", Description: "Tallies by key."},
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
			{
				Name: "orders.send", Method: http.MethodPost, Path: "/orders/send", Access: public,
				Summary: "Send an order", Description: "Answers a fixed item.",
				Request: reflect.TypeFor[Order](), Response: item,
			},
			{
				Name: "notes.send", Method: http.MethodPost, Path: "/notes/send", Access: public,
				Summary: "Send notes", Description: "Answers an empty note.",
				Request: reflect.TypeFor[NoteBatch](), Response: reflect.TypeFor[Note](),
			},
			{
				Name: "readings.send", Method: http.MethodPost, Path: "/readings/send", Access: public,
				Summary: "Send a reading", Description: "Answers a fixed item.",
				Request: reflect.TypeFor[Reading](), Response: item,
			},
			{
				Name: "tallies.send", Method: http.MethodPost, Path: "/tallies/send", Access: public,
				Summary: "Send a tally", Description: "Answers a fixed item.",
				Request: reflect.TypeFor[Tally](), Response: item,
			},
			{
				Name: "parcels.send", Method: http.MethodPost, Path: "/parcels/send", Access: public,
				Summary: "Send a parcel", Description: "Answers an empty box.",
				Request: reflect.TypeFor[Parcel](), Response: reflect.TypeFor[Box](),
			},
			{
				Name: "chainlets.send", Method: http.MethodPost, Path: "/chainlets/send", Access: public,
				Summary: "Send chainlets", Description: "Answers a leaf.",
				Request: reflect.TypeFor[ChainletBatch](), Response: reflect.TypeFor[Chainlet](),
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
