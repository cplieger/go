// Package jsonx reads JSON that somebody else wrote, on top of encoding/json/v2.
//
// [Unmarshal] decodes one whole document within [Limits] on its bytes, its
// elements and its depth, which it checks before it builds anything. Every
// refusal is an [*Error]: a [Kind] from a closed list, the byte and the path, and
// no text of the document.
//
// [ParseInt] reads one integer that an upstream sends as a number, as a string or
// not at all, under a [Policy] that decides fact by fact, from [Classify], whether
// to accept the value, take it as zero or reject it with a [*ParseError].
// [TolerantZero], [Strict] and [StrictAbsentZero] are ready-made, and the field
// types apply them in struct definitions.
//
// To read a long stream piece by piece, use encoding/json/jsontext and
// encoding/json/v2 themselves. docs/limits.md and docs/how-it-works.md have the
// rules in full.
package jsonx
