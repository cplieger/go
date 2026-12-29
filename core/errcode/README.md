# errcode

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/core/errcode.svg)](https://pkg.go.dev/github.com/cplieger/go/core/errcode) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=core%2Fgo.mod)](https://github.com/cplieger/go/blob/main/core/go.mod)

errcode gives your Go services one machine error-code vocabulary. It holds the grammar a code must match, what a code means to a client, and the facts of a refused field. It supports Linux only.

A machine error code is the short token in an error body's `code` field, such as `host_not_allowed`. A client branches on it and a log query keys on it. So every service that answers one has to agree on which tokens are legal. errcode holds that agreement in one place. It depends only on [`jsonx`](../jsonx), for the largest integer a JavaScript number holds exactly, imports only `slices`, `strconv`, `time` and `unicode/utf8` from the standard library, and is licensed under Apache-2.0.

## Why use it

Each service that writes an error body tends to grow its own copy of the code check, and the copies drift apart. That drift is a live defect: a code one service accepts, another refuses.

- `Code.Valid` is the single grammar. A code is one or more bytes drawn from `a-z`, `0-9` and `_`, in any position.
- No byte position is special, so `2fa_required` and `9lives` are codes. A copy that demands a leading letter refuses them.
- The empty string is not a code. A copy with no non-empty guard accepts it.
- There is no length limit in the grammar. A holder that needs a length bound applies its own, and `errcode` does not take sides. `httpwire` caps its refusal reason at 64 bytes, for example, and that cap stays `httpwire`'s.
- `Spec` is what a code means to a client. So a catalog of codes carries the same facts everywhere: the status, the remediation line, whether the refused request changed nothing, and how long to wait before the next try.
- `Field` is one refused part of a request: its path, a field code and, for a range refusal, the bounds broken. A domain returns `FieldErrors` without naming any wire type, and the server's wire layer words and writes them.

`Spec` holds `Status` as a plain `int` rather than an HTTP constant, so errcode imports no server. A worker or a chart reader can hold a `Spec` without linking `net/http`.

## Install

```sh
go get github.com/cplieger/go/core@latest
```

## Usage

Name the type once where a code enters your code, then check it before it reaches a client:

```go
func writeRefusal(w http.ResponseWriter, code errcode.Code, msg string) {
    if !code.Valid() {
        slog.Warn("refusing to write a malformed error code", "code", string(code))
        code = "invalid_error_code"
    }
    // ... write the envelope
}
```

Validate a code that arrives as a plain string with one conversion:

```go
if !errcode.Code(raw).Valid() {
    return fmt.Errorf("error code %q is not a code: use a-z, 0-9 and _", raw)
}
```

`Code.Valid` is also a method expression, so a predicate value needs no closure:

```go
ok := slices.ContainsFunc(codes, errcode.Code.Valid)
```

Declare your service's catalog as a map, with one `Spec` per code:

```go
var codeSpecs = map[errcode.Code]errcode.Spec{
    "host_not_allowed": {Status: http.StatusForbidden, Remediation: "Use one of the server's configured host names."},
    "rate_limited":     {Status: http.StatusTooManyRequests, Remediation: "Wait for the Retry-After delay, then retry.", NoEffect: true, RetryAfter: time.Minute},
}
```

`NoEffect` records that the refused request changed nothing, so a caller can resend it safely. `Remediation` is one line telling a person or a script what to do next. `RetryAfter` is the wait an answer gives when it names no time of its own. Give every code with status 429 one.

Refuse fields from domain code with facts, never words:

```go
if cfg.Port < 1 || cfg.Port > 65535 {
    return errcode.FieldErrors{{
        Path:  "port",
        Code:  errcode.FieldRange,
        Range: &errcode.Range{Min: new(int64(1)), Max: new(int64(65535)), Of: errcode.RangeValue},
    }}
}
```

`ExampleCode_Valid` and `ExampleField_Valid` on pkg.go.dev are runnable, and `go test` keeps them true.

## API

- `Code` is the token type, a defined string type. `string(c)` converts back with no cost.
- `Code.Valid` reports whether a code is in the grammar. It judges the token alone, and what you do with a code outside the grammar is your policy.
- `Spec` carries `Remediation`, `Status`, `NoEffect` and `RetryAfter`. Its zero value is a valid `Spec` whose `Status` is unset.
- The field codes every holder shares are `Code` constants: `FieldMalformed`, `FieldRequired`, `FieldUnknown`, `FieldEnum`, `FieldUnion`, `FieldRange`, `FieldPattern` and `FieldDuplicate`. A field may also carry a code of its own error row.
- `Field` holds `Path`, `Code` and `Range`. `Field.Valid` reports whether the code is in the code grammar and the path is in the path grammar. It also reports whether the range is valid and set only on `FieldRange`.

  A path is one or more member segments joined by `.`. Each segment is an ASCII letter then ASCII letters, digits and `_`, with its case kept. A name an outside standard fixes, such as the Push API's `expirationTime`, is a valid member.

  Each segment may be followed by elements in brackets, such as `items[2].key` or `custom[host.reenrol_required]`. An element is 1 to 128 bytes of valid UTF-8 with no `[`, `]`, `/` or control character. So it can hold a list index, an item's id or a map key.
- `Range` holds `Min` and `Max`, each optional, and `Of`, one of `RangeValue`, `RangeCharacters`, `RangeBytes` and `RangeItems`, which `RangeUnit.Values` lists. `Range.Valid` reports a known unit, each bound within ±(2^53 − 1), the integers a JavaScript number holds exactly, and `Min` not above `Max`.
- `FieldErrors` is a list of `Field` that is an `error`. Return it only when it holds a field, since an empty one is still a non-nil error. Its text is a count, such as `errcode: 2 fields refused`, and never a path, because a path can hold a map key the client chose.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/core/errcode).

## The grammar judges the token, nothing else

`Code.Valid` answers one question: is this string in the grammar? It does not decide what happens next, because that answer differs by holder. An HTTP server substitutes a code of its own and keeps serving. A validator of a config file returns an error naming the bad value. A code generator refuses to generate. errcode returns a `bool` and leaves the choice with you.

For the same reason errcode holds no catalog type. Which codes your service answers is your answer set, and only you can say whether two catalogs conflict.

## Unsupported by design

errcode has no `String` method, because `Code` is a string type already. It has no JSON methods, because a defined string type marshals as its string. It has no constructor that validates, because a code is a constant in almost every call site and `Valid` is one call. It has no sentinel code to substitute for a bad one, because what to write instead is each service's own policy.

## Documentation

- [Upgrading](docs/migrating.md) lists what each change asks you to edit.

## Contributing

Issues and pull requests are welcome. The [shared contributing rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) apply.

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](../LICENSE).
