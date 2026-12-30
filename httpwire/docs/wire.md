# The wire

This page describes what an httpwire API sends and accepts, for anyone writing a client or reading its answers by hand.

## Headers

Each header's rules are in the concept that owns it: [`Wire-Version`](concepts/wire-version.md), [`Account-Expect` and `Account-Hint`](concepts/accounts.md), [`X-Request-Id`](concepts/request-id.md), [`Idempotency-Key`](concepts/idempotency.md), [`If-Match`](concepts/if-match.md), [`If-None-Match`](concepts/conditional.md), [`List-Version`](concepts/streams.md), and [`Cache-Control`, `Retry-After`, a row's own headers and HTTP versions](concepts/transport.md). wiregen writes each concept a table's rows use into its document, as `x-concepts`, and into its reference.

## The error envelope

[The error envelope](concepts/envelope.md) lists its members and their bounds.

## Request bodies

[Request bodies](concepts/bodies.md) gives what a row takes and how a body is refused.

## Pages

[Pages](concepts/paging.md) gives a List row's query, its answer and its cursors.

## Tags

[Tags and `If-Match`](concepts/if-match.md) gives a tag's form and how a stale one is refused.

## Sending a write again

[Sending a write again](concepts/resend.md) says which writes a client repeats on its own after a lost answer, for how long, and what each answer means then.

## The document

wiregen writes the OpenAPI 3.1 document from the table and its Go types. The server serves its bytes as committed, and `info.version` holds the table's `Version` ([the wire version](concepts/wire-version.md)). Its schema keywords are:

- `type`, `properties`, `required`, `additionalProperties`, `propertyNames`, `items`, `enum`, `const`
- `minimum`, `maximum`, `maxLength`, `x-min-bytes`, `x-max-bytes`, `pattern`, `minItems`, `maxItems`
- `$ref`, `anyOf`, `oneOf`, `discriminator`
- the annotations `description`, `format`, `contentEncoding` and `default`

Each comes from a Go method or kind: `minimum` and `maximum` from `Range` or the integer kind, which ends at ±(2^53 - 1), `x-min-bytes`, `x-max-bytes` and `maxLength` from `Bytes`, `minItems` and `maxItems` from `Count`, `enum` from `Values`, and `oneOf` with its `discriminator` from `Cases`. A `pattern` is one of the six `Pattern*` constants, which both halves match with one verdict.

A success declared with no body, a 204 or a JSON operation's 202 for work not done when it answers (RFC 9110 section 15.3.3), has no `content` in the document and is sent with no `Content-Type`.

A `Keyed` operation carries `x-idempotency`, the policy the binder enforces (`PolicyOf` answers it for a row): `window_s`, the row's window in whole seconds, rounded down. A shorter window raises the first number of the API's version. Every operation that writes carries `x-resend`: `by`, which is `key`, `tag` or `never`, and `gone`, the code by which a `DELETE` under a tag says that the thing is not there (`ResendOf` and `Endpoint.Gone` answer them for a row). A write that may no longer be repeated raises the first number too. A query parameter that repeats is `type: array` with `items`, `minItems`, `maxItems`, `style: form` and `explode: true`; a client sends one `name=value` per element.
