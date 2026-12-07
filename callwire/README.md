# callwire

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/callwire.svg)](https://pkg.go.dev/github.com/cplieger/go/callwire) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=callwire%2Fgo.mod)](https://github.com/cplieger/go/blob/main/callwire/go.mod)

callwire answers your API's clients when a [callgate](https://github.com/cplieger/go/tree/main/callgate) gate refused a call: it turns the refusal into an [httpwire](https://github.com/cplieger/go/tree/main/httpwire) error with its `Retry-After` and declares the refusal codes for your catalog. It maps only the gate's refusals: an open check's wire answer is your app's own, built over callgate's `Checker`.

It is its own module so that an app that calls an upstream and serves no API adopts callgate without requiring httpwire or httpserver. It depends on the callgate, errcode, httpwire and httpserver modules and is licensed under Apache-2.0.

## Why use it

callwire is built for Go servers whose handlers call an upstream through callgate and answer through httpwire.

- A refusal's `Retry-After` and `retry_after_ms` count down to the gate's `Until`, and httpwire's writer rounds both up, so a client never retries early. That holds for any wait a `time.Duration` can represent: a deadline more than about 292 years away answers the maximum `Duration`.
- Every code a gate's refusal carries is declared once with its status and a default remediation, and a test keeps the list equal to the codes callgate writes.

Consider using callgate alone if your app serves no API, because then it needs none of this.

## Install

```sh
go get github.com/cplieger/go/callwire@latest
```

## Usage

```go
if err := catalog.AddOwned(callwire.CodeSpecs()); err != nil {
    return err
}
codes := append(slices.Sorted(maps.Keys(callwire.CodeSpecs())), "outcome_unknown")
table.Endpoints = append(table.Endpoints, httpwire.Endpoint{
    Name: "items.merge", Method: http.MethodPost, Path: "/items/merge",
    Codes: codes, // Summary, Access and the rest as usual
})
```

httpwire answers a code a row does not declare as `500 internal_error`, so each row whose handler answers a refusal lists the refusal codes in its `Codes`. The list above holds every code `CodeSpecs` declares; a row may keep only the codes its calls can meet. `outcome_unknown` is httpwire's own code, owed by a row whose handler runs `Act`.

The handler answers the gate's refusal and returns any other error as usual:

```go
res := b.Act(ctx, callgate.Person, merge)
res = callgate.Settle(ctx, res, readBack)
if w, ok := callwire.Refusal(res, time.Now()); ok {
    return w
}
return res.Err
```

A read through `Call` passes its error as `callgate.Result{Err: err}`, since a `Call` answers no outcome.

The package examples on pkg.go.dev show a refusal's wire answer and the declared codes, and `go test` keeps them true.

## API

- `Refusal(r, now)` builds the `*httpwire.Error` for an action's `callgate.Result`, and answers false when the result is `OutcomeOK`, its error holds no gate refusal, or the refusal is a fault in the app's code (below). A write that may have run, `OutcomeUnknown`, answers httpwire's `outcome_unknown` first (502, not `NoEffect`), even when its error is a gate refusal of the read that followed the write, so a client reads the result before it sends the write again. On a `Keyed` row, replay under the same `Idempotency-Key` follows httpwire's tag that serves `Keyed` rows. Run `callgate.Settle` first when the action has a re-read, so a write that landed answers its success. `write_redirect` keeps its own code. `binding_released`, `gate_removed` and `write_unclassified` are faults in the app's code: `Refusal` answers false, the handler returns the error, and httpwire logs it at ERROR and answers `internal_error`, even where the app's catalog owns one of those names. Any other refusal answers its code. Its `RetryAfter` is `Until` minus `now`, never below zero and at most the maximum `Duration` (about 292 years), and httpwire's writer rounds it up on the wire. Its `Upstream` names the `Service`, and is nil when the service is empty. `now` is the caller's clock, so `Refusal` reads no time itself.
- `CodeSpecs()` returns the ten codes a refusal answers with their statuses and default remediations, for `Catalog.AddOwned`. The map is the caller's own copy, and the app may replace each remediation's words with its own. `store_unavailable`, `write_unclassified`, `binding_released` and `gate_removed` are left out: the first is the server's own code, and httpwire answers the others as `internal_error`.

`Refusal` has a stable shape. `CodeSpecs` is usable now: it keys its map on httpserver's `ErrorCode`, which a later dev tag may change.

callwire pins httpwire v1.0.0-dev.19 and httpserver/v2 v2.0.0-dev.16. Both predate httpwire's errcode port, which moves httpwire and httpserver onto the errcode module's codes, so callwire converts each `errcode.Code` to httpserver's `ErrorCode` itself. A later callwire dev tag moves `Refusal` and `CodeSpecs` onto the tags that carry that port.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/callwire). callgate's [refusal codes](https://github.com/cplieger/go/blob/main/callgate/docs/codes.md) page lists when each code is written.

## Contributing

Issues and pull requests are welcome. The [shared contributing rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) apply.

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
