// Package instants holds a table whose rows carry a time.Time in the
// request and the answer: a body member, a map key, a list item, a map
// value, a pointer, a Null, a nested member, a union case's member, a path
// value, a query value, a query list's item, an optional query list's item
// and a header. HeaderTable carries one in a header alone, and the wrapper
// types take time.Time's methods at some places, where Generate refuses
// them.
package instants

import (
	"net/http"
	"reflect"
	"time"

	"github.com/cplieger/go/httpwire"
)

// Event crosses both ways: an instant member and a map keyed by instants.
type Event struct {
	Marks map[time.Time]string `json:"marks"`
	At    time.Time            `json:"at"`
}

// EventKey names an event by its instant in the path.
type EventKey struct {
	At time.Time `json:"at"`
}

// Window filters an event read by an instant, a list of instants and an
// optional one.
type Window struct {
	Days  Days      `json:"days"`
	After time.Time `json:"after"`
	Weeks Days      `json:"weeks,omitzero"`
}

// Days is a query list of one to three instants.
type Days []time.Time

// Count bounds Days to one to three instants.
func (Days) Count() (lo, hi int) { return 1, 3 }

// Since is the instant header an event read takes.
type Since struct {
	At time.Time `header:"Event-Since"`
}

// Spread crosses both ways with an instant inside each value form.
type Spread struct {
	ByName map[string]time.Time     `json:"by_name"`
	Ptr    *time.Time               `json:"ptr"`
	Maybe  httpwire.Null[time.Time] `json:"maybe"`
	Inner  Inner                    `json:"inner"`
	Items  []time.Time              `json:"items"`
	Mark   Mark                     `json:"mark"`
}

// Mark is a union whose at case holds an instant.
type Mark struct {
	At   time.Time `json:"at,omitzero"`
	Kind string    `json:"kind"`
}

type markAt struct {
	At time.Time `json:"at,omitzero"`
}

type markNone struct{}

// Cases names Mark's cases.
func (Mark) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"at": reflect.TypeFor[markAt](), "none": reflect.TypeFor[markNone]()}
}

// Inner nests an instant one member down.
type Inner struct {
	At time.Time `json:"at"`
}

// Note is an answer with no instant.
type Note struct {
	Text string `json:"text"`
}

// Stamp takes time.Time's methods through an embedded field.
type Stamp struct{ time.Time }

// StampKeys is keyed by Stamp, whose text writer and reader are time.Time's.
type StampKeys struct {
	Marks map[Stamp]string `json:"marks"`
}

// jsonTie declares JSON methods that tie with time.Time's, so a type
// embedding both promotes neither and crosses through text methods.
type jsonTie struct{}

// MarshalJSON writes an empty string.
func (jsonTie) MarshalJSON() ([]byte, error) { return []byte(`""`), nil }

// UnmarshalJSON reads nothing.
func (*jsonTie) UnmarshalJSON([]byte) error { return nil }

// ReadStamp writes its own text and reads through time.Time's
// UnmarshalText, promoted.
type ReadStamp struct {
	time.Time
	jsonTie
}

// AppendText writes the instant in RFC 3339.
func (s ReadStamp) AppendText(b []byte) ([]byte, error) {
	return s.AppendFormat(b, time.RFC3339Nano), nil
}

// ReadHolder holds a ReadStamp member.
type ReadHolder struct {
	At ReadStamp `json:"at"`
}

// ReadKeys is keyed by ReadStamp.
type ReadKeys struct {
	Marks map[ReadStamp]string `json:"marks"`
}

// URLStamp writes and reads its own JSON text, and parses URL text through
// time.Time's UnmarshalText, promoted.
type URLStamp struct {
	time.Time
	jsonTie
}

// AppendText writes the instant in RFC 3339.
func (s URLStamp) AppendText(b []byte) ([]byte, error) {
	return s.AppendFormat(b, time.RFC3339Nano), nil
}

// UnmarshalJSON reads a JSON string of RFC 3339 text.
func (s *URLStamp) UnmarshalJSON(b []byte) error {
	return s.Time.UnmarshalJSON(b)
}

// URLList is a query list of one to three URLStamp.
type URLList []URLStamp

// Count bounds URLList to one to three items.
func (URLList) Count() (lo, hi int) { return 1, 3 }

// URLParams takes URLStamp as a path argument.
type URLParams struct {
	V URLStamp `json:"v"`
}

// URLQuery takes URLStamp as a query argument.
type URLQuery struct {
	After URLStamp `json:"after"`
}

// URLDays takes a query list of URLStamp.
type URLDays struct {
	Days URLList `json:"days"`
}

// ReadSince takes ReadStamp as a header.
type ReadSince struct {
	At ReadStamp `header:"Event-Since"`
}

// WriteStamp writes through time.Time's AppendText, promoted, and reads
// its own text.
type WriteStamp struct {
	time.Time
	jsonTie
}

// UnmarshalText reads RFC 3339 text.
func (s *WriteStamp) UnmarshalText(b []byte) error {
	return s.Time.UnmarshalText(b)
}

// WriteHolder holds a WriteStamp member.
type WriteHolder struct {
	At WriteStamp `json:"at"`
}

// WriteItems holds WriteStamp list items.
type WriteItems struct {
	Items []WriteStamp `json:"items"`
}

// WriteMap is a named map of WriteStamp values.
type WriteMap map[string]WriteStamp

// WriteKeys is keyed by WriteStamp.
type WriteKeys struct {
	Marks map[WriteStamp]string `json:"marks"`
}

// WriteParams takes WriteStamp as a path argument.
type WriteParams struct {
	V WriteStamp `json:"v"`
}

// PtrStamp takes time.Time's text writer through an embedded pointer.
type PtrStamp struct {
	*time.Time
	jsonTie
}

// PtrHolder holds a PtrStamp member.
type PtrHolder struct {
	At PtrStamp `json:"at"`
}

var public = httpwire.Access{Class: httpwire.Public}

// Table answers a fresh, underived table of its three rows.
func Table() *httpwire.Table {
	c, err := httpwire.NewCatalog()
	if err != nil {
		panic(err)
	}
	return &httpwire.Table{
		Catalog: c,
		Prefix:  "/api",
		Areas: []httpwire.Area{
			{Name: "event", Description: "One event, by its instant."},
			{Name: "events", Description: "The events."},
		},
		Endpoints: []httpwire.Endpoint{
			{
				Name: "events.put", Method: http.MethodPost, Path: "/events/put", Access: public,
				Summary: "Save an event", Description: "Saves the event and answers it.",
				Request: reflect.TypeFor[Event](), Response: reflect.TypeFor[Event](),
			},
			{
				Name: "event.get", Method: http.MethodGet, Path: "/events/{at}", Access: public,
				Summary: "Read one event", Description: "Answers the event at the path's instant, after the query's and the header's.",
				Params: reflect.TypeFor[EventKey](), Query: reflect.TypeFor[Window](), Headers: reflect.TypeFor[Since](),
				Response: reflect.TypeFor[Event](),
			},
			{
				Name: "events.spread", Method: http.MethodPost, Path: "/events/spread", Access: public,
				Summary: "Save a spread", Description: "Saves the spread and answers it.",
				Request: reflect.TypeFor[Spread](), Response: reflect.TypeFor[Spread](),
			},
		},
	}
}

// HeaderTable answers a fresh, underived table of one row whose only
// instant is a header.
func HeaderTable() *httpwire.Table {
	c, err := httpwire.NewCatalog()
	if err != nil {
		panic(err)
	}
	return &httpwire.Table{
		Catalog: c,
		Prefix:  "/api",
		Areas:   []httpwire.Area{{Name: "note", Description: "One note."}},
		Endpoints: []httpwire.Endpoint{{
			Name: "note.get", Method: http.MethodGet, Path: "/note", Access: public,
			Summary: "Read the note", Description: "Answers the note written after the header's instant.",
			Headers: reflect.TypeFor[Since](), Response: reflect.TypeFor[Note](),
		}},
	}
}
