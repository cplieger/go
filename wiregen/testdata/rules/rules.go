// Package rules holds the declarations the rule harness runs through
// httpwire's Derive and through wiregen: each Case type is one row's body,
// each other type one rule declaration, read where the binder reads it.
package rules

import (
	"encoding/json"
	"reflect"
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

type CaseWrongForm struct {
	R RangeText   `json:"r"`
	B BytesNumber `json:"b"`
	C CountText   `json:"c"`
	S SetText     `json:"s"`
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

type CaseKeyRules struct {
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
