# callgate

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/callgate.svg)](https://pkg.go.dev/github.com/cplieger/go/callgate) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=callgate%2Fgo.mod)](https://github.com/cplieger/go/blob/main/callgate/go.mod)

callgate gives your Go app one gate per upstream service, which every call to that service passes: it waits out the service's rate limits, stops sending a credential the service refused, caps your writes and tells you whether a failed write may have run.

It replaces the backoff, pause and retry rules each client otherwise writes for itself. It is licensed under Apache-2.0.

## Why use it

callgate is built for Go services that call APIs they do not run, such as a forge, an indexer or a subtitle site, from a person's press and from their own background loops.

- A rate-limit answer holds the pool it names, or the whole service, until the end the answer states, else on a curve from one minute to fifteen, never longer than 24 hours.
- A credential the service refuses is disabled durably, at once when your client attributes the refusal to it, else after three refusals in a row, and comes back through a passing connection test or a new credential.
- A person's call is served first and passes the cooldowns and pacing your background calls meet.
- A write that fails tells you whether it may have run, so you never send a merge or a grab twice.

Consider your HTTP client's own retries if you call one upstream from one place and never write to it.

## Install

```sh
go get github.com/cplieger/go/callgate@latest
```

## Usage

```go
gate, err := callgate.New(callgate.Config{
    Service:  "sonarr",
    Classify: classify,
    Disables: store,
})
if err != nil {
    return err
}
b := gate.Bind(apiKey)
err = b.Call(ctx, callgate.Person, func(ctx context.Context) error {
    return client.Rescan(ctx, id)
})
```

The package examples on pkg.go.dev show the common cases, and `go test` keeps them true.

## API

- `New` builds a service's gate from its `Config`, and `Bind` binds a credential to it.
- `Binding.Call` runs a call through the gate, and `Probe` is the connection test.
- `State` is what the service's row shows, and a `*RefusedError` names the refusal's `Code` and when it ends.
- The `callwire` package maps those onto `httpwire`: `Refusal` builds a refusal's error envelope, `CodeSpecs` declares the codes for `Catalog.AddOwned`, and `ReadSource` answers one source of an open check. The root package links neither `httpwire` nor `httpserver`.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/callgate).

## Contributing

Issues and pull requests are welcome. The [shared contributing rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) apply.

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
