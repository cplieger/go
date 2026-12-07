# Migrating

Each breaking release of wiregen v3 lists here what to change before upgrading to it, newest first, in three parts: your source, the wire, and stored state.

## Upgrading to v3.0.0-dev.17

v3.0.0-dev.2 to v3.0.0-dev.16 carry v3.0.0-dev.1's API with newer dependencies, so these steps apply from any earlier v3 tag. This release builds on httpwire v1.0.0-dev.20.

### Source

- Drop `Registry.Check` and the `Drift` types (`Drift`, `DriftKind`, `DriftStale`, `DriftMissing`, `DriftExtra`): run your generator in CI and fail when the committed `*.gen.*` files differ from its output, as cplieger/ci's wiregen drift step does for any `package main` that imports wiregen.
- Call `httpwire.WireVersion(doc)` in place of `wiregen.WireVersion`.
- Drop `Registry.DocumentOnly`: every row now gets its client function, so give a row the browser must not call an access rule that refuses it.
- Drop `Registry.TSNameOverride`, `Registry.EnumTSNameOverride` and `Registry.PathNameOverride`: rename the Go type to change its TypeScript name, component name and decoder error path. A type or enum named as a TypeScript reserved word is refused; rename it.
- Drop `Registry.Mappings` and the `Mapping` type: a field whose type only writes itself through `MarshalJSON` is refused, so give it a plain wire type of your own and convert at the handler. `time.Time` and `json.RawMessage` still generate.
- Drop `WithServers`, `Server` and `ServerVariable`, and `OpenAPIInfo.SecuritySchemes` and `SecurityScheme`: declare each scheme in `httpwire.Table.Schemes` and name the ones a row accepts in its `Access.Schemes`.
- Drop the file, import and header options (`WithTypesFile`, `WithDecodersFile`, `WithValidatorsFile`, `WithEventsFile`, `WithConstantsFile`, `WithClientFile`, `WithTypesImport`, `WithValidatorsImport`, `WithArbitrariesImport`, `WithTransportImport`, `WithHeaderComment`). Every TypeScript output takes its fixed name under `WithTSDir` (`types.gen.ts`, `decoders.gen.ts`, `validators.gen.ts`, `events.gen.ts`, `constants.gen.ts`, `client.gen.ts`), so update the imports that named the old files. Replace `WithArbitrariesFile(name)` with `WithArbitraries(true)`, which writes `arbitraries.gen.ts`.
- Point a hand-written transport at the client by resolving `@cplieger/reactive/fetch` to it with a bundler alias, in place of `WithTransportImport`. It reads keyedness and the window from the spec's `replay: {windowMs}`, sends `opts.key` as `Idempotency-Key` and `opts.expect` as `Account-Expect`, and handles the spec's `route`, `noEffect`, `preLookup`, `setsAccount`, `headers` and a `{kind: "bytes", value, type}` body, as [the transport module](http-client.md#transport-module) states. `ERROR_CODES` entries carry `noEffect` and `preLookup`.
- Pass a `Keyed` row's idempotency key as `opts.key` in place of `{attempt: {state, request}}`; `KeyedOpts`, `KeyedResult`, `ActionState`, `Prepared` and `Expect` are gone. Pass the expected account as `opts.expect`, a string, in place of `Expect {account, generation}`. Read a `Keyed` row's window from its `request()` spec as `replay.windowMs`; descriptors drop `idempotencyWindowMs`.
- On a `Public` conditional row, pass the validator as the second argument, then the options: `coversGet({id}, etag, opts)` in place of `coversGet({id, ifNoneMatch: etag})`, and `coversGetEndpoint.request({id}, etag)` likewise. A conditional row that is not `Public` takes no validator and its result has no `NotModified` arm, since its answers are `no-store`: drop the argument.
- Pass each `Headers` field of a row as its own argument, named from the header in camel case (`Fixture-As` is `fixtureAs`), and the body of a `RequestTypes` row as a `Blob`, with `bodyType` when the row lists more than one media type.
- Mark the change feed row with httpwire's `Feed`: the row name `events.stream` no longer yields `x-feed` and `FEED_VERSION`. A `ClientHeader` naming a header httpwire or the transport sets is refused.
- Set `WithTSDir` to write TypeScript: a run without it now writes only the document, and a run that sets neither `WithTSDir` nor `WithOpenAPIFiles` is refused. `WithArbitraries(true)`, `WithDeadsetEdges`, `Registry.Constants` and a registry with no `Table` are refused without `WithTSDir`.
- Drop from `Types` every struct or named map a row, event or union reaches: it is generated as if listed. Two reached types with one generated name are refused naming both import paths; rename one.

### Wire

- The document has no `servers`: serve it beside the API it describes, since its paths resolve against where it is served.
- Every struct component states `additionalProperties: false`, as httpwire's binder reads it.
- `components.securitySchemes` holds only the schemes some row names, and each operation's `security` lists its row's schemes.
- `x-error-codes` entries carry `pre_lookup: true` where the catalog flags the code.
- A conditional read's 200 declares a required `ETag` header, and a `RequestTypes` row a required `requestBody` with one entry per media type.

### Stored state

None. Regenerate every output and commit it.

## Upgrading to v3.0.0-dev.1

### Source

- Replace every `github.com/cplieger/go/wiregen/v2` import with `github.com/cplieger/go/wiregen/v3` and run `go get github.com/cplieger/go/wiregen/v3`.
- Move your routes from `Registry.Endpoints` to a derived httpwire table in `Registry.Table`: `Registry.Endpoints`, `Registry.ErrorEnvelope` and the `Endpoint`, `Header`, `Kind`, `Success`, `ErrorRef` and `SecurityRequirement` types are removed, and every error body is `httpwire.Envelope`.
- Pass `WithServers` for the document's servers in place of `Endpoint.Servers`, and add `WithOpenAPIFiles`, which a registry with a table needs.
- Replace a `Pattern() string` method on a wire type, which wiregen now refuses: a fixed set of values becomes a `StringEnum` or `TextEnum`, any other shape an `encoding.TextUnmarshaler` with a `MaxBytes` bound, and a `Mappings` schema keeps to the keywords `httpwire.ParseSchema` reads.
- Point a hand-written transport named by `WithTransportImport` at the new contract, or drop `WithTransportImport` to use `@cplieger/reactive/fetch`: it exports `ClientResult<T, E>` in place of `ApiResult<T, E>`, reads `spec.answers[status]` to pick the body reader and `spec.body.value` for a JSON body, and for a `Keyed` row exports `Expect`, `ActionState`, `Prepared` and `KeyedResult` and sends `Idempotency-Key` from the attempt's state.
- Pass the answer's status as the second argument where your code calls a descriptor's `decode` itself.
- Call a `Keyed` row's function with the attempt, `{attempt: {state, request}}`, in place of an idempotency key.

### Wire

- Stop reading `x-personal` and `x-events-access` from the document, which no longer carries them.

### Stored state

None. Regenerate every output and commit it.
