# The wire

This page describes what an httpwire API sends and accepts, for anyone writing a client or reading its answers by hand.

## Headers

| Header | Direction | Rule |
| --- | --- | --- |
| `Wire-Version` | answer, and a write's request | Every answer carries it, whatever a handler set. A write that names another one answers `wire_mismatch` (409), and so does a `Keyed` write naming none; any other request naming none passes |
| `Account-Expect` | request | One sf-string naming the account the request was built for, `""` signed out. A malformed one, two field lines, one naming another account than the principal's, `""` from a principal that is not signed out (an API key included), any value from a principal with no account hint, or none on a session's write or on any write to a row that signs a principal in or out, answers `account_mismatch` (409); any other request naming none passes |
| `Account-Hint` | answer | An sf-string naming the principal's account, `""` for none, on every answer written once the principal is resolved, a replay and `account_mismatch` included, whatever a handler set. A sign-in or sign-out answer names the account it leaves signed in. An answer written before the principal is resolved (the client floor, routing, the cross-origin check, maintenance, the outage, the guard's refusals) carries none |
| `X-Request-Id` | both | The context's id, else a valid inbound one, else a fresh one. Every answer carries this request's id, whatever a handler set, and a refusal's `request_id` is the same id, except that a replayed answer keeps the first request's |
| `Idempotency-Key` | request | One quoted string of 22 to 255 base64url characters (a UUID passes) on a `Keyed` row, refused on any other |
| `If-Match` | request | One quoted tag on an `IfMatch` row: missing is `if_match_required` (428), malformed `if_match_invalid`, another tag `stale_version` (412) |
| `Feed-Position` | answer | Every 2xx of a row with `Changes`, from the change feed |
| `Cache-Control` | answer | `no-store` on every answer, refusals, replays and bodiless answers included, whatever a handler set |
| `Retry-After` | answer | Whole seconds, rounded up, on a refusal that carries a wait; the envelope's `retry_after_ms` gives the exact wait |

A row may also take request headers of its own, each an `in: header` parameter of its operation. A header name matches in any case. Each takes one value, and a required one missing, one sent twice, or a value outside its schema answers `bad_header` (400), with a `fields` entry per refused header named canonically (`X-Thing`). No row takes `Wire-Version`, `Account-Expect`, `X-Request-Id`, `Idempotency-Key`, `If-Match`, `If-None-Match`, a credential, body framing or connection header, or the client version header as its own.

The wire version is the first 16 lowercase hex characters of the SHA-256 of the document's normal form. The normal form drops `summary` and `description` where each is an OpenAPI keyword, the top-level `info` object and each `x-error-codes` entry's `remediation`, then writes the rest with sorted keys and no whitespace. So editing a description never moves the version.

## The error envelope

Every refusal is one JSON object, decoded by the same rules in Go (`DecodeEnvelope`) and TypeScript (`decodeEnvelope`).

| Member | Rule |
| --- | --- |
| `code` | required, one or more lowercase ASCII letters, digits and `_` |
| `message` | required, at most 4 KiB |
| `remediation` | required, at most 4 KiB |
| `request_id` | required: this request's id, except that a replayed answer keeps the first request's |
| `reason` | optional, the same grammar as `code`, at most 64 bytes |
| `fields` | optional, at most 100 entries of `path`, `code`, `message` and, only on code `range`, `range`: `of` (`value`, `characters`, `bytes` or `items`) with optional `min` and `max`, integers within ±(2^53 - 1) and `min` at most `max` |
| `retry_after_ms` | optional, an integer from 0 to 2^53 - 1; `idempotency_in_flight` always carries it |
| `upstream` | optional: `service` in the same grammar, `status` from 100 to 599, `message` at most 512 bytes |
| `detail` | optional, the code's typed detail: a JSON object with at most 100 members per object and 100 items per array, nested at most 8 deep (the detail itself is 1), at most 4 KiB as RFC 8785 encodes it, and every string, member names included, one line of at most 512 bytes |

A member present as `null` breaks its rule, and an unknown member is ignored. `internal_error` carries the message `internal error` and nothing else. A fault before a row's handler was called (a store lookup that panicked, a wiring bug, a reader's panic) answers `internal_not_run` (500, `no_effect`) instead, so `internal_error` always means the request may have run. A code answered before the binder read a `Keyed` row's idempotency slot carries `pre_lookup` beside `no_effect` in the document's `x-error-codes`: it reports nothing about the key, so a resend under the same key may run. Until the binder reads the slot, a code without `pre_lookup` answers `internal_not_run`, and a row's own code is never `pre_lookup`. `upstream.message` is another service's text: no code or remediation depends on it.

`outcome_unknown` (502) answers a write whose effect is not known. On a `Keyed` row the binder answers it to a run whose outcome the store does not establish, to that run's waiters and to every later request on the key until the run's `Expires`, so the write never runs twice, unless the store then holds the record that run wrote, which replays; it is httpwire's own code, never kept from a handler. It may have run: `httpwiretest.Contract` fails a write row whose union holds it and that is not `Keyed`. A client resends with the same `Idempotency-Key`, or reads the result first.

## Request bodies

A row takes no request body, a JSON body or a bytes body of the media types its operation's `requestBody` lists. A bytes body is required: an empty one answers `bad_body` (400) before the handler runs. One sent as another media type, or with two `Content-Type` field lines, answers `unsupported_media_type` (415); one declaring a length over the row's cap answers `body_too_large` (413) before the handler runs, and one that passes the cap while the handler reads it `upload_over_cap` (413, which may have run). A body the binder decodes is sent with `Content-Type: application/json` (a charset, if given, is `utf-8`); anything else answers `unsupported_media_type` (415). It must be one JSON value of UTF-8 text naming no member twice ([RFC 8259](https://www.rfc-editor.org/rfc/rfc8259) sections 4 and 8: an unpaired surrogate escape is refused too) and holding no noncharacter, literal or escaped ([RFC 7493](https://www.rfc-editor.org/rfc/rfc7493) section 2.1), else `bad_body`. It is then checked against the document's schema, which states `additionalProperties: false` for each closed type, and a refusal there answers `invalid_body` (400). A path value outside its schema answers `invalid_path` (404).

## Pages

A List row's query takes `cursor` (at most 1,416 bytes) and `limit` (1 to 200, 50 when absent). Its answer is:

```json
{"items": [{"id": "j1"}, {"id": "j2"}], "offset": 2, "total": 5, "next_cursor": "...", "prev_cursor": "..."}
```

`offset` is the count of items before the page's first and `total` the count matching the query at this read, at most 999,999,999,999,999. `prev_cursor` is absent exactly when `offset` is 0, and `next_cursor` exactly when the page ends at `total`. A `prev_cursor` answers the `limit` items before the page in list order, or the first page when fewer precede it. Both halves refuse a page that breaks these rules. The server also refuses, as `internal_error`, a page holding more items than the request's `limit`, and a page with no items that names a `next_cursor`, which a client following cursors would read forever.

A cursor is a [go/sealed](https://github.com/cplieger/go/tree/main/sealed) value that expires in 24 hours: its payload is a direction byte and a position of at most 1,024 bytes, so a cursor is at most `sealed.ExpiringLen(1 + 1,024)`, 1,416 bytes, and a URI holding one stays under the 8,000 octets RFC 9110 section 4.1 asks every recipient to support. A longer value is refused before it is opened. Its purpose binds it to the row, the values of the row's path wildcards, the query parameters other than the page's and the request headers the row declares, each as the request sent it, and the owner `WithCursorOwner` names, so every session of one person opens it on the same list and nobody else does. Its purposes are named under `httpwire/`, so an app's own purposes on the same sealer, named under the app's module, never equal one. The sealer is `WithSealer`'s, such as a key file's `Sealer`, so cursors outlive a restart; without it, `New` uses `sealed.NewEphemeral`, and cursors stop opening at a restart. A cursor that does not open answers `cursor_invalid`, and the client reads the list again from its first page. A key `Rotate` leaves open cursors opening, since the previous key still opens what it sealed; after `Retire` they answer `cursor_invalid`. A sealer that holds no key, such as a closed key file's, answers `internal_error`.

`Seal` and `Open` use the same sealer for a handle bound to one purpose and one credential, which opens until the ttl `Seal` was given.

## Tags

A tag is `<16 lowercase hex>.<decimal>`, the decimal with no sign or leading zero and at most 2^64 - 1: the value inside `If-Match`'s quotes and a read answer's `tag` field. Its hex half is the token of what the revision lives in: `OpenToken` of a store file's epoch, read inside the transaction that reads or checks the revision, or the first 8 bytes of a shared file's SHA-256. A revision that an older file puts back never matches a tag read before.

## Open checks

An open check reads one item again at each source it came from, and answers `Checked[T]`, generic over the item:

```json
{"sources": [{"source": "upstream_a", "answer": "updated", "row": {}, "stored": true, "position": "store=1234;epoch=\"9f2c4e1a7b3d5f60819a2b3c4d5e6f70\""}]}
```

Each entry names its `source` once, and its `answer` decides which other members it carries:

| `answer` | Meaning | Members |
| --- | --- | --- |
| `same` | found, and the stored item already matches it | `stored: false`, and no `row`, `not_stored`, `code`, `upstream` or `detail` |
| `updated` | found, and the item changed | `row` (as stored when `stored`, else as the source answered it), and exactly one of `stored: true` and `not_stored` |
| `gone` | the source no longer has the item | exactly one of `stored: true` and `not_stored`, and no `row` |
| `error` | the read failed | `code` in the envelope's code grammar, `upstream` when the source answered (held to the envelope's `upstream` rules), any `detail` (held to the envelope's `detail` rules), `stored: false`, and no `row` or `not_stored` |

`not_stored` is `superseded` when the stored item moved while the check read, and `store_unwritable` when the store refused the write. Only `error` carries `code`, `upstream` or `detail`. A stored answer, and only a stored one, carries `position`: the change feed's `Feed-Position` value right after the write, in printable ASCII of at most 4,096 bytes, so a tab marks seen no further than the write it read, a `gone` answer included. The server never writes an answer that breaks these rules (it answers `internal_error` instead), and the TypeScript `checkChecked` refuses one.

## The document

`ParseSchema` reads the OpenAPI 3.1 document wiregen writes, and refuses any schema keyword outside this set:

- `type`, `properties`, `required`, `additionalProperties`, `propertyNames`, `items`, `enum`, `const`
- `minimum`, `maximum`, `minLength`, `maxLength`, `x-max-bytes`, `pattern`, `minItems`, `maxItems`
- `$ref`, `anyOf`, `oneOf`, `discriminator`
- the annotations `description`, `format`, `contentEncoding` and `default`

A `Keyed` operation carries `x-idempotency`, the policy the binder enforces (`PolicyOf` answers it for a row): `window_s` (the row's window in whole seconds, rounded down), `scope: "credential,operation"`, `concurrent: "join"`, `kept: "success_and_refusals"`, and `result` when the row sets it. `New` refuses a document whose policy differs from the row's. It is part of the wire version's normal form, so a changed window is a new wire version. A query parameter that repeats is `type: array` with `items`, `maxItems`, `style: form` and `explode: true`; a client sends one `name=value` per element.

A `pattern` must be one of the six `Pattern*` constants, which both halves match with one verdict. It also refuses an unresolved `$ref`, a `$ref` cycle with no object between, and an OpenAPI member wiregen never writes. It refuses a document missing a member OpenAPI 3.1 requires of what it reads: `info` with its `title` and `version`, a response's `description`, a request body's `content`, and `required: true` on a path parameter. It checks for `$ref` cycles before it reads any union's members. It refuses a server with no `url`, an `openapi` that is not a 3.1 version, an `additionalProperties` of `null`, and a discriminator whose mapped case does not require its tag fixed to the mapped value, since a body could then match two cases. A number is judged on its exact decimal value: zero is zero at any exponent, and a mantissa's trailing zeros fold into its exponent before the exponent is bounded. An object with no `additionalProperties` admits any other member, as JSON Schema reads it, so a closed type's schema states `additionalProperties: false`, which admits no other member; `true` admits any other member, and a schema holds each other member's value to it (JSON Schema 2020-12 section 10.3.2.3). Numbers are read exactly, an integer as `int64` or `uint64`.

Each error status's response may carry its own envelope schema: one whose `code` is an inline `enum` of the codes legal at that status, or a `oneOf` with `discriminator.propertyName: "code"` over per-code variants, each variant's `code` a `const` and its `detail` that code's detail schema. `CheckBody(operation, status, body)` then refuses a code the status does not list and a detail off its code's schema. The document has no `allOf`.
