// Package wire is the manifest tests' fixture: two enums, one with a
// constant repeating a value and one with an unexported constant, a struct flattening embeds and aliases, and a
// union.
package wire

import "reflect"

type Status string

const (
	StatusActive  Status = "active"
	StatusDefault Status = "active"
	StatusBanned  Status = "banned"
)

func (Status) Values() []string { return []string{"active", "banned"} }

type Priority string

const (
	PriorityLow  Priority = "low"
	priorityHigh Priority = "high"
)

func (Priority) Values() []string { return []string{"low", "high"} }

type Meta struct {
	Rev int32 `json:"rev"`
}

type Base struct {
	Meta
	Created string `json:"created"`
}

type Extra struct {
	Flag bool `json:"flag"`
}

type Stamp = struct {
	At string `json:"at"`
}

type Note = struct {
	Text string `json:"text"`
}

type Badge struct {
	Color string `json:"color"`
}

type Mark = Badge

type User struct {
	Base
	*Extra
	Stamp
	*Note
	Mark
	ID     int32  `json:"id"`
	Name   string `json:"display-name"`
	Größe  int32  `json:"größe"`
	Status Status `json:"status"`
	Tag    string `json:"#tag"`
	One    int32  `json:"١"`
	Third  int32  `json:"٣d"`
	Label  string `json:"display name"`
}

type Event struct {
	Kind  string `json:"kind"`
	Only  int32  `json:"only,omitempty"`
	Both  string `json:"both,omitempty"`
	Other int32  `json:"other,omitempty"`
}

type Other struct {
	Note string `json:"note"`
}

type eventA struct {
	Only int32  `json:"only,omitempty"`
	Both string `json:"both,omitempty"`
}

type eventB struct {
	Both  string `json:"both,omitempty"`
	Other int32  `json:"other,omitempty"`
}

func (Event) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[eventA](), "b": reflect.TypeFor[eventB]()}
}
