# Migrating to the first train-1 dev tag

This v1.0.0 dev tag serves a smaller API than earlier dev tags. Three features are refused at startup until later tags ship them again, and a table may no longer declare a scheme it does not use.

## Keyed rows

`New` refuses a table with a `Keyed` row. `Idempotency-Key` replay comes back in a later v1.0.0 dev tag. Until then:

1. Remove `Keyed`, `Window` and `Result` from each row.
2. Remove `x-idempotency` and the required `Idempotency-Key` parameter from each operation in the committed document.
3. Make each such write safe to resend another way, for example with `IfMatch`, or let the client read the result before it retries.

## Mounts

`Derive` refuses a table with `Mounts`. AL8's wrapping and upgrade bindings replace them. Until then:

1. Move each mount row into `Table.Endpoints` and bind it with `BindRaw`, so the binder guards, decodes and answers it like any other row.
2. Or serve the mounted handler outside the API, on its own path beside it, and remove its operations from the committed document.

## Cacheable rows

`Derive` refuses `Cacheable` on every row. Every answer is `no-store`. Cacheable returns with AL8, on Public rows only. Until then:

1. Remove `Cacheable` from each row.
2. A `Conditional` row still answers 304 to a matching `If-None-Match`, so a client that keeps the body and its `ETag` still revalidates without reading the body again.

## Schemes no row accepts

`Derive` refuses a `Table.Schemes` entry that no row names in `Access.Schemes`, typed or `SchemeNone`. `New` already holds the document's `components.securitySchemes` to the table's typed schemes, so the document declares exactly the schemes its rows accept. To upgrade:

1. Remove each `Table.Schemes` entry no row's `Access.Schemes` names.
2. Remove its entry from `components.securitySchemes` in the committed document, and the `components.securitySchemes` member when none is left.
