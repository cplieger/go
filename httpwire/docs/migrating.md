# Migrating

## Upgrading to the next dev tag

### Source

1. `New` takes a `WithSealer` sealer that holds no key, a nil one included, where it refused one. An app whose key file is not yet created can pass its `Sealer` and start serving.

### Logs

1. The binder's log lines name an error by its Go type in an `error_type` attribute and no longer carry its text in `error`. Log the error's text in your own code, where you know it holds no secret, before you return it.

### Wire

1. Regenerate the committed document with the wiregen release that pins this tag: every `List` row's union gains `sealing_key_unavailable`.
2. Handle `sealing_key_unavailable` (503, `NoEffect` and `PreLookup`, with `Retry-After`) on list reads: the server's sealing key is not loaded, so wait and retry. A list read under such a sealer answered `internal_error` or `internal_not_run` (500) before.

## Upgrading to v1.0.0-dev.16

This dev tag reads requests more strictly, owns more of each answer and serves a smaller API than v1.0.0-dev.15 and earlier dev tags:

- `New` refuses `Keyed` rows until a later v1.0.0 dev tag.
- `Mount`, `Table.Mounts` and `Endpoint.Cacheable` are removed. `Cacheable` comes back in a later dev tag, on Public rows only.
- `BindRaw` is removed, so `Raw` and `Redirect` rows bind through `BindProducer`.
- Every row that is not Public names the security schemes it accepts, and the guard reports the scheme and the account it admitted.

Make the source edits first, then regenerate the document with the wiregen release that pins this tag, then update clients and stored state.

### Source

1. Implement `Guard.Scheme(r)`, naming the table scheme that admitted the request, and `Guard.AccountHint(r)`, answering the request's account hint and whether the principal is a session.
2. Answer each account hint as 128 bits of unpadded base64url, 22 characters, from `Guard.AccountHint` and `SetAccountHint`.
3. Call `SetAccountHint` on every successful answer of a `SetsCredential` row, with `""` for a sign-out.
4. Pass `WithGuard` to an API that has a Public `SetsCredential` row.
5. Declare the table's `Schemes`, and name each row's accepted schemes in `Access.Schemes`. `Access` now holds a slice, so compare two values field by field instead of with `==`.
6. Declare `RequestTypes` on every `Raw` write that reads its body. Without it, the handler reads an empty body.
7. Move `SetsCredential` off every `Stream` row, and `PersonActions` off every GET row.
8. Give two rows of one method paths that no single request can match.
9. Finish every `Catalog` change before `New`. A served catalog refuses changes.
10. Remove `MaxKept` from each row, and any use of `KeptAnswer.Oversize` and `OutcomeOversize`.
11. An `IdempotencyStore` of your own implements the new interface: `Load` takes the current time, `Save` is gone, and `Holder`, `Confirm`, `Sweep`, `Mark` and `LatestExpiry` are added.
12. Follow the sections below for `Keyed` rows, mounts, `Cacheable` rows, schemes no row accepts and `BindRaw`.

### Wire

1. Regenerate the committed document with the wiregen release that pins this tag. `New` reads an absent `no_effect` or `pre_lookup` as false, so the document publishes each flag the catalog sets true. It also requires `additionalProperties: false` on the schema of every closed request type, each member an answer type writes in its closed answer schema, every success status a row answers, a required `const` of its mapped value on each discriminator case's tag, the table's `components.securitySchemes` and each operation's security requirements, and a required `requestBody` listing exactly a row's `RequestTypes`.
2. The new document has a new wire version. A client built against the old document reads `wire_mismatch` (409) on every write until it loads the new one.
3. Send `Account-Expect` on every write from a session and on every write to a row that signs a principal in or out, naming the account the request was built for, `""` when signed out. Read it from the `Account-Hint` answer header. A missing or wrong one answers `account_mismatch` (409).
4. Handle the new codes: `internal_not_run` (500) for a fault before the handler ran, so `internal_error` now always means the request may have run; `upload_over_cap` (413, which may have run) where a bytes row's handler reads past its cap, in place of `body_too_large`; `bad_body` (400) for an empty upload, which each bytes row's `x-error-codes` publishes at 400; `invalid_path` (404) for a path value outside its type; and `invalid_body` (400) for a body its schema refuses.
5. Expect `Cache-Control: no-store` on every answer. `Wire-Version`, `X-Request-Id`, `Account-Hint` and `Cache-Control` are the binder's, whatever a handler or middleware sets.
6. When the server sets `ClientFloor.Required`, a client sends its version header on those requests, or reads `upgrade_required` (400). The floor now runs before routing.
7. A refusal may carry `detail`, the code's typed detail, and a `range` field error may carry the bound it broke. The TypeScript `decodeEnvelope` reads both. The TypeScript package needs `target` and `lib` at ES2024 or later and Node.js 22 or later.

### Stored state

1. Idempotency records written by an earlier dev tag are never read, since the store now keys each record by a slot hash and `New` serves no `Keyed` row. Delete them or leave them.
2. If your sessions keep an account hint, store 128 random bits as 22 base64url characters. Give each existing session such a hint before this tag serves it, or sign those sessions out.
3. List cursors keep their format, so a cursor sealed before the upgrade still opens.

### Keyed rows

`New` refuses a table with a `Keyed` row. `Idempotency-Key` replay comes back in a later v1.0.0 dev tag. Until then:

1. Remove `Keyed`, `Window` and `Result` from each row.
2. Remove `x-idempotency` and the required `Idempotency-Key` parameter from each operation in the committed document.
3. Make each such write safe to resend another way, for example with `IfMatch`, or let the client read the result before it retries.

### Mounts

`Mount` and `Table.Mounts` are removed. A later v1.0.0 dev tag replaces them with wrapping and upgrade bindings. To upgrade:

1. Move each mount row into `Table.Endpoints` and bind it with `BindProducer`, so the binder guards, decodes and answers it like any other row.
2. Or serve the mounted handler outside the API, on its own path beside it, and remove its operations from the committed document.

### Cacheable rows

`Endpoint.Cacheable` is removed, and every answer is `no-store`. A later v1.0.0 dev tag adds it back, on Public rows only. To upgrade:

1. Remove `Cacheable` from each row.
2. A `Conditional` row still answers 304 to a matching `If-None-Match`, so a client that keeps the body and its `ETag` still revalidates without reading the body again.

### Schemes no row accepts

`Derive` refuses a `Table.Schemes` entry that no row names in `Access.Schemes`, typed or `SchemeNone`. `New` already holds the document's `components.securitySchemes` to the table's typed schemes, so the document declares exactly the schemes its rows accept. To upgrade:

1. Remove each `Table.Schemes` entry no row's `Access.Schemes` names.
2. Remove its entry from `components.securitySchemes` in the committed document, and the `components.securitySchemes` member when none is left.

### BindRaw

`BindRaw` is removed. A `Raw` or `Redirect` row binds with `BindProducer`, whose function returns the error it failed with, so a failed download is aborted instead of read as complete. To upgrade:

1. Replace `httpwire.BindRaw(name, h)` with `httpwire.BindProducer(name, func(w http.ResponseWriter, r *http.Request) error { ... })`.
2. Return each error the producer meets, a source or copy error included, rather than writing a partial answer and returning.
3. Keep any recovering middleware outside the producer, so a panic reaches the binder.
4. Stop setting `Transfer-Encoding` in a producer: the binder drops it, so an answer of no declared length is chunked.
5. Stop reaching the connection through `Unwrap` on a producer's writer. Use `http.ResponseController` to flush and set deadlines.
