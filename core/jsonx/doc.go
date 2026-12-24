// Package jsonx decodes untrusted upstream JSON defensively.
//
// [ParseInt64] decodes one number-or-string integer field under a [Policy],
// which decides fact by fact, from [Classify], whether to accept the value,
// tolerate it as zero or reject it with a [*ParseError]. [TolerantZero],
// [Strict] and [StrictAbsentZero] are ready-made, and the field types apply
// them in struct definitions. [Unmarshal] decodes one whole body under
// [Limits] and builds nothing unless the document passes. A [Decoder] walks a
// body under an element budget and per-container caps with json.Unmarshal's
// semantics, and [Preflight] refuses a repeated object key before any decode.
// Unmarshal's positioned refusals, Preflight's ErrDuplicateKey and
// [Decoder.End]'s ErrTrailingData are an [*OffsetError]; a Decoder syntax
// error stays encoding/json's. [Fault] renders a decode failure of
// Unmarshal, encoding/json or encoding/json/v2 as a [*DecodeFault] with no
// document bytes. docs/how-it-works.md and docs/capped-decoding.md have the
// rules in full.
package jsonx
