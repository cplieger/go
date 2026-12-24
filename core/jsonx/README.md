# jsonx

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/core/jsonx.svg)](https://pkg.go.dev/github.com/cplieger/go/core/jsonx) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=jsonx%2Fgo.mod)](https://github.com/cplieger/go/blob/main/jsonx/go.mod)

jsonx decodes the integer fields of someone else's JSON in Go, whether a value arrives as `14`, `"14"`, `null`, `"unknown"` or `9.0`, under one policy you choose.

It replaces the custom `UnmarshalJSON` method you would otherwise write for each inconsistent field. The policy decides, shape by shape, whether to keep the value, return 0 or return a typed error. It uses only the standard library at run time and is licensed under Apache-2.0.

## Why use it

jsonx is built for Go code that reads integer ids and counts from an API it does not control.

- Three ready-made policies cover the common stances, each as a field type for your struct.
- For a custom policy, copy a shipped one and set a field, such as `MinValue` to 1 for positive ids.
- It never truncates `9.9` to `9` or rounds a large id through `float64`. `Classify` reads `9007199254740993.0` as exactly 9007199254740993.
- A rejection is a `*ParseError` naming the rule that fired, and its text never quotes the value.
- Any input gives a value or an error, never a panic, and allocations do not grow with the input.

Consider `json.Number` from `encoding/json` if a field only ever holds a valid number, bare or quoted. It needs no dependency. Consider [go-viper/mapstructure](https://pkg.go.dev/github.com/go-viper/mapstructure/v2) if you want weak typing on every field of generic map data at once, through its `WeaklyTypedInput` option.

## Install

```sh
go get github.com/cplieger/go/core/jsonx@latest
```

## Usage

### Field types

```go
type record struct {
    AniListID jsonx.TolerantZeroInt `json:"anilist_id"` // odd values become 0, a malformed string is an error
    TvdbID    jsonx.TolerantZeroInt `json:"tvdb_id"`
}

type item struct {
    ID jsonx.StrictInt `json:"id"` // an error unless an integer, null or ""
}
```

### One value

```go
v, err := jsonx.ParseInt64(data, jsonx.Strict())        // an error unless an integer, null or ""
t, terr := jsonx.ParseInt64(data, jsonx.TolerantZero()) // odd values become 0, a malformed string is an error
```

### A custom policy

A policy is a plain struct value. Copy a shipped one and change the fields you need:

```go
// Strict ids: null and "" are errors, and an id must be positive.
p := jsonx.Strict()
p.Null = jsonx.Reject
p.EmptyString = jsonx.Reject
p.MinValue = 1

// Tolerant, with a wider range than TolerantZero's MaxInt32.
t := jsonx.TolerantZero()
t.MaxValue = math.MaxInt64
```

### The facts behind a decision

`Classify` reports what a value looks like without judging it, for logic no policy expresses, such as which wire form a value arrived in or whether it was `null`:

```go
f := jsonx.Classify(data)
// f.Shape, f.Value, f.WasString(), f.FloatForm, f.Fractional,
// f.Negative, f.Overflow, f.Padded
```

The runnable examples on pkg.go.dev show each case, and `go test` keeps them true.

## API

- Parsing: `ParseInt64(data, policy)` returns an `int64` or an error. `Classify(data)` returns the `Facts` of one value.
- Policies: `Policy`, `Disposition` with `Reject`, `Zero` and `Accept`, and the ready-made `TolerantZero()`, `Strict()` and `StrictAbsentZero()`. A fact field added later keeps, at its zero value, what every policy does today.
- Field types: `TolerantZeroInt`, `StrictInt` and `StrictAbsentZeroInt`, each a `json.Unmarshaler` for one ready-made policy.
- Facts: `Facts` with its `Shape` and the `Shape*` constants, and `WasString` for a value that arrived quoted.
- Errors: `*ParseError`, with one `Reason` constant per rule.
- Bounded whole-value decode: `Unmarshal(data, v, lim)` with `Limits`, `DefaultLimits()`, `LimitError` with its `Kind` constants, `OffsetError`, `ValueError` and `ConfigError`.
- Interoperability bound: `MaxSafeInteger`, 2^53-1, the largest integer every JSON reader keeps exactly (RFC 7493 section 2.2).
- Capped decoding: `Decoder` from `NewDecoder` with `Next` for a paginated budget, its helpers `Array`, `Map`, `Object` and `Skip`, the token walk `Open`, `More`, `Key`, `Decode`, `Close`, `End` and `Elements`, and `Preflight`.
- Decode-failure rendering: `Fault(err, dst)` returns a `*DecodeFault` with its `Class`, `Offset`, `Want`, `Got` and `Path(mapKey)`. `ErrWrongKind` is its class for a value its Go type refuses.

Every result is an `int64`. For an `int32` or a non-negative id, set the policy's `MinValue` and `MaxValue`, then convert. The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/core/jsonx).

## The three policies

`TolerantZero()` keeps a record from failing on one bad field. Every odd shape or out-of-range value becomes 0, so an upstream placeholder neither fails the record nor passes as a valid id. The one error is a string that is not valid JSON, such as `"unterminated`, because that is a corrupt document rather than an odd value. It accepts integral float forms and padded strings. A fractional value becomes 0 rather than being truncated, because `9.9` cut to `9` would point at a different record. It limits values to 0 through `math.MaxInt32`, the range real ids fall in, so `-3` also becomes 0. To widen it, copy the policy and raise `MaxValue`.

`Strict()` accepts an integer written as a number or as a quoted string, anywhere in the `int64` range. It reads `null` and `""` as 0, and every other value is an error.

`StrictAbsentZero()` behaves like `Strict()` and also reads zero-length input as 0. Use it when your code calls `ParseInt64` with empty bytes for a field the JSON left out.

What each policy returns:

| Input | `TolerantZero` | `Strict` | `StrictAbsentZero` |
| --- | --- | --- | --- |
| `14` / `"14"` | 14 | 14 | 14 |
| `-3` / `"-3"` | 0 | -3 | -3 |
| `null` / `""` | 0 | 0 | 0 |
| zero-length input | 0 | error | 0 |
| `"abc"`, `"unknown"` | 0 | error | error |
| `9.0`, `"9.0"`, `1e3` | 9 / 1000 | error | error |
| `1.5`, `"1.5"` | 0 (never truncated) | error | error |
| `" 12 "` | 12 | error | error |
| `"007"`, `"+5"` | 7 / 5 | 7 / 5 | 7 / 5 |
| `2147483648` | 0 (> MaxInt32) | 2147483648 | 2147483648 |
| `9223372036854775808` | 0 | error | error |
| `{}`, `[1]`, `true`, garbage | 0 | error | error |
| `"unterminated` | error | error | error |

[How jsonx decodes a value](docs/how-it-works.md) gives the order the rules run in, the error type and the number grammar.

## Unsupported by design

| Feature | Reason |
| --- | --- |
| Truncating fractional values | 9.9 truncated to 9 points at a different record. `Fractional` has no `Accept`. |
| Float-valued fields | jsonx decodes integer ids and counts. Decode real floats into `float64` or `json.Number`. |
| Keeping the wire form | The field types marshal as plain numbers, so a value read from `"14"` is written as `14`. |
| Tolerant strings, arrays and objects | jsonx covers the integer that arrives as a number or a string. Tolerant decoding of other shapes stays in your code. |
| Replacing `json.Number` | `json.Number` leaves parsing to each reader. jsonx parses once, under a policy. |

## Capped decoding

A byte cap on the body does not bound the decode: `{}` is two bytes on the wire and a whole Go value once decoded, so a body of empty objects under your byte cap allocates many times its own size through `json.Unmarshal` before your code can count anything. [What the bound costs](docs/capped-decoding.md#what-the-bound-costs) prices it.

`Unmarshal` is the bounded replacement for `json.Unmarshal` on an untrusted body. One call bounds the bytes, the elements at every depth, the nesting depth, and anything after the value:

```go
var rep report
err := jsonx.Unmarshal(body, &rep, jsonx.Limits{MaxBytes: 8 << 20, MaxElements: 500_000})
```

- A zero field of `Limits` takes its `DefaultLimits` value, which is 8 MiB, 100,000 elements and depth 64. No bound is ever read as unbounded.
- Nothing is built into your destination unless the whole document passes, so a refusal leaves it as it was. On success it is replaced, not merged.
- An object that repeats a key is refused. Into a struct, keys are matched case-insensitively, because `json.Unmarshal` fills one struct field from either spelling; into a map, only an exact repeat is refused.
- A string holding invalid UTF-8 or a lone surrogate escape is refused rather than replaced with U+FFFD. A noncharacter, such as U+FFFE, is valid Unicode and decodes as sent.
- With `RefuseUnknownFields` set, an object member that names no field of the struct it decodes into is refused at any depth, as `Decoder.DisallowUnknownFields` judges it, so a misspelt member in a request body is an error rather than a silently dropped value. A map or `any` destination has no unknown members.
- `LimitError` names the bound that fired. `ErrLimit`, `ErrNoDestination`, `ErrTrailingData`, `ErrMalformed`, `ErrDuplicateKey`, `ErrInvalidUTF8`, `ErrUnknownField` and `ErrInvalidLimits` match with `errors.Is`.
- A refusal at a position in the document is an `*OffsetError`: from `Unmarshal`, `ErrMalformed`, `ErrInvalidUTF8`, `ErrDuplicateKey`, `ErrTrailingData` or `ErrUnknownField`, and from `Preflight` or `Decoder.End`, `ErrDuplicateKey` or `ErrTrailingData`. Read its byte `Offset` with `errors.AsType[*jsonx.OffsetError](err)` instead of parsing the error text.
- A failure of `Unmarshal`'s decode, a value its Go type refuses, is a `*ValueError` around `encoding/json`'s or the type's own method's error, whose text can quote the document, and never one of jsonx's own refusals of the document.
- `Fault(err, dst)` renders a decode failure of `Unmarshal`, `encoding/json` or `encoding/json/v2` for a log line or a third-party body, with no document bytes: its class, byte offset, field path through your type, such as `items[2].tags[*]`, and the JSON kinds. A map key renders as `[*]` unless a hook you pass to `Path` names it. `encoding/json` returns the error of a type's own decode method, such as a `time.Time` that does not parse, bare with no field and no offset, so `Fault` answers false for it; `encoding/json/v2` reports it with its path.

For a shape you walk yourself, a `Decoder` reads the token stream and refuses the element that would cross your cap before it is allocated, while matching `json.Unmarshal` on well-formed input.

- `NewDecoder(r, elementBudget)` starts a walk over one JSON value. `Array`, `Map` and `Object` decode a slice, a Go map and a struct-shaped object with `json.Unmarshal`'s null, empty and repeated-key handling, and `Skip` discards an unknown field without building it.
- `Preflight` rejects a body that repeats an object key, before `json.Unmarshal` can replace or merge the values. It bounds no size or count.
- `ErrElementBudget`, `ErrArrayCap`, `ErrMapCap` and `ErrDuplicateKey` match with `errors.Is`. Cap, budget, wrong-shape and duplicate-key errors never quote document bytes; an `ErrDuplicateKey` error gives the byte where the repeated name starts.

`Unmarshal` reads its counting pass through `encoding/json/jsontext`, so jsonx does not build under `GOEXPERIMENT=nojsonv2`.

[Capped decoding](docs/capped-decoding.md) shows both entry points, every call and the rules they share with `json.Unmarshal`.

## Documentation

- [How jsonx decodes a value](docs/how-it-works.md) covers the facts, the order the rules run in, the error type, the field types and the number grammar, for a developer writing a custom policy.
- [Capped decoding](docs/capped-decoding.md) shows both entry points, the API and what they leave out, for a developer decoding a whole untrusted body.
- [Upgrading](docs/migrating.md) lists what each release asks you to change.
- [How capped decoding works](docs/capped-decoding-internals.md) shows the measured cost, the order of the checks and every parity rule, for developers checking the guarantees.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
