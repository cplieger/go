# The wire

This page describes what an httpwire API sends and accepts, for anyone writing a client or reading its answers by hand.

## Headers

| Header | Direction | Rule |
| --- | --- | --- |
| `Wire-Version` | answer, and a write's request | Every answer carries it, whatever a handler set. A write that names another one answers `wire_mismatch` (409), and so does a `Keyed` write naming none; any other request naming none passes. The binder answers `wire_mismatch` before any handler, so a client reads it as a refusal with `NoEffect` and `PreLookup` whatever the document says; any other answer to a write under another version is unknown to it |
| `Account-Expect` | request | One sf-string naming the account the request was built for, `""` signed out. A malformed one, two field lines, one naming another account than the principal's, `""` from a principal that is not signed out (an API key included), any value from a principal with no account hint, or none on a session's write or on any write to a row that signs a principal in or out, answers `account_mismatch` (409); any other request naming none passes |
| `Account-Hint` | answer | An sf-string naming a protected row's session account, `""` for a key, on every answer written once the principal is resolved, a replay, the guard's refusal and `account_mismatch` included, whatever a handler set. A sign-in or sign-out answer names the account it leaves signed in. A `Public` row reads no account, so its other answers carry none, and the client keeps the hint it last read; so does an answer written before the principal is resolved (the client floor, routing, the cross-origin check) and `accounts_unavailable` |
| `X-Request-Id` | both | The context's id, else a valid inbound one, else a fresh one; a `Keyed` row's request always gets a fresh one, never the inbound one. Every answer carries this request's id, whatever a handler set, and a refusal's `request_id` is the same id, except that a replayed answer keeps the first request's |
| `Idempotency-Key` | request | One quoted string of 22 to 255 base64url characters (a UUID passes) on a `Keyed` row, refused on any other |
| `If-Match` | request | One quoted tag on an `IfMatch` row: missing is `if_match_required` (428), malformed `if_match_invalid`, another tag `stale_version` (412) |
| `Feed-Position` | answer | Every 2xx of a row with `Changes`, from the change feed |
| `Cache-Control` | answer | `no-store` on every answer, refusals, replays and bodiless answers included, whatever a handler set |
| `Retry-After` | answer | Whole seconds, rounded up, on a refusal that carries a wait; the envelope's `retry_after_ms` gives the exact wait. A code whose catalog entry has a delay always carries that one: 5 seconds for `store_unavailable`, `accounts_unavailable` and `sealing_key_unavailable`, 60 for `idempotency_store_full` |

A row may also take request headers of its own, each an `in: header` parameter of its operation. A header name matches in any case. Each takes one value, and a required one missing, one sent twice, or a value outside its schema answers `bad_header` (400) with no `fields`, since a header name is never a field path. No row takes `Wire-Version`, `Account-Expect`, `X-Request-Id`, `Idempotency-Key`, `If-Match`, `If-None-Match`, a credential, body framing or connection header, or the client version header as its own.

A `Raw` row answers over HTTP/1.1 or HTTP/2 only: an HTTP/1.0 request to one answers `http11_required` (426, `no_effect` and `pre_lookup`) with `Upgrade: HTTP/1.1` and `Connection: Upgrade, close`, since HTTP/1.0 reads a closed connection as the answer's end and a cut download would read as whole. Every other row serves HTTP/1.0.

The wire version is the first 16 lowercase hex characters of the SHA-256 of the committed document's bytes. Any edit to them moves it, a description's or the layout's included, so a docs-only release makes an open client reload once.

## The error envelope

Every refusal is one JSON object of at most 65,536 bytes (`MaxEnvelopeBytes` in Go, `MAX_ENVELOPE_BYTES` in TypeScript), decoded from its bytes by the same rules in Go (`DecodeEnvelope`) and TypeScript (`decodeEnvelope`): UTF-8 text with no byte order mark, nested at most 10,000 deep, naming no member twice in any object ([RFC 7493](https://www.rfc-editor.org/rfc/rfc7493) section 2.3), and each integer member written as that integer, so `1.00000000000000001` is no `retry_after_ms`. A reader reads an error body to that budget at most and treats a longer one as a failed read; the binder cuts a refusal's `fields` to fit it. The budget is apart from any download limit.

| Member | Rule |
| --- | --- |
| `code` | required, one or more lowercase ASCII letters, digits and `_` |
| `message` | required, at most 4 KiB |
| `remediation` | required, at most 4 KiB |
| `request_id` | required: this request's id, except that a replayed answer keeps the first request's |
| `reason` | optional, the same grammar as `code`, at most 64 bytes |
| `fields` | optional, at most 100 entries of `path`, `code`, `message` and, only on code `range`, `range`: `of` (`value`, `characters`, `bytes` or `items`) with optional `min` and `max`, integers within ±(2^53 - 1) and `min` at most `max`. The writer writes a `path` in errcode's grammar (dotted members, each an ASCII letter then letters, digits and `_` in the case the row declares, each with optional `[...]` elements of 1 to 128 bytes), a `code` that is one of errcode's eight field codes or a code of the row's union, and the `message` itself: one fixed sentence per field code, or the row code's remediation |
| `retry_after_ms` | optional, an integer from 0 to 2^53 - 1; `idempotency_in_flight` always carries it |
| `upstream` | optional: `service` in the same grammar, `status` from 100 to 599, `message` at most 512 bytes |
| `detail` | optional, the code's typed detail: a JSON object with at most 100 members per object and 100 items per array, nested at most 8 deep (the detail itself is 1), at most 4 KiB as RFC 8785 encodes it, and every string, member names included, one line of at most 512 bytes |

A member present as `null` breaks its rule, and an unknown member is ignored. `internal_error` carries the message `internal error` and nothing else. A fault before a row's handler was called (a store lookup that panicked, a wiring bug, a reader's panic) answers `internal_not_run` (500, `no_effect`) instead, so `internal_error` always means the request may have run. A code answered before the binder read a `Keyed` row's idempotency slot carries `pre_lookup` beside `no_effect` in the document's `x-error-codes`: it reports nothing about the key, so a resend under the same key may run. Until the binder reads the slot, a code without `pre_lookup` answers `internal_not_run`, and a row's own code is never `pre_lookup`. `upstream.message` is another service's text: no code or remediation depends on it.

`outcome_unknown` (502) answers a write whose effect is not known: it may have run, so the person reads its result before sending it again. A row's union holds it exactly when the row can answer it. On a `Keyed` row the binder answers it to a run whose outcome the store does not establish, to that run's waiters and to every later request on the key until the run's `Expires`, so the write never runs twice, unless the store then holds the record that run wrote, which replays; it is httpwire's own code, never kept from a handler. Whether a `Keyed` client resends under the same `Idempotency-Key` is the client's choice. Any other write answers it through an `Owners` mapping that sends a store's unknown-commit error to it. A row that records an outside write's state answers a success naming that state, never `outcome_unknown`.

`action_unresolved` (409, `no_effect`) is a handler's refusal of a press while an earlier act on the same object has no settled outcome (app API layer guide 4.7); httpwire never answers it on its own. Its detail, `ActionUnresolved` in Go, carries `action_id`, the row that holds that act's state, and `since`, the time of the press it waits on. The code has no fixed delay: an answer carries `retry_after_ms` and `Retry-After` when the handler sets `Error.RetryAfter` to the time left in the act's bound. An app's catalog set may give it other words but not another detail type. A `Keyed` row's handler that answers it keeps it, so a resend under the key replays it.

## Request bodies

A row takes no request body, a JSON body or a bytes body of the media types its operation's `requestBody` lists. A bytes body is required: an empty one answers `bad_body` (400) before the handler runs. One sent as another media type, or with two `Content-Type` field lines, answers `unsupported_media_type` (415); one declaring a length over the row's cap answers `body_too_large` (413) before the handler runs, and one that passes the cap while the handler reads it `upload_over_cap` (413, which may have run). A body the binder decodes is sent with `Content-Type: application/json` (a charset, if given, is `utf-8`); anything else answers `unsupported_media_type` (415). It must be one JSON value of UTF-8 text naming no member twice ([RFC 8259](https://www.rfc-editor.org/rfc/rfc8259) sections 4 and 8: an unpaired surrogate escape is refused too) and holding no noncharacter, literal or escaped ([RFC 7493](https://www.rfc-editor.org/rfc/rfc7493) section 2.1), else `bad_body`. It is then decoded into the row's Go type, which admits no member the type does not declare, and a refusal there answers `invalid_body` (400). A path value outside its type answers `invalid_path` (404).

## Pages

A List row's query takes `cursor` (at most 1,416 bytes) and `limit` (1 to 200, 50 when absent). Its answer is:

```json
{"items": [{"id": "j1"}, {"id": "j2"}], "offset": 2, "total": 5, "next_cursor": "...", "prev_cursor": "..."}
```

`offset` is the count of items before the page's first and `total` the count matching the query at this read, at most 999,999,999,999,999. `prev_cursor` is absent exactly when `offset` is 0, and `next_cursor` exactly when the page ends at `total`. A `prev_cursor` answers the `limit` items before the page in list order, or the first page when fewer precede it. The server refuses, as `internal_error`, a page that breaks these rules, a page holding more items than the request's `limit`, and a page with no items that names a `next_cursor`, which a client following cursors would read forever.

A cursor is a [go/sealed](https://github.com/cplieger/go/tree/main/sealed) value that expires in 24 hours: its payload is a direction byte and a position of at most 1,024 bytes, so a cursor is at most `sealed.ExpiringLen(1 + 1,024)`, 1,416 bytes, and a URI holding one stays under the 8,000 octets RFC 9110 section 4.1 asks every recipient to support. A longer value is refused before it is opened. Its purpose binds it to the row, the values of the row's path wildcards, the query parameters other than the page's and the request headers the row declares, each as the request sent it, and the owner `WithCursorOwner` names, so every session of one person opens it on the same list and nobody else does. Its purposes are named under `httpwire/`, so an app's own purposes on the same sealer, named under the app's module, never equal one. The sealer is `WithSealer`'s, such as a key file's `Sealer`, so cursors outlive a restart; without it, `New` uses `sealed.NewEphemeral`, and cursors stop opening at a restart. A cursor that does not open answers `cursor_invalid`, and the client reads the list again from its first page. A key `Rotate` leaves open cursors opening, since the previous key still opens what it sealed; after `Retire` they answer `cursor_invalid`. A sealer that holds no key, such as the `Sealer` of a key file not yet created or already closed, answers every list read `sealing_key_unavailable` (503) before its handler runs, with a 5 s `Retry-After`; the code is `NoEffect` and `PreLookup`, and every `List` row's union holds it. No other row holds it: a key lost after the check is a handler failure, `internal_error`.

`Seal` and `Open` use the same sealer for a handle bound to one purpose and one credential, which opens until the ttl `Seal` was given.

## Tags

A tag is the store's own text, opaque to httpwire: any run of visible ASCII other than `"` (an RFC 9110 section 8.8.3 strong entity-tag's characters, obs-text left out), sent inside `If-Match`'s quotes and answered in a read's `tag` field. httpwire hands an `IfMatch` row's handler the text inside the quotes, and the handler answers `stale_version` unless it equals the store's current tag byte for byte. A tag that an older file puts back after a restore must not match one read before, so the store keeps its revisions increasing across a restore, or puts its own epoch in the tag.

## The document

wiregen writes the OpenAPI 3.1 document from the table and its Go types, and `New` serves its bytes and hashes them into the wire version without reading them. Its schema keywords are:

- `type`, `properties`, `required`, `additionalProperties`, `propertyNames`, `items`, `enum`, `const`
- `minimum`, `maximum`, `maxLength`, `x-min-bytes`, `x-max-bytes`, `pattern`, `minItems`, `maxItems`
- `$ref`, `anyOf`, `oneOf`, `discriminator`
- the annotations `description`, `format`, `contentEncoding` and `default`

Each comes from a Go method or kind: `minimum` and `maximum` from `Range` or the integer kind, `x-min-bytes`, `x-max-bytes` and `maxLength` from `Bytes`, `minItems` and `maxItems` from `Count`, `enum` from `Values`, and `oneOf` with its `discriminator` from `Cases`. A `pattern` is one of the six `Pattern*` constants, which both halves match with one verdict.

A success declared with no body, a 204 or a JSON operation's 202 for work not done when it answers (RFC 9110 section 15.3.3), has no `content` in the document and is sent with no `Content-Type`.

A `Keyed` operation carries `x-idempotency`, the policy the binder enforces (`PolicyOf` answers it for a row): `window_s`, the row's window in whole seconds, rounded down. It is in the document's bytes, so a changed window is a new wire version. A query parameter that repeats is `type: array` with `items`, `minItems`, `maxItems`, `style: form` and `explode: true`; a client sends one `name=value` per element.
