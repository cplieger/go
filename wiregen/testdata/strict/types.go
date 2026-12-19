// Package strict provides fixtures for the fields Generate refuses and the
// opaque or string-encoded types it accepts.
package strict

import (
	"encoding"
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"os"
	"reflect"
	"time"

	"github.com/cplieger/go/httpwire"
)

// HasDuration carries a time.Duration, which encoding/json writes as integer
// nanoseconds.
type HasDuration struct {
	Timeout time.Duration `json:"timeout"`
}

// Unknowns holds one field of each shape with no checked TS type.
type Unknowns struct {
	Any    any               `json:"any"`
	Iface  fmt.Stringer      `json:"iface"`
	Inline struct{ X int32 } `json:"inline"`
}

// Level encodes through a value-receiver MarshalText.
type Level int

// MarshalText implements encoding.TextMarshaler.
func (l Level) MarshalText() ([]byte, error) { return fmt.Appendf(nil, "L%d", int(l)), nil }

// Opaque holds the accepted opaque and text-encoded fields.
type Opaque struct {
	Raw   json.RawMessage `json:"raw"`
	Value jsontext.Value  `json:"value"`
	Level Level           `json:"level"`
	ByLvl map[Level]int32 `json:"by_level"`
}

// Custom writes its own JSON shape.
type Custom struct{ v int }

// MarshalJSON implements json.Marshaler.
func (c *Custom) MarshalJSON() ([]byte, error) { return json.Marshal(c.v) }

// PtrText has a pointer-receiver MarshalText, which encoding/json skips for a
// non-addressable value.
type PtrText int

// MarshalText implements encoding.TextMarshaler on *PtrText.
func (p *PtrText) MarshalText() ([]byte, error) { return []byte("p"), nil }

// Base is embedded so a refused promoted field's path runs through it.
type Base struct {
	Timeout time.Duration `json:"timeout"`
}

// Exotic holds the remaining refused shapes.
type Exotic struct {
	Base
	Items   []any              `json:"items"`
	ByFloat map[float64]string `json:"by_float"`
	Ch      chan int32         `json:"ch"`
	Fn      func()             `json:"fn"`
	Cplx    complex128         `json:"cplx"`
	Fixed   [4]int32           `json:"fixed"`
	Custom  Custom             `json:"custom"`
	Text    PtrText            `json:"text"`
	Nested  map[string][]any   `json:"nested"`
	Skipped any                `json:"-"`
}

// T has an untagged exported field.
type T struct{ Value string }

// Tagged has only tagged fields.
type Tagged struct {
	Value string `json:"value"`
}

// JSONObj is registered but encodes through MarshalJSON.
type JSONObj struct {
	A string `json:"a"`
}

// MarshalJSON implements json.Marshaler.
func (JSONObj) MarshalJSON() ([]byte, error) { return []byte(`"x"`), nil }

// TextObj is registered but encodes through a value-receiver MarshalText.
type TextObj struct {
	B int32 `json:"b"`
}

// MarshalText implements encoding.TextMarshaler.
func (TextObj) MarshalText() ([]byte, error) { return []byte("t"), nil }

// Stamped embeds time.Time, whose promoted MarshalJSON encodes the whole
// struct as a time.
type Stamped struct {
	time.Time
	Note string `json:"note"`
}

// HoldsMarshalers names the registered marshaler types.
type HoldsMarshalers struct {
	O JSONObj `json:"o"`
	T TextObj `json:"t"`
}

// Misleading has a MarshalText of the wrong signature, which is no
// encoding.TextMarshaler, so encoding/json writes its fields.
type Misleading struct {
	Value string `json:"value"`
}

// MarshalText is not encoding.TextMarshaler's method.
func (Misleading) MarshalText() string { return "m" }

// MisleadingName is a string with a MarshalText of the wrong signature, so
// encoding/json writes the string itself.
type MisleadingName string

// MarshalText is not encoding.TextMarshaler's method.
func (MisleadingName) MarshalText() string { return "m" }

// Hex16 is a fixed-size array that encodes through a value MarshalText.
type Hex16 [16]byte

// MarshalText implements encoding.TextMarshaler.
func (h Hex16) MarshalText() ([]byte, error) { return fmt.Appendf(nil, "%x", h[:]), nil }

// Raw16 is a bare fixed-size array.
type Raw16 [16]byte

// MisleadingKey has a wrong-signature MarshalText, so it is no map key.
type MisleadingKey struct{ K int }

// MarshalText is not encoding.TextMarshaler's method.
func (MisleadingKey) MarshalText() string { return "k" }

// Codecs holds the marshaler shapes encoding/json reads by interface.
type Codecs struct {
	Item  Misleading             `json:"item"`
	Name  MisleadingName         `json:"name"`
	ID    Hex16                  `json:"id"`
	Raw   Raw16                  `json:"raw"`
	ByKey map[MisleadingKey]bool `json:"by_key"`
}

// Digit is a bounded integer.
type Digit int

// Range bounds a Digit.
func (Digit) Range() (lo, hi int64) { return 0, 9 }

// Quoted holds the ,string option on every shape.
type Quoted struct {
	N      int     `json:"n,string"`
	P      *int    `json:"p,string"`
	Values []int   `json:"values,string"`
	PP     **int   `json:"pp,string"`
	Lvl    Level   `json:"lvl,string"`
	F      float64 `json:"f,string"`
	D      Digit   `json:"d,string"`
}

// Named holds tag names every encoding/json reads alike.
type Named struct {
	Punct string `json:"a-b.c:d"`
	Space string `json:"a b"`
	Plain string `json:"plain"`
}

// BadNames holds tag names encoding/json versions read differently.
type BadNames struct {
	Escaped string `json:"a\\b"`
	Quote   string `json:"q\"b"`
	Euro    string `json:"€"`
}

// TextArray holds the accepted counterparts of Codecs' refused fields.
type TextArray struct {
	ID   Hex16          `json:"id"`
	Name MisleadingName `json:"name"`
}

// Loud is a string enum whose MarshalText writes something other than its
// value.
type Loud string

// LoudOne is Loud's member.
const LoudOne Loud = "one"

// MarshalText implements encoding.TextMarshaler.
func (l Loud) MarshalText() ([]byte, error) { return []byte("ONE"), nil }

// Coded is an integer enum that also implements json.Marshaler.
type Coded uint8

// CodedOne is Coded's member.
const CodedOne Coded = 1

// MarshalText implements encoding.TextMarshaler.
func (Coded) MarshalText() ([]byte, error) { return []byte("one"), nil }

// MarshalJSON implements json.Marshaler.
func (Coded) MarshalJSON() ([]byte, error) { return []byte(`1`), nil }

// HoldsJSON names an unregistered type that encodes through MarshalJSON.
type HoldsJSON struct {
	O JSONObj `json:"o"`
}

// Builtins holds the marshaler types wiregen writes itself.
type Builtins struct {
	At  time.Time       `json:"at"`
	Raw json.RawMessage `json:"raw"`
}

// Values lists Loud's members.
func (Loud) Values() []string {
	return []string{string(LoudOne)}
}

// Values lists Coded's members.
func (Coded) Values() []string { return []string{"one"} }

// Appended writes its text through AppendText alone, which encoding/json
// calls before MarshalText.
type Appended int

// AppendText implements encoding.TextAppender.
func (a Appended) AppendText(b []byte) ([]byte, error) { return fmt.Appendf(b, "a%d", int(a)), nil }

// Streamed writes its own form through MarshalJSONTo alone.
type Streamed int32

// MarshalJSONTo implements json/v2's MarshalerTo.
func (s Streamed) MarshalJSONTo(e *jsontext.Encoder) error { return e.WriteToken(jsontext.String("s")) }

// V2Methods holds a field of each json/v2 and TextAppender writer.
type V2Methods struct {
	Appended Appended `json:"appended"`
	Streamed Streamed `json:"streamed"`
}

// HoldsAppended holds an AppendText type alone, which generates.
type HoldsAppended struct {
	Appended Appended `json:"appended"`
}

// encoder stands for jsontext.Encoder in AliasStreamed's signature.
type encoder = jsontext.Encoder

// AliasStreamed writes its own form through MarshalJSONTo alone, its
// parameter named through an alias.
type AliasStreamed int32

// MarshalJSONTo implements json/v2's MarshalerTo.
func (s AliasStreamed) MarshalJSONTo(e *encoder) error { return e.WriteToken(jsontext.String("s")) }

// HoldsAliasStreamed holds an AliasStreamed.
type HoldsAliasStreamed struct {
	Streamed AliasStreamed `json:"streamed"`
}

// ReadsJSON writes its plain shape and reads through UnmarshalJSON, which
// reads only a JSON string, so it refuses the object it writes.
type ReadsJSON struct {
	A string `json:"a"`
}

// UnmarshalJSON implements json.Unmarshaler.
func (r *ReadsJSON) UnmarshalJSON(b []byte) error { return json.Unmarshal(b, &r.A) }

// TextReadsJSON writes its text through MarshalText and reads through
// UnmarshalJSON.
type TextReadsJSON int

// MarshalText implements encoding.TextMarshaler.
func (TextReadsJSON) MarshalText() ([]byte, error) { return []byte("t"), nil }

// UnmarshalJSON implements json.Unmarshaler.
func (t *TextReadsJSON) UnmarshalJSON([]byte) error { *t = 1; return nil }

// HoldsOtherReaders holds a ReadsJSON and a TextReadsJSON.
type HoldsOtherReaders struct {
	Plain ReadsJSON     `json:"plain"`
	Text  TextReadsJSON `json:"text"`
}

// PtrAppend's preferred writer, AppendText on the pointer, needs an address;
// its value's MarshalText spells it otherwise.
type PtrAppend int

// AppendText implements encoding.TextAppender on *PtrAppend.
func (p *PtrAppend) AppendText(b []byte) ([]byte, error) { return append(b, 'p'), nil }

// MarshalText implements encoding.TextMarshaler.
func (PtrAppend) MarshalText() ([]byte, error) { return []byte("v"), nil }

// UnmarshalText implements encoding.TextUnmarshaler.
func (p *PtrAppend) UnmarshalText([]byte) error { *p = 1; return nil }

// Addressed holds the two writers that need an address where encoding/json
// addresses them: behind a pointer and as a slice item.
type Addressed struct {
	Text    *PtrText    `json:"text"`
	Texts   []PtrText   `json:"texts"`
	Append  *PtrAppend  `json:"append"`
	Appends []PtrAppend `json:"appends"`
}

// AppendsOnly holds PtrAppend where encoding/json addresses it, read back
// through its UnmarshalText.
type AppendsOnly struct {
	Append  *PtrAppend  `json:"append"`
	Appends []PtrAppend `json:"appends"`
}

// Unaddressed holds them where encoding/json may not address them.
type Unaddressed struct {
	Text    PtrText                   `json:"text"`
	Append  PtrAppend                 `json:"append"`
	ByKey   map[string]PtrText        `json:"by_key"`
	Null    httpwire.Null[PtrText]    `json:"null"`
	NullPtr *httpwire.Null[PtrAppend] `json:"null_ptr"`
	Nulls   []httpwire.Null[PtrText]  `json:"nulls"`
}

// Inner writes its text through a value MarshalText and reads it through
// a pointer UnmarshalText.
type Inner struct{ N int32 }

// MarshalText implements encoding.TextMarshaler.
func (Inner) MarshalText() ([]byte, error) { return []byte("i"), nil }

// UnmarshalText implements encoding.TextUnmarshaler.
func (i *Inner) UnmarshalText([]byte) error { i.N = 1; return nil }

// ViaPointer has Inner's text methods through an embedded pointer, which may
// be nil.
type ViaPointer struct{ *Inner }

// ViaValue has them through Inner embedded by value.
type ViaValue struct{ Inner }

// ViaInterface has MarshalText through an embedded interface.
type ViaInterface struct{ encoding.TextMarshaler }

// Reader reads a text through its pointer UnmarshalText.
type Reader struct{}

// UnmarshalText implements encoding.TextUnmarshaler.
func (*Reader) UnmarshalText([]byte) error { return nil }

// OwnWriter writes its own text and reads it through Reader's UnmarshalText,
// which an embedded pointer promotes.
type OwnWriter struct{ *Reader }

// MarshalText implements encoding.TextMarshaler.
func (OwnWriter) MarshalText() ([]byte, error) { return []byte("o"), nil }

// Embeds holds the promoted text methods.
type Embeds struct {
	Ptr     ViaPointer           `json:"ptr"`
	Value   ViaValue             `json:"value"`
	Iface   ViaInterface         `json:"iface"`
	Own     OwnWriter            `json:"own"`
	ByPtr   map[ViaPointer]int32 `json:"by_ptr"`
	ByValue map[ViaValue]int32   `json:"by_value"`
}

// EmbedsAccepted holds the promoted text methods Generate accepts in an
// answer.
type EmbedsAccepted struct {
	Value   ViaValue           `json:"value"`
	Own     OwnWriter          `json:"own"`
	ByValue map[ViaValue]int32 `json:"by_value"`
}

// Spelled is an integer enum whose AppendText and MarshalText spell its
// members differently; encoding/json writes AppendText's.
type Spelled uint8

// SpelledOne is Spelled's member.
const SpelledOne Spelled = 1

// MarshalText implements encoding.TextMarshaler.
func (Spelled) MarshalText() ([]byte, error) { return []byte("m"), nil }

// AppendText implements encoding.TextAppender.
func (Spelled) AppendText(b []byte) ([]byte, error) { return append(b, 'a'), nil }

// Values lists Spelled's members.
func (Spelled) Values() []string { return []string{"m"} }

// PtrEnum is an integer enum whose MarshalText is on the pointer alone.
type PtrEnum uint8

// PtrEnumOne is PtrEnum's member.
const PtrEnumOne PtrEnum = 1

// MarshalText implements encoding.TextMarshaler on *PtrEnum.
func (*PtrEnum) MarshalText() ([]byte, error) { return []byte("one"), nil }

// Values lists PtrEnum's members.
func (PtrEnum) Values() []string { return []string{"one"} }

// GenericStreamed's MarshalJSONTo has a type parameter, so it satisfies no
// interface and encoding/json writes the type by its kind.
type GenericStreamed int32

// MarshalJSONTo is generic, so encoding/json never calls it.
func (GenericStreamed) MarshalJSONTo[T any](e *jsontext.Encoder) error { return nil }

// HoldsGenericStreamed holds a GenericStreamed.
type HoldsGenericStreamed struct {
	Generic GenericStreamed `json:"generic"`
}

// ClosedText is a string that lists its members.
type ClosedText string

// Values lists ClosedText's members.
func (ClosedText) Values() []string { return []string{"a"} }

// ClosedNumber is an integer that lists its members.
type ClosedNumber int32

// Values lists ClosedNumber's members.
func (ClosedNumber) Values() []string { return []string{"1"} }

// ClosedPointer lists its members on its pointer alone.
type ClosedPointer string

// Values lists ClosedPointer's members.
func (*ClosedPointer) Values() []string { return []string{"p"} }

// ClosedValues lists members, which ClosedPromoted's embed promotes.
type ClosedValues struct{}

// Values lists ClosedValues's members.
func (ClosedValues) Values() []string { return []string{"v"} }

// ClosedPromoted has ClosedValues's Values through an embed.
type ClosedPromoted struct {
	ClosedValues
	N int32 `json:"n"`
}

// ClosedByte is a uint8 that lists its members.
type ClosedByte uint8

// Values lists ClosedByte's members.
func (ClosedByte) Values() []string { return []string{"b"} }

// ClosedUnion names its cases.
type ClosedUnion struct {
	Kind string `json:"kind"`
}

// Cases names ClosedUnion's one case.
func (ClosedUnion) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[struct{}]()}
}

// Closed holds the closed sets Generate refuses unless each is registered.
type Closed struct {
	Text     ClosedText     `json:"text"`
	Number   ClosedNumber   `json:"number"`
	OnPtr    ClosedPointer  `json:"on_ptr"`
	Promoted ClosedPromoted `json:"promoted"`
	Bytes    []ClosedByte   `json:"bytes"`
	Union    ClosedUnion    `json:"union"`
}

// JSONText is a bounded string read through UnmarshalJSON alone, which no
// URL argument's text reaches.
type JSONText string

// UnmarshalJSON implements json.Unmarshaler.
func (t *JSONText) UnmarshalJSON(b []byte) error { return json.Unmarshal(b, (*string)(t)) }

// Bytes bounds a JSONText.
func (JSONText) Bytes() (lo, hi int) { return 1, 64 }

// QueryJSONText is a Query type holding a JSONText.
type QueryJSONText struct {
	Q JSONText `json:"q,omitempty"`
}

// FromEnv is a string enum whose Values reads the environment: it lists the
// WIREGEN_CANARY_TOKEN value twice when that is set, and one member when not.
type FromEnv string

// Values lists FromEnv's members from the environment.
func (FromEnv) Values() []string {
	if v := os.Getenv("WIREGEN_CANARY_TOKEN"); v != "" {
		return []string{v, v}
	}
	return []string{"unset"}
}

// StreamPair writes through MarshalJSONTo, which encoding/json prefers to
// its MarshalJSON, and reads through UnmarshalJSONFrom over UnmarshalJSON.
type StreamPair int32

// MarshalJSONTo implements json/v2's MarshalerTo.
func (StreamPair) MarshalJSONTo(e *jsontext.Encoder) error { return e.WriteValue(jsontext.Value("0")) }

// MarshalJSON implements json.Marshaler.
func (StreamPair) MarshalJSON() ([]byte, error) { return []byte("0"), nil }

// UnmarshalJSONFrom implements json/v2's UnmarshalerFrom.
func (*StreamPair) UnmarshalJSONFrom(d *jsontext.Decoder) error { _, err := d.ReadValue(); return err }

// UnmarshalJSON implements json.Unmarshaler.
func (*StreamPair) UnmarshalJSON([]byte) error { return nil }

// PtrStream's preferred writer, MarshalJSONTo on the pointer, needs an
// address over its value MarshalJSON.
type PtrStream int32

// MarshalJSONTo implements json/v2's MarshalerTo on *PtrStream.
func (*PtrStream) MarshalJSONTo(e *jsontext.Encoder) error { return e.WriteValue(jsontext.Value("0")) }

// MarshalJSON implements json.Marshaler.
func (PtrStream) MarshalJSON() ([]byte, error) { return []byte("0"), nil }

// ClosedBoth is a string enum that also declares Cases.
type ClosedBoth string

// Values lists ClosedBoth's members.
func (ClosedBoth) Values() []string { return []string{"x"} }

// Cases names one case.
func (ClosedBoth) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[struct{}]()}
}

// ClosedIface is an interface that lists members.
type ClosedIface interface{ Values() []string }

// HoldsClosedIface holds a ClosedIface.
type HoldsClosedIface struct {
	Iface ClosedIface `json:"iface"`
}

// WideRange is an int8 whose Range passes int8's.
type WideRange int8

// Range bounds a WideRange past int8's range.
func (WideRange) Range() (lo, hi int64) { return 1, 1000 }

// HoldsWideRange holds a WideRange.
type HoldsWideRange struct {
	N WideRange `json:"n"`
}
