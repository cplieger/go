// Package arbforms holds a table whose bodies draw their request forms:
// request-only bodies whose request form differs from the answer form,
// recursive and capped types a request reaches through a wrapper, request
// unions and unions both directions carry, among them cases holding their
// payload by value or behind two pointers, a named map payload, and raw
// members a case types as a struct only that member reaches, a quoted
// int32, a Null, a generic list or the union itself; binary32 and ,string
// scalars; maps keyed by an enum and by bounded text; and texts and sets at
// their bounds. The other types are declarations Generate refuses or reads
// apart, and texts and sets a test registers alone.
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
	// Big is number text a float64 need not hold.
	Big json.Number `json:"big,string"`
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

// Word is eight bytes of text.
type Word string

func (Word) Bytes() (lo, hi int) { return 8, 8 }

// Span is 2 to 64 bytes of text.
type Span string

func (Span) Bytes() (lo, hi int) { return 2, 64 }

// Glyphs is a set of every Letter.
type Glyphs []Letter

func (Glyphs) Set() bool { return true }

func (Glyphs) Count() (lo, hi int) { return 128, 128 }

// Bits is a set of both bools.
type Bits []bool

func (Bits) Set() bool { return true }

func (Bits) Count() (lo, hi int) { return 2, 2 }

// Digit is a decimal digit.
type Digit int8

func (Digit) Range() (lo, hi int64) { return 0, 9 }

// Digits is a set of every Digit.
type Digits []Digit

func (Digits) Set() bool { return true }

func (Digits) Count() (lo, hi int) { return 10, 10 }

// Modes is a set of every Mode.
type Modes []Mode

func (Modes) Set() bool { return true }

func (Modes) Count() (lo, hi int) { return 2, 2 }

// Names is a set of three Names.
type Names []Name

func (Names) Set() bool { return true }

func (Names) Count() (lo, hi int) { return 3, 3 }

// Tight is a request body only whose texts take exact or wide byte bounds
// and whose sets need every member, or three of very many.
type Tight struct {
	Letter Letter `json:"letter"`
	Word   Word   `json:"word"`
	Span   Span   `json:"span"`
	Glyphs Glyphs `json:"glyphs"`
	Bits   Bits   `json:"bits"`
	Digits Digits `json:"digits"`
	Modes  Modes  `json:"modes"`
	Names  Names  `json:"names"`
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

// Folio is 2^20 bytes of text.
type Folio string

func (Folio) Bytes() (lo, hi int) { return 1 << 20, 1 << 20 }

// Scroll is at most 2^20 bytes of text.
type Scroll string

func (Scroll) Bytes() (lo, hi int) { return 0, 1 << 20 }

// Leaf is 4096 bytes of text: long enough that a cost per byte shows, short
// enough that one stays cheap.
type Leaf string

func (Leaf) Bytes() (lo, hi int) { return 4096, 4096 }

// Leaves is a set of twelve Leaves, more than the ten items fast-check's
// default size draws, so every draw takes members from the ranks.
type Leaves []Leaf

func (Leaves) Set() bool { return true }

func (Leaves) Count() (lo, hi int) { return 12, 12 }

// Volume holds texts and a set whose bytes pass fast-check's size.
type Volume struct {
	Folio  Folio  `json:"folio"`
	Scroll Scroll `json:"scroll"`
	Leaves Leaves `json:"leaves"`
}

// Initials is a set of one or two Letters.
type Initials []Letter

func (Initials) Set() bool { return true }

func (Initials) Count() (lo, hi int) { return 1, 2 }

// Phrases is a set of one to three Spans, which take more than 2^53 - 1
// values.
type Phrases []Span

func (Phrases) Set() bool { return true }

func (Phrases) Count() (lo, hi int) { return 1, 3 }

// Picks holds a few items of a small and of a vast set.
type Picks struct {
	Initials Initials `json:"initials"`
	Phrases  Phrases  `json:"phrases"`
}

// Spelled holds one bounded text and no set.
type Spelled struct {
	Word Word `json:"word"`
}

// Tagset is a set of any strings.
type Tagset []string

func (Tagset) Set() bool { return true }

// Tagged holds a Tagset and no bounded text.
type Tagged struct {
	Tags Tagset `json:"tags"`
}

// Atlas holds Dirs only as map values, which an empty map leaves out.
type Atlas struct {
	Dirs map[string]Dir `json:"dirs"`
}

// Parcel is a union whose raw contents each case types otherwise: a Box,
// which no request otherwise carries, a list of Boxes through a generic case
// struct, a quoted int32, or a Null bool.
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

type parcelList[T any] struct {
	Contents []T `json:"contents"`
}

func (Parcel) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{
		"box":   reflect.TypeFor[parcelBox](),
		"boxes": reflect.TypeFor[parcelList[Box]](),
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

// Linklet is Chainlet without a leaf's prev: an answer's branch ends at its
// raw next, so only the request form reaches itself.
type Linklet struct {
	Kind string          `json:"kind"`
	Next json.RawMessage `json:"next,omitempty"`
}

type linkletBranch struct {
	Next Linklet `json:"next"`
}

func (Linklet) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"branch": reflect.TypeFor[linkletBranch](), "leaf": reflect.TypeFor[struct{}]()}
}

// Shelf is a named map of Items.
type Shelf map[string]Item

// Crate's stocked case holds a Shelf payload by value, so a request's
// stocked case sends it, a map or null.
type Crate struct {
	Kind    string          `json:"kind"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

type crateStocked struct {
	Payload Shelf `json:"payload"`
}

func (Crate) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"stocked": reflect.TypeFor[crateStocked](), "empty": reflect.TypeFor[struct{}]()}
}

// Bundle is a request body only of unions: Deep and Crate.
type Bundle struct {
	Deep  Deep  `json:"deep"`
	Crate Crate `json:"crate"`
}

// Scores is a named map both directions carry, whose value draws alike in
// each.
type Scores map[string]int32

// Labeled's tag is a Name, the one text with Bytes its draws hold, which
// each case fixes.
type Labeled struct {
	Kind Name `json:"kind"`
}

func (Labeled) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[struct{}](), "b": reflect.TypeFor[struct{}]()}
}

// Stamp writes text and reads none, so encoding/json cannot decode it.
type Stamp struct{}

func (Stamp) MarshalText() ([]byte, error) { return []byte("s"), nil }

// Stamped holds a Stamp.
type Stamped struct {
	At Stamp `json:"at"`
}

// Sealed's one case types its raw body as a Stamped, which only that member
// reaches.
type Sealed struct {
	Kind string          `json:"kind"`
	Body json.RawMessage `json:"body"`
}

type sealedStamped struct {
	Body Stamped `json:"body"`
}

func (Sealed) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"stamped": reflect.TypeFor[sealedStamped]()}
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

// Gilded's one case types its raw v as a GenericStamp, whose Range has
// type parameters.
type Gilded struct {
	Kind string          `json:"kind"`
	V    json.RawMessage `json:"v"`
}

type gildedStamp struct {
	V GenericStamp `json:"v"`
}

type GenericStamp int32

func (GenericStamp) Range[T any]() (lo, hi int64) { return 0, 9 }

func (Gilded) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"stamp": reflect.TypeFor[gildedStamp]()}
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
			{Name: "tights", Description: "Texts and sets at their bounds."},
			{Name: "bundles", Description: "Bundles of unions."},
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
				Name: "tights.send", Method: http.MethodPost, Path: "/tights/send", Access: public,
				Summary: "Send a tight", Description: "Answers a fixed item.",
				Request: reflect.TypeFor[Tight](), Response: item,
			},
			{
				Name: "bundles.send", Method: http.MethodPost, Path: "/bundles/send", Access: public,
				Summary: "Send a bundle", Description: "Answers a fixed item.",
				Request: reflect.TypeFor[Bundle](), Response: item,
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
