# Upgrading

This page lists, newest first, each change of jsonx that asks you to edit your code, and the edits. To find the steps between your pin and the new one, run `git diff jsonx/<your version>..jsonx/<new version> -- jsonx/docs/migrating.md` in a clone of cplieger/go, such as `git diff jsonx/v1.2.0-dev.6..jsonx/v1.2.0-dev.8 -- jsonx/docs/migrating.md`, and do the edits it adds oldest first. A release whose diff adds no step needs no change on your side.

## Unmarshal reads by the rules of encoding/json/v2

`Unmarshal` now decodes with Go's own `encoding/json/v2`, one error type takes the place of nine names, and the reader for a stream is gone because Go has one.

1. **A name counts as it is written.** A field tagged `id` no longer takes `ID`, and nothing says so. Decode each answer you recorded with `json.Unmarshal` and with `jsonx.Unmarshal`, and compare the two values. Correct the tag of each field that only the second leaves empty.
2. Search your structs for what `encoding/json/v2` reads differently: a `time.Duration` is refused, a `[]byte` takes no base64 with line breaks in it, a Go array takes exactly its length, and a tag with a mistake is refused. [Reading a whole document](limits.md#rules) lists the rules.
3. `A` and `a` in one object are two names now. If you read a part again with the old `encoding/json`, which puts both into one field, move that read to `encoding/json/v2`.
4. Replace `OffsetError`, `LimitError`, `ValueError`, `ConfigError`, `DecodeFault` and `Fault` with `*jsonx.Error`, and a comparison with a sentinel with its `Kind`:

   | Before | Now |
   | --- | --- |
   | `ErrMalformed` | `Malformed` |
   | `ErrInvalidUTF8` | `InvalidUTF8` |
   | `ErrDuplicateKey` | `DuplicateName` |
   | `ErrTrailingData` | `TrailingData` |
   | `ErrUnknownField` | `UnknownField` |
   | `ErrWrongKind`, a `*ValueError` | `WrongType` |
   | `ErrLimit` with `KindBytes`, `KindElements`, `KindDepth` | `TooLong`, `TooManyElements`, `TooDeep` |
   | `ErrInvalidLimits`, `ErrNoDestination` | `ErrConfig` |

5. `Offset` is an `int64` and points at the first byte of what was refused. It was the byte after a value its type refused.
6. Where you called `Fault` on an error of `encoding/json`, decode with `jsonx.Unmarshal` instead. Its error says the same without a second call.
7. Replace `ParseInt64(data, p)` with `ParseInt[int64](data, p)`, or name the type you need and drop the conversion.
8. Replace `Decoder` with `encoding/json/jsontext`. [Reading a stream](limits.md#reading-a-stream) shows a long list. Where you only capped a list, decode the whole answer with `Unmarshal`: `MaxElements` counts every element and member of the document, so it takes the place of the budget. A cap on one list alone becomes a look at its length afterwards. With `jsontext` you count the items and bound the bytes yourself.
9. Replace `Preflight` with `jsontext.Value(data).IsValid()`, or with `Unmarshal` if you need the place. Both also refuse broken text, and both let `A` beside `a` pass, so step 3 holds. `IsValid` has no limit on the size, as `Preflight` had none, and `Unmarshal` applies its own.
10. If an answer can hold a `null` in a list of numbers, texts or objects, set `RefuseNullItems` and delete your own check.

## Upgrading to v2: import github.com/cplieger/go/jsonx/v2

The change below that wraps `Unmarshal`'s decode failures breaks code that asserts on their type, so jsonx moved to a new major version and its module path is now `github.com/cplieger/go/jsonx/v2`. The package is still named `jsonx`, so call sites keep their `jsonx.` prefix. The v1 versions stay published; none of them gets these changes.

1. Run `go get github.com/cplieger/go/jsonx/v2@latest`.
2. Replace every import of `github.com/cplieger/go/jsonx` with `github.com/cplieger/go/jsonx/v2`, then run `go mod tidy` to drop the old requirement.
3. If your code checks an error from another library that decodes with jsonx against a jsonx value such as `jsonx.ErrDuplicateKey`, upgrade that library to its release on jsonx/v2 in the same change. jsonx and jsonx/v2 are separate packages with separate error values, so `errors.Is` finds neither version's values in the other's errors, and the code still compiles. httpserver's `DecodeJSONInto` names its refusals with its own `DecodeRefusalError` instead: follow httpserver's docs/migrating.md.
4. Make the edits of the section below.

## Unmarshal wraps a failure of its decode and places it for Fault

A failure of `Unmarshal`'s decode, such as a type mismatch, now comes back wrapped. Its text is unchanged, and `errors.As` and `errors.Is` find the error inside. `Fault` reads a type refusal there with its exact path and its offset in the whole document, or with no path and `Offset` -1 where `Unmarshal` could not place it. A bare failure of `encoding/json` into a type holding an interface, or a type that decodes itself outside the standard library's fixed set, no longer has a path. If your code reads these errors:

1. Replace a type assertion or a comparison on `Unmarshal`'s error, such as `err.(*json.UnmarshalTypeError)` or `err == errMine`, with `errors.AsType` or `errors.Is`. A log line that prints the error's Go type, `%T`, now prints the wrapper's, `*jsonx.ValueError`: print `f.Class` from `Fault` instead.
2. Where you read `DecodeFault.Offset` for a failure of `Unmarshal`, handle -1, which `Error()` leaves out. A placed offset counts the whitespace before the value.

## Fault renders a decode failure without document bytes

`Fault(err, dst)` and its `*DecodeFault` are new, with the class `ErrWrongKind`. Nothing breaks and no existing text changes. If your code renders a decode failure of `encoding/json`, `encoding/json/v2` or `Unmarshal` itself, from a class word, a JSON kind word or a field path, replace that rendering:

1. Where you log or forward the failure, call `jsonx.Fault(err, reflect.TypeFor[T]())` with the type you decoded into, with or without its pointers, and log `f.Class`, `f.Offset` and `f.Path(nil)`, or `f.Error()`. Keep your own fallback for a false answer, which must not quote `err`.
2. Where you named map keys in the path, pass `Path` a hook that answers the text for a key, or false to end the path there. Without a hook a key renders as `[*]`.
3. Delete your own kind-word, field-path and pointer-path helpers.
4. If you decode with `encoding/json` or `Unmarshal` and placed a failure of a type with its own JSON or text decode method, such as a `time.Time` that does not parse, keep that handling: `encoding/json` returns that method's error bare, with no field, so `Fault` answers false.

## Upgrading to v1.2.0-dev.8

### Stop reading ParseError.Snippet

`ParseError.Snippet` is gone, so an app that logs a rejection no longer logs the request's bytes. `ParseError.Error()` now reads `jsonx: <reason>`, such as `jsonx: float form`, and a duplicate-key error reads `jsonx: duplicate object key: the member name starting at byte <offset>` and never gives the key. Every other error text is unchanged. If your code reads the field, you will see this at build time:

```
perr.Snippet undefined (type *jsonx.ParseError has no field or method Snippet)
```

1. Delete the read. `Reason` and `Facts` say what was rejected; `errors.AsType[*jsonx.OffsetError](err)` gives a duplicate key's `Offset`.
2. Update any test that matches the old text of these two errors.

## Upgrading to v1.2.0-dev.6

### Delete RefuseNoncharacters from your Limits

`Limits.RefuseNoncharacters` is gone, and a noncharacter such as U+FFFE is now always admitted, raw or escaped. If a `Limits` literal sets the field, you will see this at build time:

```
unknown field RefuseNoncharacters in struct literal of type jsonx.Limits
```

Delete the field from the literal. The error can also name a file of `github.com/cplieger/go/httpserver/v3` at `v3.0.0-dev.25` or earlier, whose `prelude.go` sets the field. That happens when your module takes this jsonx with an older httpserver. Move httpserver to `v3.0.0-dev.26` or later in the same change, which no longer sets it.

If a string field must hold no noncharacter, check it after the decode, for example with `strings.ContainsFunc(s, func(r rune) bool { return unicode.Is(unicode.Noncharacter_Code_Point, r) })`, and refuse the request there.

## Upgrading to v1.2.0-dev.5

### Read a refusal's position with errors.AsType

A refusal at a position in the document, `ErrMalformed`, `ErrInvalidUTF8`, `ErrDuplicateKey`, `ErrTrailingData` or `ErrUnknownField`, is now an `*OffsetError` that carries the byte offset and unwraps to the sentinel. If your code parses the offset out of `err.Error()`, read the field instead:

```go
if oe, ok := errors.AsType[*jsonx.OffsetError](err); ok {
    slog.Info("body refused", "at_byte", oe.Offset)
}
```

Nothing breaks. `errors.Is` still matches each sentinel, and the error text is unchanged byte for byte. The text and `Offset` give the same number for `ErrMalformed`. For `ErrInvalidUTF8`, `Offset` is the string's opening quote, while the text gives a byte at or before it. For `ErrUnknownField`, `Offset` is where the member's name starts, while the text gives where it ends. A trailing-data refusal from `Preflight` or `Decoder.End` now also matches `errors.Is(err, jsonx.ErrTrailingData)`, which it did not before. A read failure after the value still does not match it.

## Unmarshal decodes a whole value within Limits

### jsonx no longer builds under GOEXPERIMENT=nojsonv2

`Unmarshal` reads its counting pass through `encoding/json/jsontext`, which that build setting removes. If you set `GOEXPERIMENT=nojsonv2`, you will see this at build time:

```
build constraints exclude all Go files in .../encoding/json/jsontext
```

Drop `nojsonv2` from `GOEXPERIMENT` to build jsonx. There is no build tag or fallback path that keeps the old behaviour, because a counting pass on the `encoding/json` tokenizer allocates a Go value for every token it reads, including every string value it never looks at. How capped decoding works explains the choice.

### Unmarshal refuses invalid Unicode text and follows the destination for repeated keys

This applies only if you called `Unmarshal` from a v1.2.0 prerelease. Two rules changed:

- A string or object name holding invalid UTF-8 or an escaped surrogate with no partner, such as `"\ud800"`, is refused with the new `ErrInvalidUTF8`, where the prereleases replaced it with U+FFFD. If you matched every refusal you expected, add `errors.Is(err, jsonx.ErrInvalidUTF8)`. There is no option to keep the replacement, because your code would receive text the sender never sent.
- An object decoded into a map or an `any` now refuses only an exact repeat, so `{"http_proxy":"a","HTTP_PROXY":"b"}` decodes into a `map[string]string` with both keys where the prereleases returned `ErrDuplicateKey`. An object decoded into a struct is refused for names equal under `strings.EqualFold`, as before. A map with an integer or floating-point key type now refuses two names with one value at that type's width, such as `"1"` and `"01"`. You need to change nothing unless your code relied on the case-insensitive refusal for a map, in which case check the keys yourself after the decode.

Nothing else changes. `Unmarshal`, `Limits`, `DefaultLimits` and the error vocabulary around them are new, and every call that compiled against v1.1.0 still compiles and behaves the same way.
