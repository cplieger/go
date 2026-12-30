// Package wide holds a table whose bodies carry wide integers and types
// that cross one way or both, and Unbounded, whose integers' kinds no
// JavaScript number holds exactly.
package wide

import (
	"encoding/json"
	"net/http"
	"reflect"

	"github.com/cplieger/go/httpwire"
)

// SafeID is an id within the integers a JavaScript number holds exactly.
type SafeID int64

// Range bounds a SafeID to ±(2^53 - 1).
func (SafeID) Range() (lo, hi int64) { return -(1<<53 - 1), 1<<53 - 1 }

// Counter is an answer only: a bounded id and two counters as decimal text.
type Counter struct {
	Big  int64  `json:"big,string"`
	UBig uint64 `json:"ubig,string"`
	ID   SafeID `json:"id"`
}

// Item crosses both ways: the body a put sends and the answer it reads.
type Item struct {
	Name string `json:"name"`
	Tags []Tag  `json:"tags"`
}

// Tag crosses both ways, inside an Item and an Order.
type Tag struct {
	Label string `json:"label"`
}

// Order is a request only; a request may leave out its Ref, never null.
type Order struct {
	Ref  *Tag   `json:"ref"`
	Note string `json:"note"`
	Tag  Tag    `json:"tag"`
}

// Slots is a named map body keyed by an unsigned integer.
type Slots map[uint16]string

// Tally is a request and an answer whose wide integers cross as decimal
// text: a ,string member each, a signed one keeping its Range, wide
// collections through an element and a value type of their own, and
// integer map keys.
type Tally struct {
	Values map[string]Wide64 `json:"values"`
	Keys   map[uint64]string `json:"keys,omitempty"`
	Signed map[int8]bool     `json:"signed,omitempty"`
	List   []Wide64          `json:"list"`
	Big    int64             `json:"big,string"`
	UBig   uint64            `json:"ubig,string"`
	Day    Day               `json:"day,string"`
}

// Wide64 carries a uint64 inside a slice or map, where ,string does not
// reach.
type Wide64 struct {
	V uint64 `json:"v,string"`
}

// Day is a signed integer whose Range passes ±(2^53 - 1), sent as text.
type Day int64

// Range bounds a Day.
func (Day) Range() (lo, hi int64) { return -1 << 60, 1 << 60 }

// CounterID is a full-width counter id as decimal text: a path or query
// value past 2^53 - 1 is a string type.
type CounterID string

// Bytes bounds a CounterID to the 20 digits a uint64 takes.
func (CounterID) Bytes() (lo, hi int) { return 1, 20 }

// CounterKey names a counter by a full-width id in the path.
type CounterKey struct {
	ID CounterID `json:"id"`
}

// CounterSince filters a counter read by a full-width id.
type CounterSince struct {
	After CounterID `json:"after"`
}

// WideKey names a counter by a uint64 path value, which ends at 2^53 - 1.
type WideKey struct {
	ID uint64 `json:"id,string"`
}

// Wide declares a range past ±(2^53 - 1).
type Wide int64

// Range bounds a Wide.
func (Wide) Range() (lo, hi int64) { return 0, 1<<63 - 1 }

// Unbounded holds an integer of each shape whose kind passes ±(2^53 - 1) on
// a 64-bit target, and a Wide, whose Range does.
type Unbounded struct {
	Ptr    *int64            `json:"ptr"`
	Values map[string]uint64 `json:"values"`
	List   []int64           `json:"list"`
	I64    int64             `json:"i64"`
	U64    uint64            `json:"u64"`
	I      int               `json:"i"`
	U      uint              `json:"u"`
	P      uintptr           `json:"p"`
	Wide   Wide              `json:"wide"`
}

var public = httpwire.Access{Class: httpwire.Public}

// Table answers a fresh, underived table of the six rows.
func Table() *httpwire.Table {
	return &httpwire.Table{
		Catalog: emptyCatalog(),
		Prefix:  "/api",
		Areas: []httpwire.Area{
			{Name: "counter", Description: "One counter, by its id."},
			{Name: "counters", Description: "The counters."},
			{Name: "items", Description: "The items."},
			{Name: "orders", Description: "The orders."},
			{Name: "slots", Description: "The slots."},
			{Name: "tallies", Description: "The tallies."},
		},
		Endpoints: []httpwire.Endpoint{
			{
				Name: "counters.get", Method: http.MethodGet, Path: "/counters", Access: public,
				Summary: "Read the counters", Description: "Answers the counters.",
				Response: reflect.TypeFor[Counter](),
			},
			{
				Name: "counter.get", Method: http.MethodGet, Path: "/counters/{id}", Access: public,
				Summary: "Read one counter", Description: "Answers the counter the id names, after the query's id.",
				Params: reflect.TypeFor[CounterKey](), Query: reflect.TypeFor[CounterSince](), Response: reflect.TypeFor[Counter](),
			},
			{
				Name: "items.put", Method: http.MethodPost, Path: "/items/put", Access: public,
				Summary: "Save an item", Description: "Saves the item and answers it.",
				Request: reflect.TypeFor[Item](), Response: reflect.TypeFor[Item](),
			},
			{
				Name: "tallies.put", Method: http.MethodPost, Path: "/tallies/put", Access: public,
				Summary: "Save a tally", Description: "Saves the tally and answers it.",
				Request: reflect.TypeFor[Tally](), Response: reflect.TypeFor[Tally](),
			},
			{
				Name: "slots.put", Method: http.MethodPost, Path: "/slots/put", Access: public,
				Summary: "Save the slots", Description: "Saves the slots and answers them.",
				Request: reflect.TypeFor[Slots](), Response: reflect.TypeFor[Slots](),
			},
			{
				Name: "orders.place", Method: http.MethodPost, Path: "/orders/place", Access: public,
				Summary: "Place an order", Description: "Places the order and answers the counters.",
				Request: reflect.TypeFor[Order](), Response: reflect.TypeFor[Counter](),
			},
		},
	}
}

// Cmd is a request body the registry declares a union tagged by type: the
// send case alone carries a wide chat id, and the post case's payload is a
// Wide64.
type Cmd struct {
	Payload *json.RawMessage `json:"payload,omitempty"`
	Type    string           `json:"type"`
	ChatID  int64            `json:"chat_id,string,omitempty"`
}

// CmdTable answers a fresh, underived table of one row taking a Cmd.
func CmdTable() *httpwire.Table {
	return &httpwire.Table{
		Catalog: emptyCatalog(),
		Prefix:  "/api",
		Areas:   []httpwire.Area{{Name: "cmds", Description: "Commands the counters run."}},
		Endpoints: []httpwire.Endpoint{{
			Name: "cmds.send", Method: http.MethodPost, Path: "/cmds/send", Access: public,
			Summary: "Send a command", Description: "Runs the command and answers the counters.",
			Request: reflect.TypeFor[Cmd](), Response: reflect.TypeFor[Counter](),
		}},
	}
}

// emptyCatalog is httpwire's built-in catalog, which never fails to build.
func emptyCatalog() *httpwire.Catalog {
	c, err := httpwire.NewCatalog()
	if err != nil {
		panic(err)
	}
	return c
}

type cmdSend struct {
	ChatID int64 `json:"chat_id,string,omitempty"`
}

type cmdPost struct {
	Payload *Wide64 `json:"payload,omitempty"`
}

// Cases names Cmd's cases: send carries a chat, post a Wide64 payload.
func (Cmd) Cases() (string, map[string]reflect.Type) {
	return "type", map[string]reflect.Type{"send": reflect.TypeFor[cmdSend](), "post": reflect.TypeFor[cmdPost](), "ping": reflect.TypeFor[struct{}]()}
}
