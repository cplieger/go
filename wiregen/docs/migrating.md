# Migrating

Each breaking release of wiregen v3 lists here what to change before upgrading to it, newest first, in three parts: your source, the wire, and stored state.

## Upgrading to v3.0.0-dev.2

### Source

- Pass a conditional row's validator as the second argument, after the arguments object: `coversGet({id}, etag)` in place of `coversGet({id, ifNoneMatch: etag})`, and `coversGetEndpoint.request({id}, etag)` likewise. The arguments interface no longer has an `ifNoneMatch` member. Called without the validator, the result has no `NotModified` arm.
- A hand-written transport named by `WithTransportImport` exports `EndpointSpec<S, M>` and `ConditionalSpec<S>` with the 2xx statuses and the method as type parameters, `ConditionalSpec` with a required `ifNoneMatch`, `StorableSpec<S>`, the union of the two, and a `clientRequest` that infers `S` from the spec's `answers` and returns the `NotModified` arm for any spec whose type does not name `ifNoneMatch` as `undefined`, so a stored spec whose type dropped the validator keeps the 304 in its result.

### Wire

Nothing changes on the wire.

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
