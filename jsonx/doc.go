// Package jsonx provides defensive decoding of untrusted upstream JSON -
// number-or-string integer fields, parsed by one hardened core under an
// explicit, pluggable tolerance Policy.
//
// Upstream APIs are inconsistent about numeric fields: the same field
// arrives as 14 on one endpoint and "14" on another, and odd rows carry
// null, "", "unknown", floats, negatives, or absurdly large values. This
// package decodes such a field under one policy the caller chooses, with
// the fractional, range and overflow guards a hand-rolled decoder tends to
// miss.
//
// Classify extracts one value's syntactic facts (shape, was-string, float
// form, fractional, negative, overflow, padding) without judging them. A
// Policy then decides per fact whether to accept the parsed value,
// tolerate the oddity as zero, or reject it with a typed *ParseError.
// Three ready-made policies cover the common stances: TolerantZero,
// Strict, and StrictAbsentZero. Ready-made json.Unmarshaler field types
// (TolerantZeroInt, StrictInt, StrictAbsentZeroInt) apply them directly in
// struct definitions.
//
// # Bounded whole-value decode
//
// [Unmarshal] decodes one whole untrusted body under [Limits], bounding the
// bytes, the elements at every depth, the nesting depth, and anything after
// the value. Nothing is built into the destination unless the whole document
// passes, and a zero [Limits] field takes its [DefaultLimits] value, so no
// bound is ever read as unbounded. docs/capped-decoding.md has the replace,
// duplicate-key, number and UTF-8 rules in full.
//
// # Capped decoding
//
// A [Decoder] decodes untrusted upstream JSON under cardinality caps,
// with the semantics of json.Unmarshal. It is for a caller writing its own
// schema walk, where the aggregate budget and the per-container caps apply
// instead of [Limits].
//
// json.Unmarshal materializes the whole decoded value before a caller can
// count anything, so a small body of compact elements can decode into slices
// and structs far larger than the byte cap allowed. A [Decoder] walks the
// token stream instead and lets the caller reject an element before it is
// decoded: [Decoder.Array] and [Decoder.Map] take a per-container cap, and
// every walk charges one aggregate element budget.
//
// The building blocks reproduce encoding/json's observable behavior, so a
// schema decoder built from them is a drop-in for json.Unmarshal on
// well-formed input, except that a number decoded into an untyped any is a
// json.Number:
//
//   - [Decoder.Object] decodes a struct-shaped object and leaves the target untouched
//     on a JSON null.
//   - [Decoder.Array] decodes a slice, and [Decoder.Map] decodes a Go map. A
//     null gives nil.
//   - [Decoder.Skip] passes over an unknown field without materializing it.
//   - [Decoder.Decode] decodes a scalar value.
//
// Key dispatch stays with the caller. Match keys with strings.EqualFold to
// reproduce json.Unmarshal's case-insensitive field matching. A caller
// paginating across several bodies carries one budget with [Decoder.Next].
//
// [Preflight] is a separate pass that rejects a body with a repeated object
// key before any decode runs, for a caller that cannot accept the ambiguity
// json.Unmarshal resolves silently.
//
// Errors wrap [ErrArrayCap], [ErrMapCap], [ErrElementBudget] and
// [ErrDuplicateKey], which match with errors.Is. [Unmarshal]'s positioned
// refusals, Preflight's ErrDuplicateKey and [Decoder.End]'s ErrTrailingData are
// an [*OffsetError], whose byte Offset errors.AsType reads without parsing the
// text; a Decoder syntax error stays encoding/json's. The null, empty and
// repeated-key rules in full are in docs/capped-decoding-internals.md.
package jsonx
