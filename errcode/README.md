# errcode

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/errcode.svg)](https://pkg.go.dev/github.com/cplieger/go/errcode) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=errcode%2Fgo.mod)](https://github.com/cplieger/go/blob/main/errcode/go.mod)

errcode gives your Go services one machine error-code vocabulary: the grammar a code must match, and what a code means to a client.

A machine error code is the short token in an error body's `code` field, such as `host_not_allowed`. A client branches on it and a log query keys on it, so every service that answers one has to agree on which tokens are legal. errcode holds that agreement in one place. It uses only the standard library, imports nothing at all, and is licensed under Apache-2.0.

## Why use it

Each service that writes an error body tends to grow its own copy of the code check, and the copies drift apart. That drift is a live defect: a code one service accepts, another refuses.

- `Code.Valid` is the single grammar. A code is one or more bytes drawn from `a-z`, `0-9` and `_`, in any position.
- No byte position is special, so `2fa_required` and `9lives` are codes. A copy that demands a leading letter refuses them.
- The empty string is not a code. A copy with no non-empty guard accepts it.
- There is no length limit in the grammar. A holder that needs a length bound applies its own, and `errcode` does not take sides. `httpwire` caps its refusal reason at 64 bytes, for example, and that cap stays `httpwire`'s.
- `Spec` is what a code means to a client, so a catalog of codes carries the same three facts everywhere: the status, the remediation line, and whether the refused request changed nothing.

`Spec` holds `Status` as a plain `int` rather than an HTTP constant, so errcode imports no server. A worker or a chart reader can hold a `Spec` without linking `net/http`.

## Install

```sh
go get github.com/cplieger/go/errcode@latest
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
    "rate_limited":     {Status: http.StatusTooManyRequests, Remediation: "Wait for the Retry-After delay, then retry.", NoEffect: true},
}
```

`NoEffect` records that the refused request changed nothing, so a caller can resend it safely. `Remediation` is one line telling a person or a script what to do next.

`ExampleCode_Valid` on pkg.go.dev is runnable, and `go test` keeps it true.

## API

- `Code` is the token type, a defined string type. `string(c)` converts back with no cost.
- `Code.Valid` reports whether a code is in the grammar. It judges the token alone, and what you do with a code outside the grammar is your policy.
- `Spec` carries `Remediation`, `Status` and `NoEffect`. Its zero value is a valid `Spec` whose `Status` is unset.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/errcode).

## The grammar judges the token, nothing else

`Code.Valid` answers one question: is this string in the grammar? It does not decide what happens next, because that answer differs by holder. An HTTP server substitutes a code of its own and keeps serving. A validator of a config file returns an error naming the bad value. A code generator refuses to generate. errcode returns a `bool` and leaves the choice with you.

For the same reason errcode holds no catalog type. Which codes your service answers is your answer set, and only you can say whether two catalogs conflict.

## Unsupported by design

errcode has no `String` method, because `Code` is a string type already. It has no JSON methods, because a defined string type marshals as its string. It has no constructor that validates, because a code is a constant in almost every call site and `Valid` is one call. It has no sentinel code to substitute for a bad one, because what to write instead is each service's own policy.

## Contributing

Issues and pull requests are welcome. The [shared contributing rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) apply.

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
