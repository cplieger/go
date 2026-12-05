# Migrating to the first train-1 dev tag

This v1.0.0 dev tag serves a smaller API than earlier dev tags:

- `New` refuses `Keyed` rows until a later v1.0.0 dev tag.
- `Mount`, `Table.Mounts` and `Endpoint.Cacheable` are removed. `Cacheable` comes back in a later dev tag, on Public rows only.
- `BindRaw` is removed, so `Raw` and `Redirect` rows bind through `BindProducer`.
- `Derive` refuses a scheme no row accepts.

## Keyed rows

`New` refuses a table with a `Keyed` row. `Idempotency-Key` replay comes back in a later v1.0.0 dev tag. Until then:

1. Remove `Keyed`, `Window` and `Result` from each row.
2. Remove `x-idempotency` and the required `Idempotency-Key` parameter from each operation in the committed document.
3. Make each such write safe to resend another way, for example with `IfMatch`, or let the client read the result before it retries.

## Mounts

`Mount` and `Table.Mounts` are removed. A later v1.0.0 dev tag replaces them with wrapping and upgrade bindings. To upgrade:

1. Move each mount row into `Table.Endpoints` and bind it with `BindProducer`, so the binder guards, decodes and answers it like any other row.
2. Or serve the mounted handler outside the API, on its own path beside it, and remove its operations from the committed document.

## Cacheable rows

`Endpoint.Cacheable` is removed, and every answer is `no-store`. A later v1.0.0 dev tag adds it back, on Public rows only. To upgrade:

1. Remove `Cacheable` from each row.
2. A `Conditional` row still answers 304 to a matching `If-None-Match`, so a client that keeps the body and its `ETag` still revalidates without reading the body again.

## Schemes no row accepts

`Derive` refuses a `Table.Schemes` entry that no row names in `Access.Schemes`, typed or `SchemeNone`. `New` already holds the document's `components.securitySchemes` to the table's typed schemes, so the document declares exactly the schemes its rows accept. To upgrade:

1. Remove each `Table.Schemes` entry no row's `Access.Schemes` names.
2. Remove its entry from `components.securitySchemes` in the committed document, and the `components.securitySchemes` member when none is left.

## BindRaw

`BindRaw` is removed. A `Raw` or `Redirect` row binds with `BindProducer`, whose function returns the error it failed with, so a failed download is aborted instead of read as complete. To upgrade:

1. Replace `httpwire.BindRaw(name, h)` with `httpwire.BindProducer(name, func(w http.ResponseWriter, r *http.Request) error { ... })`.
2. Return each error the producer meets, a source or copy error included, rather than writing a partial answer and returning.
3. Keep any recovering middleware outside the producer, so a panic reaches the binder.
4. Stop setting `Transfer-Encoding` in a producer: the binder drops it, so an answer of no declared length is chunked.

## Documents wiregen wrote before this tag

`New` reads an absent `no_effect` or `pre_lookup` as false and requires `additionalProperties: false` on the schema of a closed request type. A document an earlier wiregen wrote can fail both checks. Regenerate it with the wiregen release that pins this tag. A row taking a bytes body (`RequestTypes`) now holds `bad_body` in its union, for an empty upload, so its operation's `x-error-codes` publishes `bad_body` at 400.
