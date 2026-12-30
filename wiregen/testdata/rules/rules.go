// Package rules holds the declarations the rule harness runs through
// httpwire's Derive and through wiregen: each Case type is one row's body,
// each other type one rule declaration, read where the binder reads it.
package rules

import (
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strconv"
	"strings"

	"github.com/cplieger/go/httpwire"
)

// Bounds a text: Bytes on its own value, published.
type Name string

func (Name) Bytes() (lo, hi int) { return 1, 8 }

type CaseOwnBytes struct {
	V Name `json:"v"`
}

// Size is an alias, so Bytes keeps the binder's signature.
type Size = int

type AliasName string

func (AliasName) Bytes() (lo, hi Size) { return 1, 4 }

type CaseAliasBytes struct {
	V AliasName `json:"v"`
}

// Width is a type of its own, so this Bytes is no rule.
type Width int

type WidthName string

func (WidthName) Bytes() (lo, hi Width) { return 1, 4 }

type CaseDefinedResult struct {
	V WidthName `json:"v"`
}

// Digest's Bytes and Flags' Set have other signatures: no rule.
type Digest string

func (d Digest) Bytes() []byte { return []byte(d) }

type Flags []string

func (f *Flags) Set(v string) error { *f = append(*f, v); return nil }

type CaseOtherSignatures struct {
	D Digest `json:"d"`
	F Flags  `json:"f"`
}

// PtrName's Bytes is on the pointer, which the binder does not read.
type PtrName string

func (*PtrName) Bytes() (lo, hi int) { return 1, 8 }

type CasePointerReceiver struct {
	V PtrName `json:"v"`
}

// Limit bounds the text of a type that embeds it.
type Limit struct{}

func (Limit) Bytes() (lo, hi int) { return 1, 2 }

// ValueToken reaches Limit's Bytes through a value: the binder reads it.
type ValueToken struct{ Limit }

func (ValueToken) MarshalText() ([]byte, error) { return []byte("ab"), nil }

// PtrToken reaches it through a pointer, which the binder does not read.
type PtrToken struct{ *Limit }

func (PtrToken) MarshalText() ([]byte, error) { return []byte("abc"), nil }

// Bounder is an interface IfaceToken embeds, which the binder does not
// read a rule through either.
type Bounder interface{ Bytes() (lo, hi int) }

type IfaceToken struct{ Bounder }

func (IfaceToken) MarshalText() ([]byte, error) { return []byte("abc"), nil }

type CaseValuePromoted struct {
	V ValueToken `json:"v"`
}

type CasePointerPromoted struct {
	V PtrToken `json:"v"`
}

type CaseInterfacePromoted struct {
	V IfaceToken `json:"v"`
}

// The rules on a value of the wrong form.
type RangeText string

func (RangeText) Range() (lo, hi int64) { return 1, 2 }

type BytesNumber int16

func (BytesNumber) Bytes() (lo, hi int) { return 1, 2 }

type CountText string

func (CountText) Count() (lo, hi int) { return 1, 2 }

type SetText string

func (SetText) Set() bool { return true }

// TextWide writes an int8 as text, so its Range is misplaced, and past the
// kind besides.
type TextWide int8

func (TextWide) MarshalText() ([]byte, error) { return []byte("w"), nil }

func (TextWide) Range() (lo, hi int64) { return 1, 1000 }

type CaseWrongForm struct {
	R RangeText   `json:"r"`
	B BytesNumber `json:"b"`
	C CountText   `json:"c"`
	S SetText     `json:"s"`
	W TextWide    `json:"w"`
}

// Range on a number no signed integer holds.
type RangeUint uint16

func (RangeUint) Range() (lo, hi int64) { return 1, 2 }

type RangeFloat float64

func (RangeFloat) Range() (lo, hi int64) { return 1, 2 }

type RangeWide int8

func (RangeWide) Range() (lo, hi int64) { return 1, 1000 }

type RangeLow int8

func (RangeLow) Range() (lo, hi int64) { return -1000, 1 }

type RangeEmpty int32

func (RangeEmpty) Range() (lo, hi int64) { return 5, 1 }

// An empty Range past its kind is refused as empty alone.
type RangeInvertedWide int8

func (RangeInvertedWide) Range() (lo, hi int64) { return 200, 150 }

type CaseRanges struct {
	U RangeUint         `json:"u"`
	F RangeFloat        `json:"f"`
	W RangeWide         `json:"w"`
	L RangeLow          `json:"l"`
	E RangeEmpty        `json:"e"`
	I RangeInvertedWide `json:"i"`
}

// What wiregen reads from source, which the binder runs: a body that is one
// return of constants, and an end a TypeScript number literal holds.
type Computed string

func (Computed) Bytes() (lo, hi int) { n := 3; return 0, n }

type HugeBytes string

func (HugeBytes) Bytes() (lo, hi int) { return 0, 1 << 60 }

type CaseSourceLimits struct {
	C Computed  `json:"c"`
	H HugeBytes `json:"h"`
}

// Ends no value can meet.
type BytesInverted string

func (BytesInverted) Bytes() (lo, hi int) { return 5, 1 }

type BytesNegative string

func (BytesNegative) Bytes() (lo, hi int) { return -1, 3 }

type BytesZero string

func (BytesZero) Bytes() (lo, hi int) { return 0, 0 }

type CountInverted []string

func (CountInverted) Count() (lo, hi int) { return 3, 1 }

type CaseEnds struct {
	I BytesInverted `json:"i"`
	N BytesNegative `json:"n"`
	Z BytesZero     `json:"z"`
	C CountInverted `json:"c"`
}

// Two faults on one rule: its form and its values.
type InvertedOnNumber int16

func (InvertedOnNumber) Bytes() (lo, hi int) { return 5, 1 }

type FalseOnText string

func (FalseOnText) Set() bool { return false }

type CaseTwoFaults struct {
	B InvertedOnNumber `json:"b"`
	S FalseOnText      `json:"s"`
}

// Sets: a valid one, one answering false, one over members with no text of
// their own, and one over base64 bytes.
type Tags []string

func (Tags) Set() bool { return true }

func (Tags) Count() (lo, hi int) { return 1, 3 }

type FalseSet []string

func (FalseSet) Set() bool { return false }

type Item struct {
	N int8 `json:"n"`
}

type ItemSet []Item

func (ItemSet) Set() bool { return true }

type BlobSet []byte

func (BlobSet) Set() bool { return true }

// Shout writes its own text and Quiet reads it, so neither is a set member.
type Shout string

func (s Shout) MarshalText() ([]byte, error) { return []byte(s), nil }

type Shouts []Shout

func (Shouts) Set() bool { return true }

type Quiet string

func (q *Quiet) UnmarshalText(b []byte) error { *q = Quiet(b); return nil }

type Quiets []Quiet

func (Quiets) Set() bool { return true }

type CaseValidSet struct {
	T Tags `json:"t"`
}

type CaseBadSets struct {
	F FalseSet `json:"f"`
	I ItemSet  `json:"i"`
	B BlobSet  `json:"b"`
	W Shouts   `json:"w"`
	R Quiets   `json:"r"`
}

// A registered struct crosses as an object, which takes no rule.
type RangedObject struct {
	OK bool `json:"ok"`
}

func (RangedObject) Range() (lo, hi int64) { return 0, 1 }

type CaseObjectRule struct {
	V RangedObject `json:"v"`
}

// A base64 slice's named element is read by the binder for its rules.
type Octet uint8

func (Octet) Range() (lo, hi int64) { return 0, 9 }

type Octets []Octet

type CaseBase64Element struct {
	V Octets `json:"v"`
}

// Base64 elements whose declarations the binder takes: the text carries no
// element, so no rule meets a crossing check, a Values or Cases needs no
// registration, and no bound is published, so one may end past 2^53 - 1.
type (
	BoundOctet uint8
	SetOctet   uint8
	ListOctet  uint8
	LabelOctet uint8
	CaseOctet  uint8
	Labels     []string
)

func (BoundOctet) Bytes() (lo, hi int) { return 1, math.MaxInt }

func (BoundOctet) Count() (lo, hi int) { return 0, 2 }

func (SetOctet) Set() bool { return true }

func (ListOctet) Values() []string { return []string{"a", string(TokenBCD)} }

func (LabelOctet) Values() []string { return Labels{"a"} }

func (CaseOctet) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[struct{}]()}
}

type CaseBase64Taken struct {
	B []BoundOctet `json:"b"`
	S []SetOctet   `json:"s"`
	V []ListOctet  `json:"v"`
	L []LabelOctet `json:"l"`
	C []CaseOctet  `json:"c"`
}

// Base64 elements whose declarations the binder refuses wherever the type
// appears.
type (
	FalseSetOctet  uint8
	BytesEndsOctet uint8
	CountEndsOctet uint8
	EmptyListOctet uint8
	TwiceListOctet uint8
	PtrListOctet   uint8
	PtrCaseOctet   uint8
)

func (FalseSetOctet) Set() bool { return false }

func (BytesEndsOctet) Bytes() (lo, hi int) { return 3, 1 }

func (CountEndsOctet) Count() (lo, hi int) { return 0, 0 }

func (EmptyListOctet) Values() []string { return nil }

func (TwiceListOctet) Values() []string { return []string{"a", "a"} }

func (*PtrListOctet) Values() []string { return []string{"a"} }

func (*PtrCaseOctet) Cases() (string, map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[struct{}]()}
}

type CaseBase64Bounds struct {
	F []FalseSetOctet  `json:"f"`
	B []BytesEndsOctet `json:"b"`
	C []CountEndsOctet `json:"c"`
}

type CaseBase64Lists struct {
	N []EmptyListOctet `json:"n"`
	T []TwiceListOctet `json:"t"`
	P []PtrListOctet   `json:"p"`
	Q []PtrCaseOctet   `json:"q"`
}

// Values the binder takes that wiregen does not read from source: one not
// returned as a literal, and a keyed literal.
type (
	ComputedListOctet uint8
	KeyedListOctet    uint8
)

func (ComputedListOctet) Values() []string { v := []string{"a"}; return v }

func (KeyedListOctet) Values() []string { return []string{0: "a"} }

type CaseBase64Unread struct {
	V []ComputedListOctet `json:"v"`
	K []KeyedListOctet    `json:"k"`
}

// ReadListOctet reads its own text and lists valid Values: a request reads
// a slice of it as an array, which the client does not send.
type ReadListOctet uint8

func (o *ReadListOctet) UnmarshalText(b []byte) error { *o = ReadListOctet(len(b)); return nil }

func (ReadListOctet) Values() []string { return []string{"a"} }

type CaseReadListOctets struct {
	V []ReadListOctet `json:"v"`
}

// BigToken is a string enum whose Bytes ends past 2^53 - 1, which only
// checks its members: an enum publishes no bound, as a field or a map key.
type BigToken string

const BigTokenA BigToken = "a"

func (BigToken) Values() []string { return []string{string(BigTokenA)} }

func (BigToken) Bytes() (lo, hi int) { return 1, math.MaxInt }

type CaseEnumBigBytes struct {
	V BigToken          `json:"v"`
	M map[BigToken]bool `json:"m"`
}

// Byte elements with a codec of their own on one side only, and one with
// both: the binder holds a slice of them to base64 on a side where the
// element has none and to an array of it elsewhere.
type ReadOctet uint8

func (o *ReadOctet) UnmarshalText(b []byte) error { *o = ReadOctet(len(b)); return nil }

type ReadOctets []ReadOctet

type CaseReadOctets struct {
	V ReadOctets `json:"v"`
}

// JSONReadOctet reads its own JSON and writes as a byte, through an alias
// in an unnamed slice.
type JSONReadOctet uint8

func (o *JSONReadOctet) UnmarshalJSON(b []byte) error { *o = JSONReadOctet(len(b)); return nil }

type JSONReadOctetAlias = JSONReadOctet

type CaseJSONReadOctets struct {
	V []JSONReadOctetAlias `json:"v"`
}

// OwnReadOctets reads its own text, so the binder reads a request's value
// through it, whatever its element's form.
type OwnReadOctets []ReadOctet

func (o *OwnReadOctets) UnmarshalText(b []byte) error { *o = make(OwnReadOctets, len(b)); return nil }

type CaseOwnReadOctets struct {
	V OwnReadOctets `json:"v"`
}

// A slice and a struct that read their own JSON hold parts a request could
// not carry alone (WriteOctet has no reader); the binder reads each whole
// through its own reader.
type OwnJSONOctets []WriteOctet

func (o *OwnJSONOctets) UnmarshalJSON(b []byte) error { *o = make(OwnJSONOctets, len(b)); return nil }

type OwnJSONStruct struct {
	W WriteOctet `json:"w"`
}

func (o *OwnJSONStruct) UnmarshalJSON(b []byte) error { o.W = WriteOctet(len(b)); return nil }

type CaseOwnJSONParts struct {
	S OwnJSONOctets `json:"s"`
	T OwnJSONStruct `json:"t"`
}

type WriteOctet uint8

func (WriteOctet) MarshalText() ([]byte, error) { return []byte("w"), nil }

type WriteOctets []WriteOctet

type CaseWriteOctets struct {
	V WriteOctets `json:"v"`
}

type TextOctet uint8

func (TextOctet) MarshalText() ([]byte, error) { return []byte("t"), nil }

func (o *TextOctet) UnmarshalText(b []byte) error { *o = TextOctet(len(b)); return nil }

// TextOctets crosses as an array, so its Count bounds the items.
type TextOctets []TextOctet

func (TextOctets) Count() (lo, hi int) { return 1, 3 }

type CaseTextOctets struct {
	V TextOctets `json:"v"`
}

// PromotedPrivatePtr promotes a member through an embedded pointer to an
// unexported struct, which encoding/json cannot allocate to decode into.
type PromotedPrivatePtr struct {
	*promotedPrivate
	K int8 `json:"k"`
}

type promotedPrivate struct {
	N int8 `json:"n"`
}

// Token is a string enum whose Bytes refuses its member "a".
type Token string

const (
	TokenA   Token = "a"
	TokenBCD Token = "bcd"
)

func (Token) Values() []string { return []string{string(TokenA), string(TokenBCD)} }

func (Token) Bytes() (lo, hi int) { return 2, 3 }

type CaseEnumBytes struct {
	V Token `json:"v"`
}

// Grade is a string enum declaring Range, which its text does not take.
type Grade string

const GradeA Grade = "a"

func (Grade) Values() []string { return []string{string(GradeA)} }

func (Grade) Range() (lo, hi int64) { return 0, 1 }

type CaseEnumRange struct {
	V Grade `json:"v"`
}

// Map keys: by its decimal a key takes Range alone, by its string Bytes
// and a registered enum's Values, and no key takes Count, Set or Cases.
type DecimalKey int8

func (DecimalKey) Range() (lo, hi int64) { return 0, 9 }

type WideKey int8

func (WideKey) Range() (lo, hi int64) { return 0, 900 }

type BytesDecimalKey int8

func (BytesDecimalKey) Bytes() (lo, hi int) { return 1, 2 }

type RangeKey string

func (RangeKey) Range() (lo, hi int64) { return 0, 1 }

type CountKey string

func (CountKey) Count() (lo, hi int) { return 1, 2 }

type SetKey string

func (SetKey) Set() bool { return true }

type CasesKey string

func (CasesKey) Cases() (tag string, cases map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{}
}

type InvertedKey string

func (InvertedKey) Bytes() (lo, hi int) { return 5, 1 }

type ValuesKey string

func (ValuesKey) Values() []string { return []string{"a"} }

type CaseDecimalKey struct {
	M map[DecimalKey]bool `json:"m"`
}

// BothKey declares Cases and Values on a decimal key: two faults.
type BothKey int8

func (BothKey) Values() []string { return []string{"1"} }

func (BothKey) Cases() (tag string, cases map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{}
}

type CaseKeyRules struct {
	Y map[BothKey]bool         `json:"y"`
	W map[WideKey]bool         `json:"w"`
	B map[BytesDecimalKey]bool `json:"b"`
	R map[RangeKey]bool        `json:"r"`
	C map[CountKey]bool        `json:"c"`
	S map[SetKey]bool          `json:"s"`
	X map[CasesKey]bool        `json:"x"`
	I map[InvertedKey]bool     `json:"i"`
}

type CaseKeyValues struct {
	M map[ValuesKey]bool `json:"m"`
}

// A ,string integer keeps its kind after another rule refused it.
type CaseQuotedWide struct {
	V RangeWide `json:"v,string"`
}

// CaseWhole holds an integer with no Range at each place its value crosses
// as a number, and at each where it crosses as text.
type CaseWhole struct {
	Values map[string]uint64 `json:"values"`
	Keys   map[int64]bool    `json:"keys"`
	List   []int64           `json:"list"`
	I64    int64             `json:"i64"`
	U64    uint64            `json:"u64"`
	Text   uint64            `json:"text,string"`
	U32    uint32            `json:"u32"`
}

type ParamsWhole struct {
	V int64 `json:"v"`
}

type ParamsSmall struct {
	V int32 `json:"v"`
}

type HeadersSmall struct {
	N uint8 `header:"Rules-Count"`
}

// The binder reads no ,string option in a URL.
type ParamsQuotedWhole struct {
	V uint64 `json:"v,string"`
}

type WholeList []uint64

func (WholeList) Count() (lo, hi int) { return 1, 3 }

type QueryWhole struct {
	L WholeList `json:"l"`
	N int64     `json:"n"`
}

type HeadersWhole struct {
	N uint64 `header:"Rules-Count"`
}

// An int64 whose Range passes 2^53 - 1 and that also declares Bytes keeps
// its wide reason.
type HugeMisfit int64

func (HugeMisfit) Range() (lo, hi int64) { return 0, 1 << 60 }

func (HugeMisfit) Bytes() (lo, hi int) { return 1, 2 }

type CaseWideMisfit struct {
	V HugeMisfit `json:"v"`
}

// Narrow is the concrete member a union case reads behind a raw slot.
type Narrow int8

func (Narrow) Range() (lo, hi int64) { return 1, 1000 }

// Shape is a union whose member "n" it holds as raw JSON, each case typing
// it; the case's own struct is a description, never a value.
type Shape struct {
	Kind string          `json:"kind"`
	N    json.RawMessage `json:"n"`
}

type shapeNarrow struct {
	N Narrow `json:"n"`
}

func (Shape) Cases() (tag string, cases map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"narrow": reflect.TypeFor[shapeNarrow]()}
}

type CaseRawMember struct {
	S Shape `json:"s"`
}

// One holds one member of type T, so the binder judges each rule alone.
type One[T any] struct {
	V T `json:"v"`
}

// ValuesNumber lists Values on a number, which only a text takes.
type ValuesNumber int8

func (ValuesNumber) Values() []string { return []string{"1"} }

// Values lists that no type takes: none, one twice, and one that is no
// UTF-8 text.
type NoValues string

func (NoValues) Values() []string { return []string{} }

type Twice string

func (Twice) Values() []string { return []string{"a", "a"} }

type Raw8 string

const Raw8Bad Raw8 = "\xff"

func (Raw8) Values() []string { return []string{string(Raw8Bad)} }

type CaseEnumUTF8 struct {
	V Raw8 `json:"v"`
}

// DecimalValuesKey lists Values on a key named by its decimal.
type DecimalValuesKey int8

func (DecimalValuesKey) Values() []string { return []string{"1"} }

// OwnRanged writes its own JSON, so the binder checks none of its rules.
type OwnRanged int8

func (OwnRanged) MarshalJSON() ([]byte, error) { return []byte("1"), nil }

func (OwnRanged) Range() (lo, hi int64) { return 0, 1 }

// A named map and a union cross as objects, which take no rule.
type RangedMap map[string]bool

func (RangedMap) Range() (lo, hi int64) { return 0, 1 }

type RangedUnion struct {
	Kind string `json:"kind"`
}

type rangedEmpty struct{}

func (RangedUnion) Cases() (tag string, cases map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"empty": reflect.TypeFor[rangedEmpty]()}
}

func (RangedUnion) Range() (lo, hi int64) { return 0, 1 }

type CaseObjects struct {
	M RangedMap   `json:"m"`
	U RangedUnion `json:"u"`
}

// NameRef is a defined pointer to Name, whose bounds it keeps.
type NameRef *Name

type CaseDefinedPointer struct {
	V NameRef `json:"v"`
}

// A quoted int64 whose Range is empty is refused for that alone: quoted, it
// crosses as decimal text, which no width check reads.
type RangeEmpty64 int64

func (RangeEmpty64) Range() (lo, hi int64) { return 5, 1 }

type CaseQuotedInt64 struct {
	V RangeEmpty64 `json:"v,string"`
}

// ShadowToken's own Bytes shadows the one its embedded pointer promotes, so
// the binder reads its own; AmbiguousToken embeds Limit and Wide at one
// depth, so it has neither's Bytes and declares no rule.
type ShadowToken struct{ *Limit }

func (ShadowToken) Bytes() (lo, hi int) { return 1, 5 }

func (ShadowToken) MarshalText() ([]byte, error) { return []byte("abc"), nil }

type Wide struct{}

func (Wide) Bytes() (lo, hi int) { return 1, 9 }

type AmbiguousToken struct {
	Limit
	Wide
}

func (AmbiguousToken) MarshalText() ([]byte, error) { return []byte("abc"), nil }

type CaseSelection struct {
	S ShadowToken    `json:"s"`
	A AmbiguousToken `json:"a"`
}

// Boxed holds its payload as raw JSON, and its case "tags" types it TagBox,
// whose set the binder cannot sort in raw bytes.
type Boxed struct {
	Kind    string          `json:"kind"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

type TagBox struct {
	T Tags `json:"t"`
}

type boxedTags struct {
	Payload TagBox `json:"payload,omitempty"`
}

func (Boxed) Cases() (tag string, cases map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"tags": reflect.TypeFor[boxedTags]()}
}

type CasePayloadSet struct {
	B Boxed `json:"b"`
}

// Code writes text, but the binder reads a tag by its Go kind, an integer.
type Code int

func (Code) MarshalText() ([]byte, error) { return []byte("a"), nil }

type CodeTagged struct {
	Kind Code `json:"kind"`
}

type codeA struct{}

func (CodeTagged) Cases() (tag string, cases map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[codeA]()}
}

type CaseIntTag struct {
	U CodeTagged `json:"u"`
	R RangeEmpty `json:"r"`
}

// PickyKey's reader refuses "b", which its Values lists.
type PickyKey string

func (PickyKey) Values() []string { return []string{"a", "b"} }

func (k *PickyKey) UnmarshalText(b []byte) error {
	if string(b) != "a" {
		return errNotA
	}
	*k = PickyKey(b)
	return nil
}

var errNotA = errors.New("not a")

type CasePickyKey struct {
	M map[PickyKey]bool `json:"m"`
}

// The rows that carry rules in a request and the URL: a body, a path
// parameter, a repeated query value and a header.
type ParamsName struct {
	V Name `json:"v"`
}

// NameSet is a set of up to three names, which a query sends one per value.
type NameSet []Name

func (NameSet) Count() (lo, hi int) { return 1, 3 }

func (NameSet) Set() bool { return true }

type QueryTags struct {
	T NameSet `json:"t"`
}

type HeadersName struct {
	N Name `header:"Rules-Name"`
}

// PatternBytes declares Pattern and inverted Bytes, ValuesBytes an
// unregistered Values and inverted Bytes: each refusal leaves the other.
type PatternBytes string

func (PatternBytes) Pattern() string { return "^a$" }

func (PatternBytes) Bytes() (lo, hi int) { return 5, 1 }

type ValuesBytes string

func (ValuesBytes) Values() []string { return []string{"a"} }

func (ValuesBytes) Bytes() (lo, hi int) { return 5, 1 }

// ValuesRanged is a struct declaring Values, Cases and Range, none of which
// it is registered for or takes: a field reaching it registers it, and its
// own resolution gives each reason.
type ValuesRanged struct {
	OK bool `json:"ok"`
}

func (ValuesRanged) Values() []string { return []string{"a"} }

func (ValuesRanged) Cases() (tag string, cases map[string]reflect.Type) {
	return "ok", map[string]reflect.Type{}
}

func (ValuesRanged) Range() (lo, hi int64) { return 0, 1 }

type CaseIndependentFaults struct {
	P PatternBytes `json:"p"`
	V ValuesBytes  `json:"v"`
	S ValuesRanged `json:"s"`
}

// RangedParams declares Range and Values on a Params wrapper, which
// crosses as URL text: the binder reads its fields alone.
type RangedParams struct {
	V Name `json:"v"`
}

func (RangedParams) Range() (lo, hi int64) { return 0, 1 }

func (RangedParams) Values() []string { return []string{"a"} }

// QuotedTag's tag is a bounded string under ,string: its bound is refused,
// and it crosses as quoted text, which no case value names.
type QuotedTag struct {
	Kind Name `json:"kind,string"`
}

type quotedTagA struct{}

func (QuotedTag) Cases() (tag string, cases map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[quotedTagA]()}
}

type CaseQuotedTag struct {
	U QuotedTag `json:"u"`
}

// A typed payload reaches a set through a named map's values, or through a
// list of structs.
type TagMap map[string]Tags

type TagHolder struct {
	T Tags `json:"t"`
}

type MapBox struct {
	M TagMap `json:"m"`
}

type ListBox struct {
	L []TagHolder `json:"l"`
}

type BoxedMap struct {
	Kind    string          `json:"kind"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

type boxedMapCase struct {
	Payload MapBox `json:"payload,omitempty"`
}

func (BoxedMap) Cases() (tag string, cases map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"map": reflect.TypeFor[boxedMapCase]()}
}

type BoxedList struct {
	Kind    string          `json:"kind"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

type boxedListCase struct {
	Payload ListBox `json:"payload,omitempty"`
}

func (BoxedList) Cases() (tag string, cases map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"list": reflect.TypeFor[boxedListCase]()}
}

type CasePayloadSetMap struct {
	B BoxedMap `json:"b"`
}

type CasePayloadSetList struct {
	B BoxedList `json:"b"`
}

// The binder walks a raw member's case type into a struct, a list and an
// httpwire.Null: each holds Narrow, whose Range passes its kind.
type NarrowBox struct {
	V Narrow `json:"v"`
}

type RawStruct struct {
	Kind string          `json:"kind"`
	N    json.RawMessage `json:"n"`
}

type rawStructN struct {
	N NarrowBox `json:"n"`
}

func (RawStruct) Cases() (tag string, cases map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"s": reflect.TypeFor[rawStructN]()}
}

// RawUnread's raw member is typed by its case as PtrName, whose Bytes the
// binder never reads.
type RawUnread struct {
	Kind string          `json:"kind"`
	N    json.RawMessage `json:"n"`
}

type rawUnreadN struct {
	N PtrName `json:"n"`
}

func (RawUnread) Cases() (tag string, cases map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"p": reflect.TypeFor[rawUnreadN]()}
}

type RawList struct {
	Kind string          `json:"kind"`
	N    json.RawMessage `json:"n"`
}

type rawListN struct {
	N []Narrow `json:"n"`
}

func (RawList) Cases() (tag string, cases map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"l": reflect.TypeFor[rawListN]()}
}

type RawNull struct {
	Kind string          `json:"kind"`
	N    json.RawMessage `json:"n"`
}

type rawNullN struct {
	N httpwire.Null[Narrow] `json:"n"`
}

func (RawNull) Cases() (tag string, cases map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"n": reflect.TypeFor[rawNullN]()}
}

// CountDecimalKey declares Count on a key named by its decimal.
type CountDecimalKey int8

func (CountDecimalKey) Count() (lo, hi int) { return 1, 2 }

// A text key with a fitting Bytes, and one a registered enum names.
type BoundKey string

func (BoundKey) Bytes() (lo, hi int) { return 1, 4 }

type EnumKey string

const EnumKeyA EnumKey = "a"

func (EnumKey) Values() []string { return []string{string(EnumKeyA)} }

// TextKey is named by its text, as MarshalText writes it, with a fitting
// Bytes; Level is an integer enum named by its text.
type TextKey int

func (k TextKey) MarshalText() ([]byte, error) { return []byte("k" + strconv.Itoa(int(k))), nil }

func (k *TextKey) UnmarshalText(b []byte) error {
	n, err := strconv.Atoi(strings.TrimPrefix(string(b), "k"))
	*k = TextKey(n)
	return err
}

func (TextKey) Bytes() (lo, hi int) { return 2, 4 }

type Level uint8

const LevelLow Level = 1

func (Level) MarshalText() ([]byte, error) { return []byte("low"), nil }

func (l *Level) UnmarshalText(b []byte) error {
	if string(b) != "low" {
		return errNotA
	}
	*l = LevelLow
	return nil
}

func (Level) Values() []string { return []string{"low"} }

type CaseTextKeys struct {
	B map[BoundKey]bool `json:"b"`
	E map[EnumKey]bool  `json:"e"`
	T map[TextKey]bool  `json:"t"`
	L map[Level]bool    `json:"l"`
}

// Box declares Values, and a field reaching an instance whose argument no
// name spells cannot register it: the field gives both reasons.
type Box[T any] struct {
	V T `json:"v"`
}

func (Box[T]) Values() []string { return []string{"a"} }

type CaseBox struct {
	B Box[struct {
		X int8 `json:"x"`
	}] `json:"b"`
}

// CasesQuery declares Cases on a Query wrapper, which crosses as URL text.
type CasesQuery struct {
	T NameSet `json:"t"`
}

func (CasesQuery) Cases() (tag string, cases map[string]reflect.Type) {
	return "t", map[string]reflect.Type{}
}

// QuoteLoop's one case requires its way back through QuoteLink, and writes
// n quoted where the union does not: the quoting refusal drops the union
// from ranking, so no ranking reason follows it.
type QuoteLoop struct {
	Type string     `json:"type"`
	N    int8       `json:"n,omitempty"`
	Link *QuoteLink `json:"link,omitempty"`
}

type QuoteLink struct {
	Loop QuoteLoop `json:"loop"`
}

type quoteLoopCase struct {
	N    int8      `json:"n,omitempty,string"`
	Link QuoteLink `json:"link"`
}

func (QuoteLoop) Cases() (tag string, cases map[string]reflect.Type) {
	return "type", map[string]reflect.Type{"a": reflect.TypeFor[quoteLoopCase]()}
}

// NeedsLoop's one case requires a QuoteLoop, which ends as the struct it is
// once the quoting check drops its union, so NeedsLoop is ranked as ending.
type NeedsLoop struct {
	Kind string     `json:"kind"`
	Loop *QuoteLoop `json:"loop,omitempty"`
}

type needsLoopCase struct {
	Loop QuoteLoop `json:"loop"`
}

func (NeedsLoop) Cases() (tag string, cases map[string]reflect.Type) {
	return "kind", map[string]reflect.Type{"a": reflect.TypeFor[needsLoopCase]()}
}

type CaseQuoteLoop struct {
	U QuoteLoop `json:"u"`
	N NeedsLoop `json:"n"`
}

// GenericName declares Bytes and Pattern with type parameters, which
// neither the binder nor encoding/json ever calls.
type GenericName string

func (GenericName) Bytes[T any]() (lo, hi int) { return 1, 2 }

func (GenericName) Pattern[T any]() string { return "x" }

type CaseGenericRule struct {
	G GenericName `json:"g"`
}

// GenericShadow's generic Bytes hides Limit's from go/types, while the
// compiled program still promotes Limit's, which the binder reads.
type GenericShadow struct{ Limit }

func (GenericShadow) MarshalText() ([]byte, error) { return []byte("ab"), nil }

func (GenericShadow) Bytes[T any]() (lo, hi int) { return 1, 8 }

type CaseGenericShadow struct {
	V GenericShadow `json:"v"`
}

// GenericValues, GenericCases, GenericText, GenericOctet and GenericKey
// each declare a closed set, a codec or a rule with type parameters where
// wiregen reads it: a field, a registered type, an element and a map key.
type GenericValues string

func (GenericValues) Values[T any]() []string { return []string{"a"} }

type GenericCases struct {
	Kind string `json:"kind"`
}

func (GenericCases) Cases[T any]() (string, map[string]reflect.Type) { return "kind", nil }

// TextBase's MarshalText writes a type embedding it as text: a generic
// MarshalText on that type hides it from go/types alone, and the compiled
// program still promotes it.
type TextBase struct{}

func (TextBase) MarshalText() ([]byte, error) { return []byte("t"), nil }

type GenericText struct{ TextBase }

func (GenericText) MarshalText[T any]() ([]byte, error) { return []byte("g"), nil }

type GenericOctet uint8

func (GenericOctet) Count[T any]() (lo, hi int) { return 1, 2 }

type GenericKey string

func (GenericKey) MarshalText[T any]() ([]byte, error) { return []byte("k"), nil }

// GenericBase's generic Set reaches every type that embeds it.
type GenericBase struct{}

func (GenericBase) Set[T any]() bool { return true }

type EmbedsGeneric struct{ GenericBase }

func (EmbedsGeneric) MarshalText() ([]byte, error) { return []byte("e"), nil }

type CaseGenericReached struct {
	V GenericValues       `json:"v"`
	C GenericCases        `json:"c"`
	T GenericText         `json:"t"`
	B []GenericOctet      `json:"b"`
	M map[GenericKey]bool `json:"m"`
	E EmbedsGeneric       `json:"e"`
}

// GenericEnum is an enum whose Bytes has type parameters. Its Values
// panics: Generate refuses the enum before reflection calls it.
type GenericEnum string

func (GenericEnum) Values() []string { panic("Values called on an enum Generate must refuse first") }

func (GenericEnum) Bytes[T any]() (lo, hi int) { return 1, 2 }

const GenericEnumA GenericEnum = "a"

// InvertedLimit's Bytes has ends no value meets; HidesInverted's generic
// Bytes hides it from go/types only, so the binder still refuses it.
type InvertedLimit struct{}

func (InvertedLimit) Bytes() (lo, hi int) { return 5, 1 }

type HidesInverted struct{ InvertedLimit }

func (HidesInverted) MarshalText() ([]byte, error) { return []byte("ab"), nil }

func (HidesInverted) Bytes[T any]() (lo, hi int) { return 1, 2 }

// Layer, an alias of a struct literal, embeds GenericText, so a type
// embedding Layer is written as TextBase's text.
type Layer = struct{ GenericText }

type CaseGenericLayer struct{ Layer }

// CaseGenericAnonKey's key, a struct literal embedding GenericText, is
// written as TextBase's text.
type CaseGenericAnonKey struct {
	M map[struct{ GenericText }]bool `json:"m"`
}

// CaseGenericOnce reaches GenericBase's Set through a tagged embed, which
// joins the registry, and GenericName's methods through two fields.
type CaseGenericOnce struct {
	GenericBase `json:"base"`
	A           GenericName `json:"a"`
	B           GenericName `json:"b"`
}

// JSONKey's generic MarshalJSON is no key codec: encoding/json names a key
// by its text methods or its kind alone.
type JSONKey string

func (JSONKey) MarshalJSON[T any]() ([]byte, error) { return []byte(`"j"`), nil }

type CaseJSONKey struct {
	M map[JSONKey]bool `json:"m"`
}
