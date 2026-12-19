// Package unions provides tagged-union fixtures for wiregen's Union tests.
package unions

import (
	"encoding/json"
	"errors"
	"reflect"
)

// Kind names a Timing's shape.
type Kind uint8

// The Timing kinds; the zero is no kind.
const (
	KindIdentity Kind = iota + 1
	KindShift
	KindLinear
)

// MarshalText names a kind on the wire.
func (k Kind) MarshalText() ([]byte, error) {
	switch k {
	case KindIdentity:
		return []byte("identity"), nil
	case KindShift:
		return []byte("shift"), nil
	case KindLinear:
		return []byte("linear"), nil
	}
	return nil, errors.New("unknown kind")
}

// Timing is a union tagged by an enum.
type Timing struct {
	// Kind names the case.
	Kind Kind   `json:"kind"`
	Ms   *int32 `json:"ms,omitempty"`
	// Scale multiplies each instant.
	//
	// One leaves the timing unchanged.
	Scale    *float64 `json:"scale,omitempty"`
	OffsetMs *int32   `json:"offset_ms,omitempty"`
}

// Shape is a union tagged by a string.
type Shape struct {
	Type   string   `json:"type"`
	Radius float64  `json:"radius,omitempty"`
	Side   float64  `json:"side,omitempty"`
	Tags   []string `json:"tags"`
}

// LookupKey is one text value a Lookup carries.
type LookupKey string

// Bytes bounds a lookup value.
func (LookupKey) Bytes() (lo, hi int) { return 0, 64 }

// Lookup is a union whose every member is text a URL can carry.
type Lookup struct {
	By   LookupKey `json:"by"`
	ID   LookupKey `json:"id,omitempty"`
	Name LookupKey `json:"name,omitempty"`
}

// Holder holds unions as fields.
type Holder struct {
	Timing Timing  `json:"timing"`
	Shapes []Shape `json:"shapes"`
}

// Tree is a union that reaches itself.
type Tree struct {
	Type     string `json:"type"`
	Value    int32  `json:"value,omitempty"`
	Children []Tree `json:"children,omitempty"`
}

// ProtoTag is a union tagged by a field named __proto__.
type ProtoTag struct {
	Tag string `json:"__proto__"`
	N   int32  `json:"n,omitempty"`
}

// Untagged has no field a union could be tagged by.
type Untagged struct {
	Kind *string `json:"kind,omitempty"`
	Name string  `json:"name"`
}

// Command is a union whose tag selects the type its payload decodes as.
type Command struct {
	Type   string `json:"type"`
	ChatID string `json:"chat_id,omitempty"`
	// Payload is the command's argument, typed by its case.
	Payload json.RawMessage `json:"payload,omitempty"`
}

// CreateChat is the payload of a create command.
type CreateChat struct {
	Title string `json:"title"`
	Pin   bool   `json:"pin,omitempty"`
}

// Rename is the payload of a rename command.
type Rename struct {
	Name string `json:"name"`
}

// Nested is a payload type whose request schema differs from its response
// one: a decoder leaves a missing Note nil, so a request may omit it.
type Nested struct {
	Note  *string `json:"note"`
	Inner Rename  `json:"inner"`
}

// RequiredPayload has a payload encoding/json writes in every case.
type RequiredPayload struct {
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

// OmitZeroPayload has a payload omitzero drops when nil.
type OmitZeroPayload struct {
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload,omitzero"`
}

// PtrPayload has a payload behind a pointer, which omitempty drops only
// when the pointer is nil.
type PtrPayload struct {
	Type    string           `json:"type"`
	Payload *json.RawMessage `json:"payload,omitempty"`
}

// Custom is a struct encoding/json writes through its own MarshalJSON.
type Custom struct {
	Name string `json:"name"`
}

// MarshalJSON writes the name alone.
func (c Custom) MarshalJSON() ([]byte, error) { return json.Marshal(c.Name) }

// NotRaw has a payload field that is no json.RawMessage.
type NotRaw struct {
	Type    string `json:"type"`
	Payload string `json:"payload,omitempty"`
}

// Batch is a payload type that reaches its own union, BatchCommand, back.
type Batch struct {
	Commands []BatchCommand `json:"commands"`
}

// Checked is a union whose cases share an optional field some of them
// require.
type Checked struct {
	State   string          `json:"state"`
	Stored  *Stored         `json:"stored,omitempty"`
	Failure string          `json:"failure,omitempty"`
	Detail  json.RawMessage `json:"detail,omitempty"`
}

// Stored is where a checked copy is stored.
type Stored struct {
	Path string `json:"path"`
}

// Chain is a union whose case requires a field that reaches it back.
type Chain struct {
	Type  string `json:"type"`
	Next  *Chain `json:"next,omitempty"`
	Value int32  `json:"value,omitempty"`
}

// Loop is a union whose every case requires a field leading back to it,
// through Link.
type Loop struct {
	Type string `json:"type"`
	Link *Link  `json:"link,omitempty"`
}

// Link is a plain struct that requires a Loop.
type Link struct {
	Loop Loop `json:"loop"`
}

// Labeled is a union whose every case requires its name.
type Labeled struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// Parcel is a union whose cases share fields encoding/json writes as null
// when nil, or leaves out, and one case requires.
type Parcel struct {
	Kind   string   `json:"kind"`
	Data   []byte   `json:"data,omitempty"`
	Tags   []string `json:"tags,omitempty"`
	Labels Labels   `json:"labels,omitempty"`
}

// Labels is a named map a Parcel carries.
type Labels map[string]string

// Values lists Kind's members.
func (Kind) Values() []string { return []string{"identity", "shift", "linear"} }

// OmitEmptyPayload has a payload omitempty drops only when it is no bytes.
type OmitEmptyPayload struct {
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// NestedCommand is Command with its rename payload a Nested.
type NestedCommand struct {
	Type    string          `json:"type"`
	ChatID  string          `json:"chat_id,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// BatchCommand is Command with its create payload a Batch, which reaches
// Command back.
type BatchCommand struct {
	Type    string          `json:"type"`
	ChatID  string          `json:"chat_id,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// CustomCommand is Command with its create payload a Custom.
type CustomCommand struct {
	Type    string          `json:"type"`
	ChatID  string          `json:"chat_id,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// NoCases is a struct a Union names whose type has no Cases.
type NoCases struct {
	Kind string `json:"kind"`
	N    int32  `json:"n,omitempty"`
}

// Retagged is a union whose Cases names another tag than its Union.
type Retagged struct {
	A string `json:"a"`
	B string `json:"b,omitempty"`
}

// BadCase is a union whose Cases names a case that is no struct.
type BadCase struct {
	Kind string `json:"kind"`
}

// Presence is a union whose case structs state a member's presence other
// than it does.
type Presence struct {
	Kind string  `json:"kind"`
	Name string  `json:"name,omitempty"`
	Note *string `json:"note,omitempty"`
}

// PresenceStruct is a union whose struct member is optional by omitzero,
// while its case says omitempty, which leaves no struct out.
type PresenceStruct struct {
	Kind string `json:"kind"`
	When Stamp  `json:"when,omitzero"`
}

// Stamp is a struct member of PresenceStruct.
type Stamp struct {
	At int64 `json:"at"`
}

// PresenceQuoted is a union whose number travels inside a JSON string,
// while its case sends it bare.
type PresenceQuoted struct {
	Kind string `json:"kind"`
	N    int32  `json:"n,omitempty,string"`
}

// PresencePointer is Presence with a case whose note is no pointer.
type PresencePointer struct {
	Kind string  `json:"kind"`
	Name string  `json:"name,omitempty"`
	Note *string `json:"note,omitempty"`
}

// Promoted is a union whose Cases is promoted through an embedded pointer.
type Promoted struct {
	*CasesOnly
	Kind string `json:"kind"`
}

// CasesOnly has a Cases and no JSON members.
type CasesOnly struct{}

// Cases names one empty case.
func (CasesOnly) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[struct{}]()}
}

// PromotedPointerCases is a union whose pointer-receiver Cases is promoted
// through an embedded pointer, which its zero value holds nil.
type PromotedPointerCases struct {
	*PointerCases
	Kind string `json:"kind"`
}

// PointerCases has a Cases on the pointer receiver and no JSON members.
type PointerCases struct{}

// Cases names one empty case, without reading its receiver.
func (*PointerCases) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[struct{}]()}
}

// PromotedInterfaceCases is a union whose Cases is promoted through an
// embedded interface, which its zero value holds nil.
type PromotedInterfaceCases struct {
	casesSource
	Kind string `json:"kind"`
}

// casesSource is an interface holding Cases.
type casesSource interface {
	Cases() (string, map[string]reflect.Type)
}

// LoopBoth is a union whose every case requires a field leading back to
// it, through LinkBoth.
type LoopBoth struct {
	Type string    `json:"type"`
	Link *LinkBoth `json:"link,omitempty"`
}

// LinkBoth is a plain struct that requires a LoopBoth.
type LinkBoth struct {
	Loop LoopBoth `json:"loop"`
}

// Selfish is a union whose case embeds itself.
type Selfish struct {
	Kind string `json:"kind"`
	N    int32  `json:"n,omitempty"`
}

// RequiredCommand is Command whose create case always sends its payload.
type RequiredCommand struct {
	Type   string `json:"type"`
	ChatID string `json:"chat_id,omitempty"`
	// Payload is the command's argument, typed by its case.
	Payload json.RawMessage `json:"payload,omitempty"`
}

// PointerLoop is a union whose member is a pointer to itself.
type PointerLoop struct {
	Kind string      `json:"kind"`
	Loop SelfPointer `json:"loop,omitempty"`
}

// SelfPointer is a pointer to itself.
type SelfPointer *SelfPointer

// Terminal is a union whose case carries a member as another type at the
// same pointer depth.
type Terminal struct {
	Kind string `json:"kind"`
	Name string `json:"name,omitempty"`
}

// Cases names Terminal's one case.
func (Terminal) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[terminalName]()}
}

type terminalName struct {
	Name int32 `json:"name,omitempty"`
}

// TerminalRequired is a union whose case requires a member it carries as
// another type.
type TerminalRequired struct {
	Kind  string `json:"kind"`
	Count *int32 `json:"count,omitempty"`
}

// Cases names TerminalRequired's cases.
func (TerminalRequired) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[terminalRequiredCount](), "b": reflect.TypeFor[terminalRequiredNone]()}
}

type terminalRequiredCount struct {
	Count string `json:"count"`
}

type terminalRequiredNone struct{}

// TextInt writes its text through MarshalText and is read by its kind.
type TextInt int32

// MarshalText implements encoding.TextMarshaler.
func (TextInt) MarshalText() ([]byte, error) { return []byte("7"), nil }

// ReadQuoted is a union whose case quotes a member by ,string where it does
// not; only a read sees the quotes, since MarshalText writes both.
type ReadQuoted struct {
	Kind string  `json:"kind"`
	N    TextInt `json:"n"`
}

// Cases names ReadQuoted's one case.
func (ReadQuoted) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[readQuotedA]()}
}

type readQuotedA struct {
	N TextInt `json:"n,string"`
}

// RawQuoted is a union that holds a member as raw JSON, which its case
// describes as a quoted number.
type RawQuoted struct {
	Kind string          `json:"kind"`
	N    json.RawMessage `json:"n,omitempty"`
}

// Cases names RawQuoted's one case.
func (RawQuoted) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[rawQuotedA]()}
}

type rawQuotedA struct {
	N int32 `json:"n,omitempty,string"`
}
