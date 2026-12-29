# jsonx

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/core/jsonx.svg)](https://pkg.go.dev/github.com/cplieger/go/core/jsonx) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=core%2Fgo.mod)](https://github.com/cplieger/go/blob/main/core/go.mod)

jsonx reads JSON that somebody else wrote. It bounds a whole document before it builds anything, and it reads an integer that arrives as `14`, `"14"`, `null`, `"unknown"` or `9.0` under one policy you choose.

It stands on Go's own `encoding/json/v2` and adds what that leaves to you: limits, an error you can log, and odd integers. It uses only the standard library at run time and is licensed under Apache-2.0.

## Why use it

jsonx is built for Go code that decodes the answers of an API it does not control, or the requests of a client it does not trust.

- One call bounds the bytes, the number of elements and the depth. `{}` is two bytes on the wire and a whole Go value once decoded, so a limit on the bytes alone leaves a large body cheap to send and expensive to read.
- Every refusal says what and where, such as `wrong type at byte 38 in hosts[*].ports[1]: want number, got string`. It repeats nothing of the document, so it is safe to log.
- Three ready-made policies read an integer that an API sends in several shapes, each as a field type for your struct.
- It never truncates `9.9` to `9` or rounds a large id through `float64`.

Use `encoding/json/v2` alone if you trust who wrote the document. Consider [go-viper/mapstructure](https://pkg.go.dev/github.com/go-viper/mapstructure/v2) if you want weak typing on every field of generic map data at once, through its `WeaklyTypedInput` option.

## Install

```sh
go get github.com/cplieger/go/core@latest
```

## Usage

### A whole document

```go
var rep report
err := jsonx.Unmarshal(body, &rep, jsonx.Limits{MaxBytes: 8 << 20, MaxElements: 500_000})
if refused, ok := errors.AsType[*jsonx.Error](err); ok {
    log.Warn("the answer cannot be read", "kind", refused.Kind, "at", refused.Offset, "in", refused.Path(nil))
}
```

A limit you leave at zero takes its default: 8 MiB, 100,000 elements and a depth of 64. [Reading a whole document](docs/limits.md) has the rules and every kind of refusal.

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

### One integer

```go
v, err := jsonx.ParseInt[int64](data, jsonx.Strict())        // an error unless an integer, null or ""
t, terr := jsonx.ParseInt[int64](data, jsonx.TolerantZero()) // odd values become 0, a malformed string is an error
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

- A whole document: `Unmarshal(data, v, lim)` with `Limits` and `DefaultLimits()`. Its refusals are an `*Error` with a `Kind`.
- One integer: `ParseInt[T](data, policy)` for any `Integer` type. `Classify(data)` returns the `Facts` of one value.
- Policies: `Policy`, `Disposition` with `Reject`, `Zero` and `Accept`, and the ready-made `TolerantZero()`, `Strict()` and `StrictAbsentZero()`. A fact field added later keeps, at its zero value, what every policy does today.
- Field types: `TolerantZeroInt`, `StrictInt` and `StrictAbsentZeroInt`, each a `json.Unmarshaler` for one ready-made policy.
- Facts: `Facts` with its `Shape` and the `Shape*` constants, and `WasString` for a value that arrived quoted.
- Errors of the integers: `*ParseError`, with one `Reason` constant per rule. `ErrConfig` is a wrong call, such as a negative limit.
- `MaxSafeInteger`, 2^53-1, the largest integer every JSON reader keeps exactly (RFC 7493 section 2.2).

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/core/jsonx).

## The three policies

`TolerantZero()` keeps a record from failing on one bad field. Every odd shape or out-of-range value becomes 0, so an upstream placeholder neither fails the record nor passes as a valid id. The one error is a string that is not valid JSON, such as `"unterminated`, because that is a corrupt document rather than an odd value. It accepts integral float forms and padded strings. A fractional value becomes 0 rather than being truncated, because `9.9` cut to `9` would point at a different record. It limits values to 0 through `math.MaxInt32`, the range real ids fall in, so `-3` also becomes 0. To widen it, copy the policy and raise `MaxValue`.

`Strict()` accepts an integer written as a number or as a quoted string, anywhere in the `int64` range. It reads `null` and `""` as 0, and every other value is an error.

`StrictAbsentZero()` behaves like `Strict()` and also reads zero-length input as 0. Use it when your code calls `ParseInt` with empty bytes for a field the JSON left out.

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

[How jsonx reads an integer](docs/how-it-works.md) gives the order the rules run in, the error type and the number grammar.

## Unsupported by design

| Feature | Reason |
| --- | --- |
| Truncating fractional values | 9.9 truncated to 9 points at a different record. `Fractional` has no `Accept`. |
| Float-valued fields | jsonx decodes integer ids and counts. Decode real floats into `float64` or `json.Number`. |
| Keeping the wire form | The field types marshal as plain numbers, so a value read from `"14"` is written as `14`. |
| Tolerant strings, arrays and objects | jsonx covers the integer that arrives as a number or a string. Tolerant decoding of other shapes stays in your code. |
| Reading a stream piece by piece | `encoding/json/jsontext` does it. [Reading a stream](docs/limits.md#reading-a-stream) shows how. |
| Replacing `json.Number` | `json.Number` leaves parsing to each reader. jsonx parses once, under a policy. |

## Documentation

- [How jsonx reads an integer](docs/how-it-works.md) covers the facts, the order the rules run in, the error type, the field types and the number grammar, for a developer writing a custom policy.
- [Reading a whole document](docs/limits.md) covers the limits, the rules, every kind of refusal and what to use for a stream.
- [Upgrading](docs/migrating.md) lists what each release asks you to change.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](../LICENSE).
