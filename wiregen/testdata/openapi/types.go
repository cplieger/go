// Package openapi provides fixtures for wiregen's OpenAPI document tests.
package openapi

import (
	"encoding/json"
	"errors"
	"reflect"
	"time"
)

// Level is a uint8 enum whose zero has no wire name.
type Level uint8

// The levels; the zero is no level.
const (
	levelNone Level = iota
	LevelLow
	LevelHigh
)

// MarshalText names a level on the wire, refusing the zero.
func (l Level) MarshalText() ([]byte, error) {
	switch l {
	case LevelLow:
		return []byte("low"), nil
	case LevelHigh:
		return []byte("high"), nil
	}
	return nil, errors.New("invalid level")
}

// UnmarshalText reads a level's name.
func (l *Level) UnmarshalText(b []byte) error {
	switch string(b) {
	case "low":
		*l = LevelLow
	case "high":
		*l = LevelHigh
	default:
		return errors.New("invalid level")
	}
	return nil
}

var _ = levelNone

// Name is a bounded string.
type Name string

// Bytes bounds a Name in UTF-8 bytes.
func (Name) Bytes() (lo, hi int) { return 0, 510 }

// Code is a string with both byte ends.
type Code string

// Bytes bounds a Code from two to eight UTF-8 bytes.
func (Code) Bytes() (lo, hi int) { return 2, 8 }

// Coded carries a Code.
type Coded struct {
	Code Code `json:"code"`
}

// Limit is a bounded integer.
type Limit int

// Range bounds a Limit.
func (Limit) Range() (lo, hi int64) { return 1, 500 }

// Files is a bounded list of names.
type Files []Name

// Count bounds Files.
func (Files) Count() (lo, hi int) { return 1, 3 }

// ID is a row's id, within the integers a JavaScript number holds exactly.
type ID int64

// Range bounds an ID to ±(2^53 - 1).
func (ID) Range() (lo, hi int64) { return -(1<<53 - 1), 1<<53 - 1 }

// Item is one row, alike in both directions.
type Item struct {
	Name Name `json:"name"`
	ID   ID   `json:"id"`
}

// Shared crosses both ways, and a nil pointer is required in a response but
// optional in a request, so its two schemas differ.
type Shared struct {
	Hint *string `json:"hint"`
}

// Detail is a response body.
type Detail struct {
	Item    *Item             `json:"item"`
	Note    *string           `json:"note,omitempty"`
	Labels  map[string]string `json:"labels"`
	Raw     json.RawMessage   `json:"raw"`
	At      time.Time         `json:"at"`
	Items   []Item            `json:"items"`
	Blob    []byte            `json:"blob"`
	Shared  Shared            `json:"shared"`
	Count   uint32            `json:"count"`
	Level   Level             `json:"level"`
	Enabled bool              `json:"enabled"`
}

// Create is a request body.
type Create struct {
	Item   *Item             `json:"item"`
	Labels map[string]string `json:"labels"`
	Files  Files             `json:"files"`
	Tags   []string          `json:"tags,omitempty"`
	Shared Shared            `json:"shared"`
	Limit  Limit             `json:"limit"`
	Level  Level             `json:"level"`
}

// ItemParams are a path's placeholders.
type ItemParams struct {
	ID ID `json:"id"`
}

// Cursor names the item a list resumes after.
type Cursor string

// Bytes bounds a Cursor.
func (Cursor) Bytes() (lo, hi int) { return 0, 64 }

// ListQuery is a query string.
type ListQuery struct {
	Limit  *Limit `json:"limit,omitempty"`
	Cursor Cursor `json:"cursor"`
}

// Problem is the error envelope.
type Problem struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Tick is an event's data.
type Tick struct {
	Seq uint32 `json:"seq"`
}

// ShiftKind tags a Shift.
type ShiftKind string

// The shift kinds.
const (
	KindNone  ShiftKind = "none"
	KindShift ShiftKind = "shift"
)

// Shift is a union tagged by a string enum.
type Shift struct {
	Kind ShiftKind `json:"kind"`
	Ms   *int32    `json:"ms,omitempty"`
}

// Retime is a request carrying a union.
type Retime struct {
	Shift Shift `json:"shift"`
}

// Stamped is the answer to a retime.
type Stamped struct {
	At int32 `json:"at"`
}

// BadRange declares Range on a string.
type BadRange string

// Range bounds nothing a string has.
func (BadRange) Range() (lo, hi int64) { return 1, 2 }

// PtrBound has a pointer-receiver bound method.
type PtrBound string

// Bytes has a pointer receiver.
func (*PtrBound) Bytes() (lo, hi int) { return 0, 3 }

// Computed returns a value computed at run time.
type Computed string

// Bytes is not one return of constants.
func (Computed) Bytes() (lo, hi int) { n := 3; return 0, n }

// CrossedBytes declares byte ends that cross.
type CrossedBytes string

// Bytes is empty.
func (CrossedBytes) Bytes() (lo, hi int) { return 5, 1 }

// HugeBytes declares an upper end past JavaScript's safe integers.
type HugeBytes string

// Bytes ends past 2^53 - 1.
func (HugeBytes) Bytes() (lo, hi int) { return 0, 1 << 60 }

// WideBytes declares an upper end past 32 bits and within JavaScript's
// safe integers.
type WideBytes string

// Bytes ends at 2^40.
func (WideBytes) Bytes() (lo, hi int) { return 1, 1 << 40 }

// EmptyRange declares an empty range.
type EmptyRange int

// Range is empty.
func (EmptyRange) Range() (lo, hi int64) { return 5, 1 }

// TextRange is a string type declaring an empty Range.
type TextRange string

// Range is empty and bounds no integer.
func (TextRange) Range() (lo, hi int64) { return 5, 1 }

// SetScalar declares Set on a type that is no list.
type SetScalar string

// Set marks no list.
func (SetScalar) Set() bool { return true }

// FalseSet declares Set false.
type FalseSet []Name

// Set answers false, which makes no set.
func (FalseSet) Set() bool { return false }

// LevelSet is a set of a type that decodes from text itself.
type LevelSet []Level

// Set marks LevelSet a set.
func (LevelSet) Set() bool { return true }

// CodedSet is a set of structs.
type CodedSet []Coded

// Set marks CodedSet a set.
func (CodedSet) Set() bool { return true }

// InvertedNarrow is an int8 whose Range is empty and past its kind's.
type InvertedNarrow int8

// Range is inverted.
func (InvertedNarrow) Range() (lo, hi int64) { return 200, 150 }

// BytesSet declares Set on a byte slice, which is base64 text, no list.
type BytesSet []byte

// Set marks no list.
func (BytesSet) Set() bool { return true }

// Misbound gathers the refused bounds.
type Misbound struct {
	A BadRange       `json:"a"`
	B PtrBound       `json:"b"`
	C Computed       `json:"c"`
	D EmptyRange     `json:"d"`
	E TextRange      `json:"e"`
	F CrossedBytes   `json:"f"`
	G HugeBytes      `json:"g"`
	H SetScalar      `json:"h"`
	I FalseSet       `json:"i"`
	J LevelSet       `json:"j"`
	K CodedSet       `json:"k"`
	L BytesSet       `json:"l"`
	M InvertedNarrow `json:"m"`
}

// Names is a set of one to three names.
type Names []Name

// Count bounds Names.
func (Names) Count() (lo, hi int) { return 1, 3 }

// Set marks Names a set: order and repeats carry no meaning.
func (Names) Set() bool { return true }

// Tagged holds a set and an ordered list of the same members.
type Tagged struct {
	Tags  Names `json:"tags"`
	Order Files `json:"order"`
}

// Wide holds a string bounded past 32 bits.
type Wide struct {
	W WideBytes `json:"w"`
}

// Inner's request and response schemas differ: P is optional only in a
// request.
type Inner struct {
	P *int32 `json:"p"`
}

// Wrapper is reached from no endpoint and names a request-only type and a
// parameters-only type.
type Wrapper struct {
	I Inner      `json:"i"`
	Q ItemParams `json:"q"`
}

// RefNamed has a payload member named "$ref", a property name like any
// other inside a schema's properties.
type RefNamed struct {
	Ref string `json:"$ref"`
}

// Values lists ShiftKind's members.
func (ShiftKind) Values() []string {
	return []string{string(KindNone), string(KindShift)}
}

// Values lists Level's members.
func (Level) Values() []string { return []string{"low", "high"} }

type shiftBy struct {
	Ms *int32 `json:"ms,omitempty"`
}

// Cases names Shift's cases.
func (Shift) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"none": reflect.TypeFor[struct{}](), "shift": reflect.TypeFor[shiftBy]()}
}
