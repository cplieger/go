# wiregen

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/wiregen/v3.svg)](https://pkg.go.dev/github.com/cplieger/go/wiregen/v3) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=wiregen%2Fgo.mod)](https://github.com/cplieger/go/blob/dev/wiregen/go.mod)

wiregen generates TypeScript types, validating JSON decoders, a typed HTTP client and an OpenAPI 3.1 document from your Go structs and your [httpwire](https://github.com/cplieger/go/tree/dev/httpwire) table, so your TypeScript front end checks every payload your Go server sends.

It replaces hand-written TypeScript interfaces, type guards and API descriptions. It runs at build time on Linux only, from a short Go program, and depends on `golang.org/x/tools`, `github.com/cplieger/go/core/errcode`, `github.com/cplieger/go/core/filesafe`, `github.com/cplieger/go/httpwire` and `github.com/cplieger/go/sse/v3`. The generated client calls `@cplieger/reactive/fetch`, and imports `@cplieger/httpwire`'s `If-Match` formatter when a row takes an `If-Match`. The generated types need no npm package. The decoders need `@cplieger/httpwire` only when a `time.Time` crosses, for its `parseInstant`, and the optional property-test module needs fast-check. It is licensed under Apache-2.0.

## Why use it

It suits a Go server that sends JSON or Server-Sent Events to a TypeScript client, where both sides must agree on every field.

- Each decoder checks every field and throws a `TypeError` naming the JSON path, such as `$.user.id: expected number, got string`, and never the value it refused.
- Optional fields, `null` values and field names follow `encoding/json`, including `omitempty`, `omitzero`, embedded structs and `[]byte` as base64.
- A field whose JSON shape cannot be checked, such as an `any` or a `time.Duration`, fails generation instead of becoming `unknown`.
- Go doc comments become JSDoc, enum members come from the type's `Values()` and union cases from its `Cases()`, the methods httpwire's binder reads, and bound methods become schema and decoder checks.
- Client calls return per-endpoint error unions, and it can also write a decoder per Server-Sent Event and a fast-check arbitrary per type.
- A configuration error stops it before any file is written, and its output is byte-identical between runs.

Consider [tygo](https://github.com/gzuidhof/tygo) if you want TypeScript types alone from a `tygo.yaml` config. It keeps comments and writes a Go generic type as one generic TypeScript type, where wiregen writes one type per instantiation.

## Install

```sh
go get github.com/cplieger/go/wiregen/v3@latest
```

## Usage

You call wiregen from a short generator program that registers your types, then run that program with `go run` or `go generate`. wiregen ships no command of its own. Your types must live in an importable package, because wiregen reads them from source and cannot load `package main`.

```go
// Package wire holds the JSON types the server sends.
package wire

// Status is a user's account state.
type Status string

// User status values.
const (
	StatusActive Status = "active"
	StatusBanned Status = "banned"
)

// User is one account.
type User struct {
	// ID is the user's unique identifier.
	ID     int    `json:"id"`
	Name   string `json:"name"`
	Status Status `json:"status"`
}
```

```go
// cmd/wire-codegen/main.go
package main

import (
	"context"
	"log"

	"github.com/cplieger/go/wiregen/v3"

	"example.com/app/wire"
)

func main() {
	r := wiregen.Registry{
		Enums:  []wiregen.EnumRef{wiregen.StringEnum[wire.Status]()},
		Events: []wiregen.Event{{Name: "user", Data: wiregen.TypeRef[wire.User]()}},
	}
	if err := r.Generate(context.Background(), wiregen.WithTSDir("web/wire")); err != nil {
		log.Fatal(err)
	}
}
```

Running `go run ./cmd/wire-codegen` writes four files to `web/wire`: `types.gen.ts`, `decoders.gen.ts`, `events.gen.ts` and `validators.gen.ts`, the module the decoders import their checks from. The `ID` comment becomes JSDoc on the `User` interface, and the decoder reads:

```ts
const STATUSS = ["active", "banned"] as const;

export const decodeUser: Decoder<User> = (v) => {
  const o = asObject(v, "$.user");
  const out: User = {
    id: reqNum(o, "id", "$.user"),
    name: reqStr(o, "name", "$.user"),
    status: reqOneOf(o, "status", STATUSS, "$.user"),
  };
  return out;
};
```

`STATUSS` is the generated list of `Status` values that `reqOneOf` accepts. Add `//go:generate go run ./cmd/wire-codegen` to a Go file to regenerate with `go generate ./...`. [Generated files](docs/generated-files.md) covers the events module, and [Typed HTTP client](docs/http-client.md) covers the endpoint table, the client and the OpenAPI document.

## API

- A `Registry` is plain data: `Table`, `Types`, `Enums`, `Unions`, `Events`, `OpenAPI`, `Constants` and `TSNames`. `Table` is an app's derived httpwire table, the one route list: its rows become the operations, the client and the events, so a registry with a `Table` leaves `Events` empty, and one with no `Table` writes types only ([Typed HTTP client](docs/http-client.md#generating-from-an-httpwire-table)). Register each root struct, or a named map type for an open JSON object, with `TypeRef[T]()`; every struct or named map it, a row, an event or a union reaches through its fields is generated without being listed. An instantiation of a generic type, `TypeRef[wire.List[wire.Peer]]()`, generates under the name `List_Peer`; each type argument is a builtin, an enum, or a struct or named map, generated as it is reached ([Generic types](docs/type-mapping.md#generic-types)). Register the instantiation itself when it is the whole body, and embed it in a struct of your own only to add fields beside it. A `Union` tags a struct by one field, lists each case's fields in `Cases`, types a `json.RawMessage` per case with `Payload` and `PayloadTypes`, and names the fields each case always sends in `Required` ([Unions](docs/type-mapping.md#unions)). A type that a row, event or union names is generated without being listed. A type or enum takes its Go name in TypeScript; `TSNames` renames one, keyed by its `TypeRef`, so two packages' `Kind` can both generate ([Identifiers](docs/type-mapping.md#identifiers)).
- Register an enum by its type: `StringEnum[T]()` for a string type, `TextEnum[T]()` for a `uint8` type whose `MarshalText` names its members. The type lists its members in `Values() []string`, and a union's type names its cases in `Cases()` ([Enums](docs/type-mapping.md#enums)).
- `Registry.Generate(ctx, opts ...Option)` writes the TypeScript files under `WithTSDir(dir)` the OpenAPI document at each `WithOpenAPIFiles(paths...)` path and its human reference at `WithReferenceFiles(htmlPath, markdownPath)`, each only when its option is set; a `Table` requires the document and its reference, and a run that sets neither `WithTSDir` nor `WithOpenAPIFiles` is refused. The reference is a script-free HTML page an app serves beside its document, and a Markdown page GitHub renders ([The API reference](docs/reference.md)). Beside the TypeScript, `wiregen-manifest.json` pairs each generated export with its Go symbol, for a dead-code analysis reading both languages ([The manifest](docs/generated-files.md#the-manifest)). CI regenerates and diffs the committed `*.gen.*` files, and the manifest from the next cplieger/ci release ([Checking the committed files](docs/generated-files.md#checking-the-committed-files)). `WithRequireJSONTags(true)` refuses an untagged field, and `WithArbitraries(true)` adds the property-test module. The TypeScript files' names, imports and header are fixed.

`Generate` returns an error for a configuration problem, a nil `Registry` or a nil context, and nothing exported panics. [Options and fields](docs/configuration.md) lists each option with its default, and the full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/wiregen/v3).

## The httpwire table is authoritative

An app declares its routes once, in an `httpwire.Table`. The server's `httpwire.New` binds them, and the app's generator hands the same table, run through `httpwire.Derive`, to wiregen, so no second route list can drift from it:

```go
// cmd/gen/main.go
package main

import (
	"context"
	"log"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"

	"example.com/app/internal/wirespec"
)

func main() {
	d, err := httpwire.Derive(wirespec.Table(), wirespec.GuardCodes)
	if err != nil {
		log.Fatal(err)
	}
	r := wiregen.Registry{Table: d, OpenAPI: wiregen.OpenAPIInfo{Title: "Notes"}}
	err = r.Generate(context.Background(), wiregen.WithTSDir("web/src/wire"), wiregen.WithOpenAPIFiles("api/openapi.gen.json"),
		wiregen.WithReferenceFiles("api/api-reference.gen.html", "api/api-reference.gen.md"))
	if err != nil {
		log.Fatal(err)
	}
}
```

Each row gets an arguments interface, an error union of the codes `Derive` gave it, a descriptor, and a function over one transport, `clientRequest(spec, decode, opts)` from `@cplieger/reactive/fetch`, returning `ClientResult<T, E, S>`, `S` the row's success statuses. `ENDPOINTS` and `ERROR_CODES` hold every descriptor and code for a test's fake server, and `WIRE_VERSION` the version of the API. A row can answer several success statuses, each with its own body, and its function decodes the body the answer's status declares. A path argument that is empty, `.` or `..`, or holds a lone surrogate, answers `invalid` before any request: the client checks each argument as one segment, where `@cplieger/reactive/fetch` only neutralises dot segments in the whole path it is handed. The server passes the committed document to `httpwire.New` with `WithSchema`, which refuses to start when it no longer matches the table, so the app's CI regenerates it and fails on a difference ([Checking the committed files](docs/generated-files.md#checking-the-committed-files)). A registry with no `Table` writes types, decoders and events, and no client. [Typed HTTP client](docs/http-client.md) has the table, the client and the transport contract.

## Decoders follow encoding/json

wiregen reads your types from source with `go/packages` and applies the field rules of `encoding/json`, so the TypeScript matches what your server puts on the wire.

- Unexported fields are skipped, except an unexported embedded struct with a json name, which is one member. A field `encoding/json` can leave out, such as an `omitempty` or `omitzero` field or, in an answer, one promoted through an embedded pointer, becomes optional, `key?: T`; in a request, promotion through an embedded pointer makes no field optional, as httpwire's binder reads it. A pointer field with no omit option is always written, as `null` when nil, so it is required and nullable, `key: T | null`. An untagged field takes its Go name.
- A string or string enum field tagged `wiregen:"const=<value>"` becomes that literal, such as `type: "bins"`, and its decoder accepts that value alone, so a union of such types narrows on the field.
- `time.Time` becomes `string`, `json.Number` becomes `number`, `[]byte` becomes a base64 `string`, and a type implementing `encoding.TextMarshaler` becomes `string`.
- `json.RawMessage` becomes `unknown`, and is the one opaque type allowed.
- A JSON `null` decodes to `null` for a required pointer field, and otherwise to the field's empty value instead of an error: `undefined` for an optional field, `[]` or `{}` for a required slice or map, and `""` for a required `[]byte`.
- A field the Go type does not declare is ignored, as `encoding/json` ignores it, and only the object's own properties are read, so a key such as `__proto__` or `constructor` is plain data.

## Strict mode

`Generate` refuses a field whose shape the client could not check, and lists every refusal it finds while planning at once, each at its field's or registered type's path: an interface or `any`, an inline anonymous struct, a `json.Marshaler` or a registered struct with a marshaler, a fixed-size array, a `,string` option `encoding/json` ignores, a `time.Duration`, and an integer whose `Range` passes ±(2^53-1), the maximum safe integer of a JavaScript number, past which not every integer is exact (send it with `,string`). An integer with no `Range` has that limit by itself. In a JSON request body it also refuses a field whose reader need not read back the form the client sends, such as a `TextMarshaler` without `UnmarshalText` and the cases [Byte slices](docs/type-mapping.md#byte-slices) names; parameters and query are read from URL text. Durations cross as `int64` milliseconds in a field named with an `_ms` suffix, because `encoding/json` writes a `time.Duration` as integer nanoseconds. A type whose wire form wiregen cannot read crosses as a plain wire type of your own, converted at the handler. [Type mapping](docs/type-mapping.md) has every rule, the enums, the bounds, the unions and the nullability the OpenAPI document states per direction.

## Unsupported by design

- A Go generic type itself. Register each instantiation, which generates one TypeScript type of its own.
- `tstype` struct tags. Each TypeScript type is read from its Go type, so the decoder checks the shape it names.

## Documentation

- [Options and fields](docs/configuration.md) lists every option, registry field and helper type, with defaults.
- [Type mapping](docs/type-mapping.md) shows how each Go type becomes TypeScript and a schema, with strict mode, enums, bounds and unions.
- [Generated files](docs/generated-files.md) covers the files `Generate` writes, its errors, the validators and events modules, the check that keeps the committed files current and the manifest.
- [Typed HTTP client](docs/http-client.md) covers generating from an httpwire table, what a row may hold, the generated client, the transport module and the OpenAPI document.
- [Migrating](docs/migrating.md) lists what to change before upgrading to each breaking release.
- [Property-test arbitraries](docs/arbitraries.md) describes the fast-check module and how its values are drawn.

## Contributing

Issues and pull requests are welcome. See [CONTRIBUTING.md](CONTRIBUTING.md).

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
