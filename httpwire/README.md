# httpwire

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/httpwire.svg)](https://pkg.go.dev/github.com/cplieger/go/httpwire) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=httpwire%2Fgo.mod)](https://github.com/cplieger/go/blob/dev/httpwire/go.mod) [![npm](https://img.shields.io/npm/v/@cplieger/httpwire)](https://www.npmjs.com/package/@cplieger/httpwire) [![JSR](https://jsr.io/badges/@cplieger/httpwire)](https://jsr.io/@cplieger/httpwire)

httpwire declares your Go app's JSON API once, as a table of rows, and binds typed handlers to it, with a matching TypeScript package that decodes the same wire in the browser. The Go module supports Linux only.

The Go module depends on this repository's [httpserver](https://github.com/cplieger/go/tree/dev/httpserver) module, on [sealed](https://github.com/cplieger/go/tree/dev/core/sealed), [slogx](https://github.com/cplieger/go/tree/dev/core/slogx) and [textsafe](https://github.com/cplieger/go/tree/dev/core/textsafe) of its [core](https://github.com/cplieger/go/tree/dev/core) module, and on their own dependencies as `go.mod` lists them. Both halves are licensed under Apache-2.0.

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

`ExampleNew` in `example_test.go` runs this with its document, and `go test` keeps it true. The document is the one [wiregen](https://github.com/cplieger/go/tree/dev/wiregen) writes from the same table, committed beside it. A row that is not `Public` also needs `WithGuard`, a two-method `Guard` (`Admit` and `Codes`) whose `Admit` returns an `Admission` the binder writes, and `WithCursorOwner`, and `New` refuses the table without them. Pass `WithSealer(keyFile.Sealer())`, a [go/sealed](https://github.com/cplieger/go/tree/dev/core/sealed) v2 key file's sealer, so list cursors outlive a restart. [`WithSealer`](https://pkg.go.dev/github.com/cplieger/go/httpwire#WithSealer) gives the key httpwire derives from it, and [Pages](docs/concepts/paging.md) says what a list read answers until its key loads.

## API

- `Table`, `Endpoint`, `Area`, `Access`, `Kind`, `Owner`, `Scheme` and `Derive` declare the API, and `Table.Derived` tells a generator the table passed `Derive`; a table's `Schemes` and each row's `Access.Schemes` say how a request is authenticated. `Bind`, `BindProducer` (a `Raw` or `Redirect` row, with `NoParts` where it declares none), `BindStream`, `BindHandler` (a row whose adapter [admits it itself](docs/binder.md#rows-an-adapter-admits), with `ExpectAccount` and `Table.AdmittedBy`), `Call`, `None`, `Status` and `Answer` bind handlers, `DescriptionAdapter`'s rows serve the API's own document, with `WithReference` its human reference page, and its RFC 9727 catalog at `/.well-known/api-catalog`, and `Concepts` answers the shared concepts its rows use, which wiregen writes into the document; a `Call` carries the row's path, query, body and request headers. A `Raw` row names the media types it may answer in `ContentTypes`; a row taking a bytes body names its media types in `RequestTypes` and reads it from `Call.Upload` or `r.Body`. A `Conditional` Raw GET row answers [conditional reads](docs/concepts/conditional.md).
- `CheckHeaders` checks a `Headers` struct as `Derive` does, and `HeaderFields` describes its fields as header parameters. `Table.GuardHeaders` declares the headers only the guard reads, and `GuardHeaderFields` describes a row's.
- `Bounds`, `IntBound`, `IdempotencyKeyMin`, `IdempotencyKeyMax`, `PersonOnlyDescription` and `RequestMemberOptional` give a generator the library's own wire bounds, texts and request members.
- `New` and its `With*` options build an `API`, which serves the table. `Guard` admits each request with an `Admission` (`Admitted`, `Refuse`, `Unknown`) naming a `Principal` (`Anonymous`, `SessionPrincipal`, `KeyPrincipal`), which a handler reads with `PrincipalOf`; `ShapeGuard`, `PersonGuard` and `KeyActionGuard` are a guard's optional parts.
- `Catalog`, built whole by `NewCatalog` from one `Spec` set per library plus the app's own, `PlainSpecs` lifting a library's plain `errcode.Spec` set into one, `Error` with its `errcode.Field` list, `Upstream`, `Envelope` with its `EnvelopeField` list, `FieldCodes`, `DecodeEnvelope` and `Union` describe refusals, and a `Code` constant names each built-in code, such as `CodeNotFound`. Each wire code is an `errcode.Code`, so `httpservertest.CheckCodeSpecs` finds every code an app answers.
- `Endpoint.Check`, `BindCheck` and `FindingsOf` let a form learn what a save would refuse while somebody fills it in, from the one rule that the save runs too.
- `Page`, `Cursor`, `Limit`, `List`, `Seal` and `Open` serve pages and handles. `WithIdempotency` with `IdempotencyOptions` and an `IdempotencyStore` (`Load` and `Confirm` over `IdempotencyKey` and `KeptAnswer`) serves `Keyed` rows, whose handler reads its `IdempotencyCall` with `Idempotency` and commits its answer with `KeepAnswer`; `IdempotencyPolicy` and `PolicyOf` give a generator a row's replay window.
- `Offers` says in an answer what can be done with a thing now, and why not: `OfferOf` makes each offer from the rule the call runs too, and `OffersOf` fills the answer ([What can be done with a thing now](docs/binder.md#what-can-be-done-with-a-thing-now)).
- `APIVersion` is the version of a table's API (`Table.Version`), which every answer carries, `ParseAPIVersion` reads one, and `VersionAnswer` is the answer of `document.version`, to which `WithAppVersion` adds the app's own. [The version of an API](docs/api-version.md) says which change raises which number. `DocumentDigest` and the `Pattern*` constants describe the document.
- `httpwiretest` holds `Contract`, `WithSameShape`, `WithEveryRow`, `WithSecrets`, `AccessMatrix` with its `Credential` kinds and `Expect`, `AccessDocument`, `AccessReads`, `AccessEnded`, and `Sentinels`.
- `jsonshape` holds how `encoding/json` selects a struct's members, picks a type's codec on each side and plans a map key, over any handle a reader names its types by (`Select`, `Members`, `Classify`, `PlanKey`), so the binder and wiregen describe one type alike; it imports only the standard library.
- The TypeScript package decodes envelopes and instants and writes a tag's `If-Match` header, and its `./testing` entry holds the fakes and fixtures; [web/README.md](web/README.md) documents it.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/httpwire) and [JSR](https://jsr.io/@cplieger/httpwire/doc).

## Every row runs in one order

The listener's gates answer first, in front of the API, and write through `api.Responder()`, so their refusals of a path the API claims carry its `Wire-Version`. A request that reaches the API meets the client version floor before routing, so an old client calling a path that is gone reads the install line. Then its row's checks run, the guard's among them, and only then is the request read, in a wire stage and a typed stage, with a `Keyed` row's idempotency lookup between the two. So a refused principal is never decoded, and an idempotency key is never looked up for a caller the guard has not admitted. [The order on every row](docs/binder.md#the-order-on-every-row) gives each step and its answers.

A handler's error answers through the row's union, by the rules in [Answers and errors](docs/binder.md#answers-and-errors). [The binder](docs/binder.md) covers the order, request headers, idempotency and person-only actions.

## The wire both halves agree on

Every answer the API writes carries `Wire-Version` ([Wire version](docs/concepts/wire-version.md)) and the request's `X-Request-Id` ([Request ids](docs/concepts/request-id.md)). Refusals are one [envelope](docs/concepts/envelope.md), decoded by the same rules in Go and TypeScript. A List row's page carries `offset`, `total` and sealed cursors, as [Pages](docs/concepts/paging.md) gives. [The wire](docs/wire.md) and its [concepts](docs/concepts) give the headers, the envelope bounds, the page rules and the tag form.

## Documentation

- [The binder](docs/binder.md) describes how a row is admitted, decoded and answered, for anyone writing handlers or a guard.
- [The wire](docs/wire.md) describes the headers, envelope, pages, tags and document rules, for anyone writing a client.
- [The version of an API](docs/api-version.md) says which change raises which number of `Wire-Version`, for whoever changes an API.
- [Testing an API](docs/testing.md) covers `httpwiretest` and the TypeScript fixtures, for anyone writing handler tests.
- [The app API layer](docs/app-api-layer.md) is the guide for an app built on httpwire: the one route table, errors and codes, keys and replay, the two ports, surfaces outside the table, and tests.
- [Live lists](docs/live-lists.md) is for an app whose pages show at once what somebody else changed.
- [Jobs over the API](docs/jobs.md) is for an app that has long work to start, watch and stop.
- [Coverage of an app's API](docs/testing-coverage.md) covers how an app proves every feature its API serves is tested from outside, on both ports.
- [Log lines](docs/logs.md) lists every line httpwire writes, for anyone reading an app's log or building an alert on it.
- [Migrating](docs/migrating.md) lists the upgrade steps for each dev tag, for anyone moving an app to a newer httpwire.
- [web/README.md](web/README.md) documents the TypeScript package.

## Contributing

Issues and pull requests are welcome. The [shared contributing rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) apply.

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
