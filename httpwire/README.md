# httpwire

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/httpwire.svg)](https://pkg.go.dev/github.com/cplieger/go/httpwire) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=httpwire%2Fgo.mod)](https://github.com/cplieger/go/blob/main/httpwire/go.mod) [![npm](https://img.shields.io/npm/v/@cplieger/httpwire)](https://www.npmjs.com/package/@cplieger/httpwire) [![JSR](https://jsr.io/badges/@cplieger/httpwire)](https://jsr.io/@cplieger/httpwire)

httpwire declares your Go app's JSON API once, as a table of rows, and binds typed handlers to it, with a matching TypeScript package that decodes the same wire in the browser.

The Go module depends on this repository's [httpserver](https://github.com/cplieger/go/tree/main/httpserver), [sealed](https://github.com/cplieger/go/tree/main/sealed), [slogx](https://github.com/cplieger/go/tree/main/slogx) and [textsafe](https://github.com/cplieger/go/tree/main/textsafe) modules, and on their own dependencies as `go.mod` lists them. Both halves are licensed under Apache-2.0.

## Why use it

httpwire is built for a Go server whose browser client is generated from the same table, where any disagreement between the two must fail in a test.

- `New` checks the table against its handlers and options at start, and joins the problems its checks find into one error.
- Every refusal is one error envelope, at the catalog's status for its code.
- A request is guarded before it is decoded, and decoded strictly: unknown fields, a body not sent as `application/json` and a value outside its schema are refused before the handler runs.
- `If-Match` tags and sealed list cursors that page both ways are built in. A `Keyed` row replays the kept answer of a write resent with the same `Idempotency-Key`.
- `httpwiretest.Contract` checks the answers to a test's cases against their rows, and `httpwiretest.AccessMatrix` checks the guard against the `Expect` its owner writes, on every row.

Consider [huma](https://github.com/danielgtaylor/huma) if you want the OpenAPI document generated from your handlers at run time across several routers.

## Install

```sh
go get github.com/cplieger/go/httpwire@latest
npx jsr add @cplieger/httpwire  # or: npm i @cplieger/httpwire
```

## Usage

```go
catalog, err := httpwire.NewCatalog()
if err != nil {
	return err
}
table := &httpwire.Table{
	Prefix:  "/api",
	Catalog: catalog,
	Endpoints: []httpwire.Endpoint{{
		Name: "items.get", Method: http.MethodGet, Path: "/items/{id}",
		Summary: "Read an item", Description: "Reads one item.",
		Params: reflect.TypeFor[itemRef](), Response: reflect.TypeFor[item](),
		Access: httpwire.Access{Class: httpwire.Public},
	}},
	Areas: []httpwire.Area{{Name: "items", Description: "The items the app keeps."}},
}
get := func(_ context.Context, c httpwire.Call[itemRef, httpwire.None, httpwire.None, httpwire.None]) (item, error) {
	return item{ID: string(c.Params.ID), Name: "first"}, nil
}
api, err := httpwire.New(table, []httpwire.Binding{httpwire.Bind("items.get", get)},
	httpwire.WithSchema(openapiJSON))
```

`ExampleNew` in `example_test.go` runs this with its document, and `go test` keeps it true. The document is the one [wiregen](https://github.com/cplieger/go/tree/main/wiregen) writes from the same table, committed beside it. A row that is not `Public` also needs `WithGuard`, a two-method `Guard` (`Admit` and `Codes`) whose `Admit` returns an `Admission` the binder writes, and `WithCursorOwner`, and `New` refuses the table without them. Pass `WithSealer(keyFile.Sealer())`, a [go/sealed](https://github.com/cplieger/go/tree/main/sealed) v2 key file's sealer, so list cursors outlive a restart. [`WithSealer`](https://pkg.go.dev/github.com/cplieger/go/httpwire#WithSealer) gives the key httpwire derives from it, and [Pages](docs/concepts/paging.md) says what a list read answers until its key loads.

## API

- `Table`, `Endpoint`, `Area`, `Access`, `Kind`, `Owner`, `Scheme` and `Derive` declare the API, each row with a one-line `Summary` and each row-name area described once in `Table.Areas` or an adapter's `Areas`, and `Table.Derived` tells a generator the table passed `Derive`; a table's `Schemes` and each row's `Access.Schemes` say how a request is authenticated. `Bind`, `BindProducer` (a `Raw` or `Redirect` row, whose producer returns the error it failed with and whose answer is held until it returns nil; a `Raw` row serves HTTP/1.1 and HTTP/2 only), `BindStream`, `Call`, `None`, `Status` and `Answer` bind handlers, `DescriptionAdapter`'s rows serve the API's own document, with `WithReference` its human reference page, and its RFC 9727 catalog at `/.well-known/api-catalog`, every answer then linking each of the document and the reference the table mounts, and `Concepts` answers the shared concepts its rows use, which wiregen writes into the document; a `Call` carries the row's path, query, body and request headers. A `Raw` row names the media types it may answer in `ContentTypes`; a row taking a bytes body names its media types in `RequestTypes` and reads it from `Call.Upload` or `r.Body`, and a `Conditional` Raw GET row answers 304 to a matching `If-None-Match`.
- `CheckHeaders` checks a `Headers` struct as `Derive` does, and `HeaderFields` describes its fields as header parameters.
- `Bounds`, `IntBound`, `IdempotencyKeyMin`, `IdempotencyKeyMax`, `PersonOnlyDescription` and `RequestMemberOptional` give a generator the library's own wire bounds, texts and request members.
- `New` and its `With*` options build an `API`, which serves the table. `Guard` admits each request with an `Admission` (`Admitted`, `Refuse`, `Unknown`) naming a `Principal` (`Anonymous`, `SessionPrincipal`, `KeyPrincipal`), which a handler reads with `PrincipalOf`; `ShapeGuard` and `PersonGuard` are a guard's optional parts.
- `Catalog`, built whole by `NewCatalog` from one `Spec` set per library plus the app's own, `PlainSpecs` lifting a library's plain `errcode.Spec` set into one, `Error` with its `errcode.Field` list, `Upstream`, `Envelope` with its `EnvelopeField` list, `FieldCodes`, `DecodeEnvelope` and `Union` describe refusals, and a `Code` constant names each built-in code, such as `CodeNotFound`. Each wire code is an `errcode.Code`, so `httpservertest.CheckCodeSpecs` finds every code an app answers.
- `Page`, `Cursor`, `Limit`, `List`, `Seal` and `Open` serve pages and handles. `WithIdempotency` with `IdempotencyOptions` and an `IdempotencyStore` (`Load` and `Confirm` over `IdempotencyKey` and `KeptAnswer`) serves `Keyed` rows, whose handler reads its `IdempotencyCall` with `Idempotency` and commits its answer with `KeepAnswer`; `IdempotencyPolicy` and `PolicyOf` give a generator a row's replay window.
- `WireVersion` and the `Pattern*` constants describe the document.
- `httpwiretest` holds `Contract`, `WithSameShape`, `AccessMatrix` with its `Credential` kinds and `Expect`, and `Sentinels`.
- `jsonshape` holds how `encoding/json` selects a struct's members, picks a type's codec on each side and plans a map key, over any handle a reader names its types by (`Select`, `Members`, `Classify`, `PlanKey`), so the binder and wiregen describe one type alike; it imports only the standard library.
- The TypeScript package decodes envelopes and instants and writes a tag's `If-Match` header, and its `./testing` entry holds the fakes and fixtures; [web/README.md](web/README.md) documents it.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/httpwire) and [JSR](https://jsr.io/@cplieger/httpwire/doc).

## Every row runs in one order

The listener's gates answer first, in front of the API: the Host check and the trusted-proxy transport check, then the canonical-path check, which answers `non_canonical_path` to a path that is not canonical. They write through `api.Responder()`, so their refusals of a path the API claims, its decoded `Prefix` with the paths under it or one of its `/.well-known/` rows' decoded paths, carry the API's `Wire-Version`, and every row lists their codes. A request that reaches the API first meets the client version floor, before routing, so an old client calling a path that is gone reads the install line. On a table whose `Table.CredentialNames` names a credential, a write passes only below httpserver's `HTTPSGate` or `HTTPGate` whose cross-origin check covers those names, and else answers `internal_not_run`. Then every row meets the guard, the key rate and, on a `Held` row, the app's hold, in that order, and only then is the request read, in two stages. The wire stage reads what an idempotency fingerprint covers: the body's media type, the body as one JSON value, `If-Match` and `Idempotency-Key`. The typed stage reads the path, query, headers, body and cursor into the row's types; on a `Keyed` row it runs after the idempotency lookup, so a kept answer replays even when a later release's types would refuse its request. A write naming another `Wire-Version` answers `wire_mismatch` before either stage. So a refused principal is never decoded, and an idempotency key is never looked up for a caller the guard has not admitted. A path value outside its type answers `invalid_path` (404), since it names no resource, a body its type refuses `invalid_body`, and a refused request header `bad_header`.

A handler's error answers through the row's union: an `*Error` whose code the union holds, else the first owner sentinel it wraps, else `internal_error`, logged. [The binder](docs/binder.md) covers the order, request headers, idempotency and person-only actions.

## The wire both halves agree on

Every answer the API writes carries `Wire-Version`, the first 16 hex characters of the SHA-256 of the committed document's bytes, and the request's `X-Request-Id`. Refusals are one envelope (`code`, `message`, `remediation`, `request_id`, optional `reason`, `fields`, `retry_after_ms`, `upstream` and `detail`), decoded by the same rules in Go and TypeScript. A List row's page carries `offset`, `total` and cursors sealed by [go/sealed](https://github.com/cplieger/go/tree/main/sealed) under a key derived from `WithSealer`'s sealer, or from an ephemeral one without it, which expire after 24 hours, or sooner at a key rotation or, under the ephemeral sealer, a restart, bound as [Pages](docs/concepts/paging.md) gives. [The wire](docs/wire.md) and its [concepts](docs/concepts) give the headers, the envelope bounds, the page rules and the tag form.

## Documentation

- [The binder](docs/binder.md) describes how a row is admitted, decoded and answered, for anyone writing handlers or a guard.
- [The wire](docs/wire.md) describes the headers, envelope, pages, tags and document rules, for anyone writing a client.
- [Testing an API](docs/testing.md) covers `httpwiretest` and the TypeScript fixtures, for anyone writing handler tests.
- [The app API layer](docs/app-api-layer.md) is the guide for an app built on httpwire: the one route table, errors and codes, keys and replay, the two ports, surfaces outside the table, and tests.
- [Coverage of an app's API](docs/testing-coverage.md) covers how an app proves every feature its API serves is tested from outside, on both ports.
- [Migrating](docs/migrating.md) lists the upgrade steps for each dev tag, for anyone moving an app to a newer httpwire.
- [web/README.md](web/README.md) documents the TypeScript package.

## Contributing

Issues and pull requests are welcome. The [shared contributing rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) apply.

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
