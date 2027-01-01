# Fixture 1.0

Version\: `1.0`

Client version header\: `Client-Version`

- [Shared concepts](#shared-concepts)
  - [The error envelope](#the-error-envelope)
  - [The wire version](#the-wire-version)
  - [Request ids](#request-ids)
  - [Accounts](#accounts)
  - [Request bodies](#request-bodies)
  - [Idempotency keys](#idempotency-keys)
  - [Sending a write again](#sending-a-write-again)
  - [Conditional reads](#conditional-reads)
  - [Streams and live lists](#streams-and-live-lists)
  - [Caching, waits and HTTP versions](#caching-waits-and-http-versions)
  - [How the TypeScript client reads an answer](#how-the-typescript-client-reads-an-answer)
- [Area `auth`](#area-auth)
  - [`GET /api/auth/sso` auth.sso](#get-apiauthsso-authsso) - Sign in elsewhere
- [Area `covers`](#area-covers)
  - [`GET /api/covers/{id}` covers.get](#get-apicoversid-coversget) - Read a cover
- [Area `document`](#area-document)
  - [`GET /.well-known/api-catalog` document.api\_catalog](#get-well-knownapi-catalog-documentapi_catalog) - Read the API catalog
- [Area `events`](#area-events)
  - [`GET /api/events` events.stream](#get-apievents-eventsstream) - Events
- [Area `files`](#area-files)
  - [`GET /api/files/{name}` files.get](#get-apifilesname-filesget) - Read a file
- [Area `jobs`](#area-jobs)
  - [`POST /api/jobs` jobs.start](#post-apijobs-jobsstart) - Start a job
- [Area `lists`](#area-lists)
  - [`GET /api/lists/live` lists.live](#get-apilistslive-listslive) - Hear when a list changes
  - [`GET /api/lists/now` lists.now](#get-apilistsnow-listsnow) - Ask at which version lists are
- [Area `notes`](#area-notes)
  - [`GET /api/notes/{id}` notes.get](#get-apinotesid-notesget) - Read a note
- [Area `users`](#area-users)
  - [`POST /api/users/register` users.register](#post-apiusersregister-usersregister) - Register
- [Errors](#errors)
- [Shapes](#shapes)
  - [Shape `ArrFailure`](#shape-arrfailure)
  - [Shape `Envelope`](#shape-envelope)
  - [Shape `Envelope.arr_failure`](#shape-envelopearr_failure)
  - [Shape `Envelope.outcome_unknown`](#shape-envelopeoutcome_unknown)
  - [Shape `EnvelopeField`](#shape-envelopefield)
  - [Shape `EnvelopeRange`](#shape-enveloperange)
  - [Shape `Job`](#shape-job)
  - [Shape `JobStart`](#shape-jobstart)
  - [Shape `ListsWord`](#shape-listsword)
  - [Shape `Note`](#shape-note)
  - [Shape `NoteChanged`](#shape-notechanged)
  - [Shape `RangeUnit`](#shape-rangeunit)
  - [Shape `Registration`](#shape-registration)
  - [Shape `Upstream`](#shape-upstream)
  - [Shape `User`](#shape-user)

## Shared concepts

### The error envelope

An error is answered by one JSON object. A script needs three of its members\:

- `code` says what is wrong. Go by it, and never by the words of `message`, which can change.
- `remediation` says what to do.
- `retry_after_ms`, where it is there, says how many milliseconds to wait before you try again.

A write can have run although its answer is an error, such as `outcome_unknown` or `internal_error`. Only a code with `no_effect`, which the table of all codes lists under "No effect", says that this request did nothing. After any other code, read what is there now before you write again, or send the write again in the way that "Sending a write again" describes.

The rest of this part is for whoever writes a client.

Every refusal is one JSON object of at most 65,536 bytes (`MaxEnvelopeBytes` in Go, `MAX_ENVELOPE_BYTES` in TypeScript), decoded from its bytes by the same rules in Go (`DecodeEnvelope`) and TypeScript (`decodeEnvelope`)\: UTF-8 text with no byte order mark, nested at most 10,000 deep, naming no member twice in any object ([RFC 7493](https://www.rfc-editor.org/rfc/rfc7493) section 2.3), and each integer member a number whose exact value is a whole number, so `1.5e3` is 1500 and `1.00000000000000001` is no `retry_after_ms`. A reader reads an error body to that budget at most and treats a longer one as a failed read; the binder cuts a refusal's `fields` to fit it. The budget is apart from any download limit.

Its members are\:

- `code`\: required, one or more lowercase ASCII letters, digits and `_`.
- `message`\: required, at most 4 KiB.
- `remediation`\: required, at most 4 KiB.
- `request_id`\: required, this request's id, except that a replayed answer keeps the first request's.
- `reason`\: optional, the same grammar as `code`, at most 64 bytes.
- `fields`\: optional, at most 100 entries of `path`, `code`, `message` and, only on code `range`, `range`\: `of` (`value`, `characters`, `bytes` or `items`) with optional `min` and `max`, integers within ±(2^53 - 1) and `min` at most `max`. The writer writes a `path` in errcode's grammar (dotted members, each an ASCII letter then letters, digits and `_` in the case the row declares, each with optional `[...]` elements of 1 to 128 bytes), a `code` that is one of errcode's eight field codes or a code of the row's union, and the `message` itself\: one fixed sentence per field code, or the row code's remediation.
- `retry_after_ms`\: optional, an integer from 0 to 2^53 - 1.
- `upstream`\: optional, the other service behind a failure\: `service`, required, in the same grammar, and `status`, optional, from 100 to 599.
- `detail`\: optional, the code's typed detail\: a JSON object with at most 100 members per object and 100 items per array, nested at most 8 deep (the detail itself is 1), at most 4 KiB as RFC 8785 encodes it, and every string, member names included, one line of at most 512 bytes.

A known member present as `null` breaks its rule, and an unknown member is ignored, `null` or not. `internal_error` carries the message `internal error` and no optional member. The binder answers `internal_not_run` (500, `no_effect`) for a failure it knows had no effect, such as a reader's or a store lookup's panic before the handler ran, or an admission its row cannot take, so `internal_error` always means the request may have run. On a `Keyed` row, a panic while the request is read into the row's types is settled with the run, and answers `outcome_unknown` unless settlement finds a record of the run's credential and request ([Idempotency](https://github.com/cplieger/go/blob/dev/httpwire/docs/binder.md#idempotency)). [Answers and errors](https://github.com/cplieger/go/blob/dev/httpwire/docs/binder.md#answers-and-errors), in the server's guide, says when the server answers one code in place of another. No member carries another service's text\: a handler words a reason itself, in `message`, a `reason` or a typed `detail`, from facts it checked.

A refusal sent as written before the binder reads a `Keyed` row's idempotency slot carries `pre_lookup` in the document's `x-error-codes`\: it reports nothing about the key, so a resend under the same key may run. Whether the request had an effect is `no_effect`'s alone, which a `pre_lookup` code may lack, such as a guard's throttle that still counts the request. A `Keyed` row's own code is never `pre_lookup`.

`outcome_unknown` (502) answers a write whose effect is not known\: it may have run. A client sends an operation whose `x-resend` is `key` or `tag` again by itself, as "Sending a write again" says; of any other, and when that time is over, the person reads the result before sending it again. A row's union holds it exactly when the row can answer it. On a `Keyed` row the binder answers it to a run whose outcome the store does not establish, and a resend under the key replays the record that run committed or runs once more; it is httpwire's own code, never kept from a handler. Any other write answers it through an `Owners` mapping that sends a store's unknown-commit error to it. A row that records an outside write's state answers a success naming that state, and `outcome_unknown` only when nobody knows whether that record was saved.

`action_unresolved` (409, `no_effect`) is a handler's refusal of a press while an earlier act on the same object has no settled outcome (app API layer guide 4.7); httpwire never answers it on its own. Its detail, `ActionUnresolved` in Go, carries `action_id`, the row that holds that act's state, and `since`, the time of the press it waits on. The code has no fixed delay\: an answer carries `retry_after_ms` and `Retry-After` when the handler sets `Error.RetryAfter` to the time left in the act's bound. An app's catalog set may give it other words but not another detail type. A `Keyed` row keeps it only without `retry_after_ms`, and a resend under the key then replays it. With a wait, the same key runs again.

### The wire version

Every answer carries `Wire-Version`, the API's version as two numbers such as `3.4`, whatever a handler set. The first number grows when a client built for the version before can no longer rely on the API, and the second when something is added. So a client built for 3.4 works with 3.4 and every later 3 version, and neither with 3.3 nor with 4.0. A corrected text raises neither number. The row `document.version`, where the API serves it, answers the same number as JSON without a sign-in.

A write may name in `Wire-Version` the version its client was built for, and a `Keyed` write must. A version this API does not serve answers `wire_mismatch` (409), and so do a `Keyed` write naming none, a value that is no version, and two values that differ. Any other write naming none passes, whatever version the API has. The binder answers `wire_mismatch` before any handler, so it says that this request did nothing, and a client reads it with `no_effect` and `pre_lookup` whatever the document says. Any other answer to a write whose client this API does not serve is unknown to that client.

A `Keyed` write sent again gets its kept answer after an update of the server too, also from a version that no longer serves its client, and that answer carries the `Wire-Version` the request names. The version is part of what makes two requests the same, so a client built for 3.5 or 4.0 never gets an answer kept for one built for 3.4, which it may not be able to read. A `Keyed` write for a version this API does not serve is refused only once its key's lookup found no kept answer, so what the lookup itself refuses comes first. The refusal says nothing about an earlier request with the same key.

### Request ids

`X-Request-Id` goes both ways. An API answers with its context's id when that is valid, else the request's first `X-Request-Id` when that is valid, else a fresh one; a `Keyed` row's request always gets a fresh one, never the inbound one. A refusal written in front of the APIs, as `ListenerResponder` writes one, or by `Catalog.WriteError` outside an API reads no inbound header\: its id is the context's when valid, else the valid id the response already holds when it holds only one, else a fresh one. Every answer's `X-Request-Id` is this request's id, whatever a handler set, and a refusal's `request_id` is the same id, except that a replayed answer's body keeps the first request's.

### Accounts

`Account-Expect` is a request header\: one sf-string naming the account the request was built for, `""` signed out. A `Public` row ignores it. On any other row, a malformed one, two field lines, one naming another account than the principal's, `""` from a principal that is not signed out (an API key included), any value from a principal with no account hint, or none on a session's write, on a session's check of a WebSocket or on any write to a row that signs a principal in or out, answers `account_mismatch` (409); any other request naming none passes. A page can give a WebSocket no header, so a session names the account in its address, as `account_expect` with the account hint alone and no quotes; none, another one or two of them answer `account_mismatch` too. A row with `x-admitted-by` is checked by the adapter that member names. It holds a request that carries a session or an API key to the same rules, on a `Public` row too where it acts on that session, such as a sign-out. It asks for no account where nobody is known yet, such as at a sign-in.

`Account-Hint` is an answer header\: an sf-string naming a protected row's session account, `""` for a key or an anonymous principal, on every answer written once the principal is resolved, a replay, the guard's refusal and `account_mismatch` included, whatever a handler set. A sign-in or sign-out answer names the account it leaves signed in. An answer of a row with `x-admitted-by` carries it once the adapter has found the session or the key. A `Public` row reads no account, so its other answers carry none, and the client keeps the hint it last read; so does an answer written before the principal is resolved (the client floor, routing, the cross-origin check) and an `accounts_unavailable` the guard answers at admission.

### Request bodies

A row takes no request body, a JSON body or a bytes body of the media types its operation's `requestBody` lists. A bytes body is required\: an empty one answers `bad_body` (400) before the handler runs. One sent as another media type, or with two `Content-Type` field lines, answers `unsupported_media_type` (415); one declaring a length over the row's cap answers `body_too_large` (413) before the handler runs, and one that passes the cap while the handler reads it `upload_over_cap` (413, which may have run).

A JSON body is sent with `Content-Type: application/json` (a charset, if given, is `utf-8`); anything else answers `unsupported_media_type` (415). It must be one JSON value of UTF-8 text naming no member twice ([RFC 8259](https://www.rfc-editor.org/rfc/rfc8259) sections 4 and 8\: an unpaired surrogate escape is refused too), else `bad_body`; a Unicode noncharacter, literal or escaped, is admitted as sent. It is then decoded into the row's type, which admits no member the type does not declare, and a refusal there answers `invalid_body` (400). No answer repeats a name the sender made up\: an unknown member answers `unknown` at the object that holds it, and the `message` lists up to 20 of the names one such object takes, the body itself before any object in it, and an entry of a map under a key the server did not understand is named by its place in the body, `labels[#3]` for the third. A path value outside its type answers `invalid_path` (404). A query that breaks its row's types answers `bad_query` (400). An unknown parameter is not repeated either\: the `message` lists the ones the row takes. Its `fields` hold at most 100 entries, one for each refused parameter or item whose path the envelope can carry, and fewer when the envelope's byte bound needs it. On a row that declares a query, a query string that does not parse answers `bad_query` with no `fields`.

### Idempotency keys

A `Keyed` row requires one `Idempotency-Key` field line holding one quoted string of 22 to 255 base64url characters ([RFC 4648](https://www.rfc-editor.org/rfc/rfc4648) section 5; a UUID passes), with any spaces or tabs around it. The server checks the key's spelling and length alone. It checks the key after the path's empty and dot-segment values, the media type, the body's size and JSON form and `If-Match`, so a request one of those refuses gets that refusal first, or `wire_mismatch` when this API does not serve the version it names, and before any lookup. The path, query, headers and body are read into the row's types only once the lookup lets the request run. A missing key answers `idempotency_key_required`. A key outside that grammar, or more than one `Idempotency-Key` field line, answers `idempotency_key_invalid`. Any other row refuses the header with `idempotency_key_unsupported`, but for a row with `x-admitted-by`, which gives a resend no protection and may ignore the header. A key is held per row and key, and its record carries a digest of the admitting principal's kind and credential, which every lookup compares, so one principal never replays another's answer.

A resend with the same key is looked up as any request is. Under another credential than the record's it gets `idempotency_credential_changed`. Under the same credential, the same request gets the kept answer with the `Wire-Version` it names and its own `X-Request-Id`, and another request gets `idempotency_key_reused`. Two requests are the same when their path values, `Wire-Version`, declared headers as sent, the headers the guard reads for the row, `If-Match` tag and JSON body's bytes are, and, on a row that declares a query, their query parameters as parsed. A body spelled another way (member order, whitespace, `1` or `1.0e0`) or an optional member sent as its zero value makes another request, so a resend sends the bytes it sent first. The parsed query ignores the order of its names and how a value is percent-escaped, keeps the order of one name's values, and sorts a list the row declares as a set with its repeats dropped. A query that does not parse compares as its raw bytes. A row that declares no query ignores the query. A refusal of the first run is its answer too, so after it a new try takes a new key. Only a refusal with `no_effect` that says in `retry_after_ms` when to come back is not kept\: the same key runs again.

A request that reaches the key's claim while another on its row and key is looked up or run gets `idempotency_in_flight` (409) at once and runs nothing. Its `retry_after_ms` is always present\: the time left of the first request's run budget, at least 1 ms. A request past either cap on keyed requests in flight, 1,000 per credential and 10,000 overall, answers `idempotency_store_full` before the claim, a resend included.

A run's budget is the server's `WriteTimeout`, else 2 minutes. A kept answer replays until the key's lookup time, rounded up to a whole millisecond, plus the run's budget and the row's window, cut to whole milliseconds; the operation's `x-idempotency` gives the window as `window_s` in whole seconds, rounded down. A run whose outcome the server cannot establish answers `outcome_unknown`, as the error envelope describes. A resend under the key is then looked up as any request is\: a live record answers by the rules above, and an empty slot runs the request once more, unless this API no longer serves the version it names (`wire_mismatch`).

### Sending a write again

A connection can break after the server ran a write and before its answer arrives, so the client does not know whether the write happened. `x-resend` on each operation that writes says in `by` how a client sends the write again on its own\:

- `key`\: the operation takes an `Idempotency-Key`. The client sends the request again with the same key until half of the window in `x-idempotency` has passed.
- `tag`\: the operation is a `PUT` or a `DELETE` under `If-Match` that takes JSON or no body and asks for a sign-in or a key. The client sends the request again with the same tag for up to 2 minutes.
- `never`\: the client does not send the write again on its own.

The time counts from the first sending. Every sending is the same request\: the same path, query, `Wire-Version` and headers of the operation, the same bytes of the body, and the same key or tag. It comes from the same sign-in or API key, whose cookie or secret may have been renewed in between. The client waits 1 second before the second sending and doubles the wait each time. Where an answer gives a longer `retry_after_ms`, it waits that long. It looks at the time right before each sending, and a wait that would last longer than the time that is left ends the write. A computer that slept can have two clocks that disagree, so the client goes by the one that says more time has passed.

The server runs such a write at most once. A repeat gets a success as the first sending did\: under a key the kept answer, under a tag one with the tag that the thing has now. A `DELETE` that is sent again under its tag gets the code in `gone`. The server knows a repeat under a tag only while no later write changed the thing\: after one, it answers `stale_version`.

What came back says what the client does next with a write of `key` or `tag`\:

- No answer within the client's own limit, such as 30 seconds, an answer that breaks off, a 502, 503 or 504 that is no error envelope, or `outcome_unknown`\: it sends the write again.
- `idempotency_in_flight`, `store_unavailable`, or a 429 or 503 whose code has both `no_effect` and `pre_lookup`\: it sends the write again. These are about the server at this moment. A refusal of the app's own, such as a full queue, is an answer and ends the write.
- A success that the operation declares\: the write is done.
- The code that `x-resend` names in `gone`, on a `DELETE` that was sent before\: the thing is not there, so the write is done. On the first sending it is a refusal as any other.
- Any other refusal ends the write, and the client shows what it names. `action_unresolved` is one\: it names an act that is still going on.
- Anything else ends the write too, such as a redirect or a web page that a proxy sent. The client follows no redirect.

A write that ended without a success, or whose time is over, did nothing only if every sending got a refusal with `no_effect` other than `idempotency_in_flight`. The client then shows the last one. In every other case the write may have run\: the client says so, and reads what is there now. The same holds for a write of `never` after its one sending.

### Conditional reads

A `Conditional` row is a GET whose 200 carries an `ETag`, a required header of its 200 in the document. A request whose `If-None-Match` matches the current entity-tag is answered `304 Not Modified` with no body ([RFC 9110](https://www.rfc-editor.org/rfc/rfc9110) sections 13.1.2 and 15.4.5). The match is the weak comparison over every field line, and `*` matches only as the whole field. A 304 carries the `ETag`, `Cache-Control`, `Vary` and `Expires` its 200 would carry.

### Streams and live lists

A `Stream` row answers `text/event-stream`, the [server-sent events](https://html.spec.whatwg.org/multipage/server-sent-events.html) format. Its operation's 200 lists each event it sends under `x-events`, with the event's name and the schema of its `data`, one JSON value. httpwire does not write or check an event\: the server's publisher keeps each event's `data` within its schema's bounds and writes its sets sorted by wire text, repeats dropped.

A page learns that a list changed by the list's version. Every 2xx, 404 and 410 of a read that names lists (`x-changes`) carries `List-Version`, an [RFC 9651](https://www.rfc-editor.org/rfc/rfc9651) dictionary with the version of each, such as `tasks="7KQ2M9XW4RTB.41"`, taken before the rows were read. `lists.live` says at which version each list the client asks for is\: when the stream opens, after each change, and at least every 15 seconds. `lists.now` answers the same once. A client compares the two versions, and reads the list again when they differ. The part of a version before the first dot names the run of the server. When a read has another one than the last word of the stream, that stream leads to a server that is gone, and the client opens a new one. A version says nothing else, and the higher of two is not the newer one. A list missing from what they say may not be read by the caller.

### Caching, waits and HTTP versions

Every answer carries `Cache-Control: no-store`, refusals, replays and bodiless answers included, whatever a handler set; a stream its producer writes carries `Cache-Control: no-store, no-transform`, so no compliant proxy transforms its events; one may still buffer them.

A refusal that carries a wait carries `Retry-After` in whole seconds, rounded up; the envelope's `retry_after_ms` gives the wait in milliseconds, rounded up. Every 429 has one. A `Retry-After` set in front of the server's writer, such as by a listener-wide rate limiter, can come with no `retry_after_ms`. The server's guide, [Answers and errors](https://github.com/cplieger/go/blob/dev/httpwire/docs/binder.md#answers-and-errors), says when a refusal carries a wait.

A row may also take request headers of its own, each an `in: header` parameter of its operation. A header name matches in any case. Each takes one value, and a required one missing, one sent twice, or a value outside its schema answers `bad_header` (400) with no `fields`, since a header name is never a field path. A header the server's sign-in check reads is an `in: header` parameter too, and that check refuses it with a code of its own in the operation's `x-error-codes`. Where only some callers send it, `x-principal-kinds` names them\: a sign-in session, an API key, or both. No row takes `Wire-Version`, `Wire-Passive`, `Account-Expect`, `X-Request-Id`, `Idempotency-Key`, `If-Match`, `If-None-Match`, a credential, body framing or connection header, or `Client-Version` as its own.

A client sends `Wire-Passive: ?1` on a read it starts on its own, such as reading a list again because it changed, so the server counts the read as a poll, not as the person's activity. The first read when a view opens and a read the person asks for carry none. Only `?1` marks a read passive; the app's guard decides what counts as activity. Every row accepts it, and it changes nothing in the answer.

A `Raw` row answers over HTTP/1.1 or HTTP/2 only\: an HTTP/1.0 request to one answers `http11_required` (426, `no_effect` and `pre_lookup`) with `Upgrade: HTTP/1.1` and `Connection: Upgrade, close`, since HTTP/1.0 reads a closed connection as the answer's end and a cut download would read as whole. Every other row serves HTTP/1.0.

### How the TypeScript client reads an answer

`clientRequest` answers by the first of these rules that applies, and a failure is returned, never thrown.

#### Rule 1

`invalid`, with nothing sent\: an `undefined` spec; a spec whose method and path, as URL parsing resolves it with its dot segments, do not match its `route` (a HEAD matches its GET row's route, each `{name}` one non-empty segment, the path on the page's origin without userinfo); an `answers` status outside 2xx, `ifNoneMatch` on a method other than GET, a header `Headers` refuses, one named twice in any case, or one the transport sets; `replay` on a GET or HEAD, beside `setsAccount` or `ifNoneMatch`, or with a bytes body or answer; a `wire` that is not 16 lowercase hex digits; and an `opts.expect` that is no sf-string.

#### Rule 2

`network`, `timeout`, `cancelled`\: `network` and `timeout` mean no answer arrived; `cancelled` is the caller's signal firing, or an answer discarded because the signed-in account changed during the call (any answer to a read, or a write's 2xx or 3xx). `sent` is false only when the signal or the timeout had already fired before `fetch` was called; on a write, `sent: true` leaves the outcome unknown.

#### Rule 3

A redirect, either the browser's opaque one (the status-0 answer with no headers that is all `redirect: "manual"` lets a script see) or the 301, 302, 303, 307 or 308 itself in a runtime that does not filter it, such as Node\: `unexpected`, status 0.

#### Rule 4

Authority, before any success, 304 or envelope. Rules 5 to 7 read only an answer carrying a well-formed `Wire-Version`, which on a write must equal the spec's `wire` it sent. An answer with none, a malformed one, two combined (`a, b`), or on a write one other than the spec's `wire`, is `unexpected` with its status, a 304 or an envelope included. The one exception is a write's JSON 409 under another well-formed version whose envelope's code is `wire_mismatch`\: the binder answers it before any handler under every version, so it is `http` and the write ran nothing. A well-formed other version on a GET or HEAD is accepted and tells the page a new API version is out. The listener's own refusals in front of the API, such as `non_canonical_path` or `host_not_allowed`, carry the API's version when the app builds its writers with httpwire's `api.Responder()`, so they read as `http` like a row's own.

#### Rule 5

304 to a spec carrying `ifNoneMatch` (sent as `If-None-Match`)\: `{ok: true, status: 304, notModified: true, headers}`, before any success check or body read. A 304 to any other spec is `decode`.

#### Rule 6

A 2xx in `spec.answers`\: its body is decoded with `decode(body, response.status)`, read as `answers` declares for that status\: a `Blob` for `bytes`, the parsed JSON for `json`, `undefined` for `none`, which must be empty. A `types` entry carries no parameters, and the transport compares a media type by type and subtype alone. JSON is read as UTF-8 with a fatal decoder and refused when it names a member twice or holds a number token that rounds onto an integer it does not spell (`9007199254740993`). A wrong media type or a `decode` that throws is `decode`.

#### Rule 7

A 4xx or 5xx envelope\: `http` when `spec.codes` lists its code and `refused` otherwise, keeping its status, code and envelope. An `http` result also carries the envelope's `upstream` and `detail` when the envelope has them, and never invents one it lacks.

#### Rule 8

Any other 4xx or 5xx\: `unexpected`, with its status.

#### Rule 9

Anything else, such as an undeclared 2xx or a 300\: `decode`.

#### Body reads that fail

A body read that fails after the headers, under rule 6 or 7, is `truncated`, or `cancelled` or `timeout` when the caller's signal or the timeout aborted it.

## Area `auth`

Signing in through the identity provider.

### `GET /api/auth/sso` auth.sso

Sign in elsewhere

Redirects to the identity provider.

Access\: public\: no credential

Parameters of auth.sso

| Name | In | Required | Type | Constraints | Description |
| --- | --- | --- | --- | --- | --- |
| `Client-Version` | header | no | string | pattern `"^[\\x20-\\x7E]*$"` | |

Answers of auth.sso

| Status | Answer |
| --- | --- |
| 303 See Other | no body; header `Location` |

Errors of auth.sso

| Status | Codes |
| --- | --- |
| 400 Bad Request | [`idempotency_key_unsupported`](#errors), [`upgrade_required`](#errors), [`non_canonical_path`](#errors), [`forwarded_proto_required`](#errors) |
| 403 Forbidden | [`host_not_allowed`](#errors), [`loopback_only`](#errors), [`auth_https_required`](#errors), [`cross_origin_refused`](#errors) |
| 404 Not Found | [`not_found`](#errors) |
| 405 Method Not Allowed | [`method_not_allowed`](#errors) |
| 500 Internal Server Error | [`internal_error`](#errors), [`internal_not_run`](#errors) |

## Area `covers`

The notes' cover images.

### `GET /api/covers/{id}` covers.get

Read a cover

Reads a note's cover image, or answers that the held one is current.

Access\: public\: no credential

Parameters of covers.get

| Name | In | Required | Type | Constraints | Description |
| --- | --- | --- | --- | --- | --- |
| `id` | path | yes | string | at most `64` bytes | |
| `If-None-Match` | header | no | string | pattern `"^[\\x20-\\x7E]*$"` | |
| `Client-Version` | header | no | string | pattern `"^[\\x20-\\x7E]*$"` | |

Answers of covers.get

| Status | Answer |
| --- | --- |
| 200 OK | bytes of `image/jpeg` or bytes of `image/png`; header `ETag` |
| 304 Not Modified | no body |

Errors of covers.get

| Status | Codes |
| --- | --- |
| 400 Bad Request | [`idempotency_key_unsupported`](#errors), [`upgrade_required`](#errors), [`non_canonical_path`](#errors), [`forwarded_proto_required`](#errors) |
| 403 Forbidden | [`host_not_allowed`](#errors), [`loopback_only`](#errors), [`auth_https_required`](#errors), [`cross_origin_refused`](#errors) |
| 404 Not Found | [`invalid_path`](#errors), [`not_found`](#errors) |
| 405 Method Not Allowed | [`method_not_allowed`](#errors) |
| 426 Upgrade Required | [`http11_required`](#errors) |
| 500 Internal Server Error | [`internal_error`](#errors), [`internal_not_run`](#errors) |

## Area `document`

The document rows.

### `GET /.well-known/api-catalog` document.api\_catalog

Read the API catalog

Answers the RFC 9727 API catalog, which links this API's document and reference.

Access\: public\: no credential

Parameters of document.api\_catalog

| Name | In | Required | Type | Constraints | Description |
| --- | --- | --- | --- | --- | --- |
| `Client-Version` | header | no | string | pattern `"^[\\x20-\\x7E]*$"` | |

Answers of document.api\_catalog

| Status | Answer |
| --- | --- |
| 200 OK | bytes of `application/linkset+json` |

Errors of document.api\_catalog

| Status | Codes |
| --- | --- |
| 400 Bad Request | [`idempotency_key_unsupported`](#errors), [`upgrade_required`](#errors), [`non_canonical_path`](#errors), [`forwarded_proto_required`](#errors) |
| 403 Forbidden | [`host_not_allowed`](#errors), [`loopback_only`](#errors), [`auth_https_required`](#errors), [`cross_origin_refused`](#errors) |
| 404 Not Found | [`not_found`](#errors) |
| 405 Method Not Allowed | [`method_not_allowed`](#errors) |
| 426 Upgrade Required | [`http11_required`](#errors) |
| 500 Internal Server Error | [`internal_error`](#errors), [`internal_not_run`](#errors) |

## Area `events`

The note and job events.

### `GET /api/events` events.stream

Events

Streams the note events.

Access\: a signed-in session

Credentials\: `session` (cookie `fixture_session`)

Parameters of events.stream

| Name | In | Required | Type | Constraints | Description |
| --- | --- | --- | --- | --- | --- |
| `Client-Version` | header | no | string | pattern `"^[\\x20-\\x7E]*$"` | |

Answers of events.stream

| Status | Answer |
| --- | --- |
| 200 OK | an event stream (`text/event-stream`) of the events below |

Events of events.stream

| Event | Data |
| --- | --- |
| `heartbeat` | [`NoteChanged`](#shape-notechanged) |
| `job_done` | [`Job`](#shape-job) |
| `note_changed` | [`NoteChanged`](#shape-notechanged) |

Errors of events.stream

| Status | Codes |
| --- | --- |
| 400 Bad Request | [`idempotency_key_unsupported`](#errors), [`upgrade_required`](#errors), [`non_canonical_path`](#errors), [`forwarded_proto_required`](#errors) |
| 401 Unauthorized | [`auth_required`](#errors) |
| 403 Forbidden | [`host_not_allowed`](#errors), [`loopback_only`](#errors), [`auth_https_required`](#errors), [`cross_origin_refused`](#errors) |
| 404 Not Found | [`not_found`](#errors) |
| 405 Method Not Allowed | [`method_not_allowed`](#errors) |
| 409 Conflict | [`account_mismatch`](#errors) |
| 429 Too Many Requests | [`held_limit`](#errors) |
| 500 Internal Server Error | [`internal_error`](#errors), [`internal_not_run`](#errors) |

## Area `files`

Stored files and their bytes.

### `GET /api/files/{name}` files.get

Read a file

Reads a stored file.

Access\: an API key

Credentials\: `key` (HTTP bearer)

Parameters of files.get

| Name | In | Required | Type | Constraints | Description |
| --- | --- | --- | --- | --- | --- |
| `name` | path | yes | string | at most `255` bytes | |
| `Client-Version` | header | no | string | pattern `"^[\\x20-\\x7E]*$"` | |

Answers of files.get

| Status | Answer |
| --- | --- |
| 200 OK | bytes of `application/octet-stream` |

Errors of files.get

| Status | Codes |
| --- | --- |
| 400 Bad Request | [`idempotency_key_unsupported`](#errors), [`upgrade_required`](#errors), [`non_canonical_path`](#errors), [`forwarded_proto_required`](#errors) |
| 401 Unauthorized | [`auth_required`](#errors) |
| 403 Forbidden | [`auth_forbidden`](#errors), [`host_not_allowed`](#errors), [`loopback_only`](#errors), [`auth_https_required`](#errors), [`cross_origin_refused`](#errors) |
| 404 Not Found | [`invalid_path`](#errors), [`not_found`](#errors) |
| 405 Method Not Allowed | [`method_not_allowed`](#errors) |
| 409 Conflict | [`account_mismatch`](#errors) |
| 426 Upgrade Required | [`http11_required`](#errors) |
| 429 Too Many Requests | [`rate_limited`](#errors) |
| 500 Internal Server Error | [`internal_error`](#errors), [`internal_not_run`](#errors) |

## Area `jobs`

Background jobs.

### `POST /api/jobs` jobs.start

Start a job

Starts a job.

Access\: an API key with scope `operate`

Credentials\: `key` (HTTP bearer) with scope `operate`

Idempotency\: [`Idempotency-Key`](#idempotency-keys) required; window `600` seconds

After a lost answer\: [`x-resend`](#sending-a-write-again) a client sends it again by itself, with the same key

Request body\: JSON [`JobStart`](#shape-jobstart)

Parameters of jobs.start

| Name | In | Required | Type | Constraints | Description |
| --- | --- | --- | --- | --- | --- |
| `Idempotency-Key` | header | yes | string | `24` to `257` characters; pattern `"^[\\x20-\\x7E]*$"` | |
| `Wire-Version` | header | yes | string | `3` to `13` characters; pattern `"^[1-9][0-9]{0,5}\\.(?:0\|[1-9][0-9]{0,5})$"` | |
| `Account-Expect` | header | no | string | at least `2` characters; pattern `"^[\\x20-\\x7E]*$"` | The account the request was built for, as an RFC 9651 String\: the Account-Hint of the answer the screen was built from, "" signed out. Required on a write by a signed-in session; a write with no principal may omit it. A request authenticated by anything but a session must omit it. A malformed value, or one naming another account, is refused account\_mismatch. |
| `Client-Version` | header | no | string | pattern `"^[\\x20-\\x7E]*$"` | |

Answers of jobs.start

| Status | Answer |
| --- | --- |
| 202 Accepted | JSON [`Job`](#shape-job) |

Errors of jobs.start

| Status | Codes |
| --- | --- |
| 400 Bad Request | [`bad_body`](#errors), [`invalid_body`](#errors), [`idempotency_key_invalid`](#errors), [`idempotency_key_required`](#errors), [`upgrade_required`](#errors), [`non_canonical_path`](#errors), [`forwarded_proto_required`](#errors) |
| 401 Unauthorized | [`auth_required`](#errors) |
| 403 Forbidden | [`auth_forbidden`](#errors), [`host_not_allowed`](#errors), [`loopback_only`](#errors), [`auth_https_required`](#errors), [`cross_origin_refused`](#errors) |
| 404 Not Found | [`not_found`](#errors) |
| 405 Method Not Allowed | [`method_not_allowed`](#errors) |
| 409 Conflict | [`job_running`](#errors), [`idempotency_in_flight`](#errors), [`idempotency_credential_changed`](#errors), [`wire_mismatch`](#errors), [`account_mismatch`](#errors) |
| 413 Request Entity Too Large | [`body_too_large`](#errors) |
| 415 Unsupported Media Type | [`unsupported_media_type`](#errors) |
| 422 Unprocessable Entity | [`idempotency_key_reused`](#errors) |
| 429 Too Many Requests | [`rate_limited`](#errors) |
| 500 Internal Server Error | [`internal_error`](#errors), [`internal_not_run`](#errors) |
| 502 Bad Gateway | [`arr_failure`](#errors), [`outcome_unknown`](#errors) |
| 503 Service Unavailable | [`idempotency_store_full`](#errors), [`store_unavailable`](#errors) |

## Area `lists`

Tells a page when a list it shows has changed, so that it reads the list again.

### `GET /api/lists/live` lists.live

Hear when a list changes

Says at which version each of the lists is\: when the stream opens, after each change, and at least every 15 seconds. A list shown at another version than the one said is read again. A list that is missing may not be read by the caller.

Access\: a signed-in session, not counted as session activity

Credentials\: `session` (cookie `fixture_session`)

Parameters of lists.live

| Name | In | Required | Type | Constraints | Description |
| --- | --- | --- | --- | --- | --- |
| `kind` | query | yes | array of string | `1` to `64` items; one name=value per element | |
| `Client-Version` | header | no | string | pattern `"^[\\x20-\\x7E]*$"` | |

Answers of lists.live

| Status | Answer |
| --- | --- |
| 200 OK | an event stream (`text/event-stream`) of the events below |

Events of lists.live

| Event | Data |
| --- | --- |
| `lists` | [`ListsWord`](#shape-listsword) |

Errors of lists.live

| Status | Codes |
| --- | --- |
| 400 Bad Request | [`bad_query`](#errors), [`idempotency_key_unsupported`](#errors), [`upgrade_required`](#errors), [`non_canonical_path`](#errors), [`forwarded_proto_required`](#errors) |
| 401 Unauthorized | [`auth_required`](#errors) |
| 403 Forbidden | [`host_not_allowed`](#errors), [`loopback_only`](#errors), [`auth_https_required`](#errors), [`cross_origin_refused`](#errors) |
| 404 Not Found | [`not_found`](#errors) |
| 405 Method Not Allowed | [`method_not_allowed`](#errors) |
| 409 Conflict | [`account_mismatch`](#errors) |
| 429 Too Many Requests | [`held_limit`](#errors) |
| 500 Internal Server Error | [`internal_error`](#errors), [`internal_not_run`](#errors) |
| 503 Service Unavailable | [`accounts_unavailable`](#errors) |

### `GET /api/lists/now` lists.now

Ask at which version lists are

Answers once what lists.live says, for a client that cannot hold a stream open.

Access\: a signed-in session, not counted as session activity

Credentials\: `session` (cookie `fixture_session`)

Parameters of lists.now

| Name | In | Required | Type | Constraints | Description |
| --- | --- | --- | --- | --- | --- |
| `kind` | query | yes | array of string | `1` to `64` items; one name=value per element | |
| `Client-Version` | header | no | string | pattern `"^[\\x20-\\x7E]*$"` | |

Answers of lists.now

| Status | Answer |
| --- | --- |
| 200 OK | JSON [`ListsWord`](#shape-listsword) |

Errors of lists.now

| Status | Codes |
| --- | --- |
| 400 Bad Request | [`bad_query`](#errors), [`idempotency_key_unsupported`](#errors), [`upgrade_required`](#errors), [`non_canonical_path`](#errors), [`forwarded_proto_required`](#errors) |
| 401 Unauthorized | [`auth_required`](#errors) |
| 403 Forbidden | [`host_not_allowed`](#errors), [`loopback_only`](#errors), [`auth_https_required`](#errors), [`cross_origin_refused`](#errors) |
| 404 Not Found | [`not_found`](#errors) |
| 405 Method Not Allowed | [`method_not_allowed`](#errors) |
| 409 Conflict | [`account_mismatch`](#errors) |
| 500 Internal Server Error | [`internal_error`](#errors), [`internal_not_run`](#errors) |
| 503 Service Unavailable | [`accounts_unavailable`](#errors) |

## Area `notes`

Notes, each read by its id.

### `GET /api/notes/{id}` notes.get

Read a note

Reads one note.

Access\: a signed-in session

Credentials\: `session` (cookie `fixture_session`)

Parameters of notes.get

| Name | In | Required | Type | Constraints | Description |
| --- | --- | --- | --- | --- | --- |
| `id` | path | yes | string | at most `64` bytes | |
| `Client-Version` | header | no | string | pattern `"^[\\x20-\\x7E]*$"` | |

Answers of notes.get

| Status | Answer |
| --- | --- |
| 200 OK | JSON [`Note`](#shape-note) |

Errors of notes.get

| Status | Codes |
| --- | --- |
| 400 Bad Request | [`idempotency_key_unsupported`](#errors), [`upgrade_required`](#errors), [`non_canonical_path`](#errors), [`forwarded_proto_required`](#errors) |
| 401 Unauthorized | [`auth_required`](#errors) |
| 403 Forbidden | [`host_not_allowed`](#errors), [`loopback_only`](#errors), [`auth_https_required`](#errors), [`cross_origin_refused`](#errors) |
| 404 Not Found | [`note_missing`](#errors), [`invalid_path`](#errors), [`not_found`](#errors) |
| 405 Method Not Allowed | [`method_not_allowed`](#errors) |
| 409 Conflict | [`account_mismatch`](#errors) |
| 500 Internal Server Error | [`internal_error`](#errors), [`internal_not_run`](#errors) |

## Area `users`

The users who sign in.

### `POST /api/users/register` users.register

Register

Registers a user, or answers the one already registered.

Access\: public\: no credential

After a lost answer\: [`x-resend`](#sending-a-write-again) no client sends it again by itself

Request body\: JSON [`Registration`](#shape-registration)

Parameters of users.register

| Name | In | Required | Type | Constraints | Description |
| --- | --- | --- | --- | --- | --- |
| `Wire-Version` | header | no | string | `3` to `13` characters; pattern `"^[1-9][0-9]{0,5}\\.(?:0\|[1-9][0-9]{0,5})$"` | |
| `Account-Expect` | header | no | string | at least `2` characters; pattern `"^[\\x20-\\x7E]*$"` | The account the request was built for, as an RFC 9651 String\: the Account-Hint of the answer the screen was built from, "" signed out. Required on a write by a signed-in session; a write with no principal may omit it. A request authenticated by anything but a session must omit it. A malformed value, or one naming another account, is refused account\_mismatch. |
| `Client-Version` | header | no | string | pattern `"^[\\x20-\\x7E]*$"` | |

Answers of users.register

| Status | Answer |
| --- | --- |
| 200 OK | JSON [`User`](#shape-user) |
| 201 Created | JSON [`User`](#shape-user) |

Errors of users.register

| Status | Codes |
| --- | --- |
| 400 Bad Request | [`bad_body`](#errors), [`invalid_body`](#errors), [`idempotency_key_unsupported`](#errors), [`upgrade_required`](#errors), [`non_canonical_path`](#errors), [`forwarded_proto_required`](#errors) |
| 403 Forbidden | [`host_not_allowed`](#errors), [`loopback_only`](#errors), [`auth_https_required`](#errors), [`cross_origin_refused`](#errors) |
| 404 Not Found | [`not_found`](#errors) |
| 405 Method Not Allowed | [`method_not_allowed`](#errors) |
| 409 Conflict | [`wire_mismatch`](#errors) |
| 413 Request Entity Too Large | [`body_too_large`](#errors) |
| 415 Unsupported Media Type | [`unsupported_media_type`](#errors) |
| 500 Internal Server Error | [`internal_error`](#errors), [`internal_not_run`](#errors) |

## Errors

Every error code

| Code | Status | No effect | Before lookup | Adapter | Body | Remediation |
| --- | --- | --- | --- | --- | --- | --- |
| `account_mismatch` | 409 | yes | yes | | [the error envelope](#the-error-envelope) | Another account is signed in on this server now; reload, then act again as that account or sign in again. |
| `accounts_unavailable` | 503 | yes | yes | | [the error envelope](#the-error-envelope) | Wait for the server's account store to open, then retry. |
| `arr_failure` | 502 | yes | no | | [`Envelope.arr_failure`](#shape-envelopearr_failure) | Check the media server the detail names, then retry. |
| `auth_forbidden` | 403 | yes | yes | | [the error envelope](#the-error-envelope) | Use a key with the scope this needs. |
| `auth_https_required` | 403 | yes | yes | | [the error envelope](#the-error-envelope) | Resend the request over HTTPS. |
| `auth_required` | 401 | yes | yes | | [the error envelope](#the-error-envelope) | Sign in, then retry. |
| `bad_body` | 400 | yes | yes | | [the error envelope](#the-error-envelope) | Fix the request body as the fields describe, then resend it. |
| `bad_query` | 400 | yes | no | | [the error envelope](#the-error-envelope) | Fix the query parameters as the fields describe, then resend the request. |
| `body_too_large` | 413 | yes | yes | | [the error envelope](#the-error-envelope) | Send a smaller request body. |
| `cross_origin_refused` | 403 | yes | yes | | [the error envelope](#the-error-envelope) | Send the request from a page served by this server's own origin. |
| `forwarded_proto_required` | 400 | yes | yes | | [the error envelope](#the-error-envelope) | Set the proxy to replace X-Forwarded-Proto with the scheme its client used, as exactly one field, and to take credentials only over its client's HTTPS. |
| `held_limit` | 429 | yes | yes | | [the error envelope](#the-error-envelope) | Wait for an open request or stream to end, then retry. |
| `host_not_allowed` | 403 | yes | yes | | [the error envelope](#the-error-envelope) | Use one of the server's configured host names. |
| `http11_required` | 426 | yes | yes | | [the error envelope](#the-error-envelope) | Retry over HTTP/1.1 or HTTP/2. |
| `idempotency_credential_changed` | 409 | yes | no | | [the error envelope](#the-error-envelope) | This key's request was made under an earlier sign-in and was answered there. Check whether the action happened before doing it again. |
| `idempotency_in_flight` | 409 | yes | no | | [the error envelope](#the-error-envelope) | Wait, then resend with the same Idempotency-Key to get the first request's answer. |
| `idempotency_key_invalid` | 400 | yes | yes | | [the error envelope](#the-error-envelope) | Send the key as a quoted string\: Idempotency-Key\: "\<key\>". |
| `idempotency_key_required` | 400 | yes | yes | | [the error envelope](#the-error-envelope) | Resend with an Idempotency-Key header\: Idempotency-Key\: "\<key\>". |
| `idempotency_key_reused` | 422 | yes | no | | [the error envelope](#the-error-envelope) | This key was used for a different request, or by this program before it was updated. Read what the first request did; then correct the request and resend it under its own key, or use a new key only for a different action. |
| `idempotency_key_unsupported` | 400 | yes | yes | | [the error envelope](#the-error-envelope) | Resend without the Idempotency-Key header; this endpoint does not take one. |
| `idempotency_store_full` | 503 | yes | yes | | [the error envelope](#the-error-envelope) | Retry after earlier requests on this account finish. |
| `internal_error` | 500 | no | no | | [the error envelope](#the-error-envelope) | The request may have run\: check its result before sending it again; if it fails again, report its request id. |
| `internal_not_run` | 500 | yes | yes | | [the error envelope](#the-error-envelope) | The server failed before running the request, and nothing ran. Retry it; if it fails again, report its request id. |
| `invalid_body` | 400 | yes | no | | [the error envelope](#the-error-envelope) | Fix the fields the error names, then send the request again. |
| `invalid_path` | 404 | yes | no | | [the error envelope](#the-error-envelope) | Check the path's values; nothing is served at them. |
| `job_running` | 409 | yes | no | | [the error envelope](#the-error-envelope) | Wait for the running job to end, then start again. |
| `loopback_only` | 403 | yes | yes | | [the error envelope](#the-error-envelope) | Call this endpoint from the server's own host. |
| `method_not_allowed` | 405 | no | no | | [the error envelope](#the-error-envelope) | Resend with a method the Allow header lists. |
| `non_canonical_path` | 400 | yes | yes | | [the error envelope](#the-error-envelope) | Resend the path exactly as the API documents it, with no empty, "." or ".." segment, written or percent-encoded, no percent-encoded "/" or "\\" inside a segment, and every byte but a letter, a digit and -.\_\~\!\$\&'()\*+,;=\:\@ percent-encoded. |
| `not_found` | 404 | yes | no | | [the error envelope](#the-error-envelope) | Check the path; nothing is served at it. |
| `note_missing` | 404 | no | no | | [the error envelope](#the-error-envelope) | Read the note list again; this note is gone. |
| `outcome_unknown` | 502 | no | no | | [the error envelope](#the-error-envelope) | The request may have run. Read its result before you send it again. |
| `rate_limited` | 429 | yes | yes | | [the error envelope](#the-error-envelope) | Wait for the Retry-After delay, then retry. |
| `store_unavailable` | 503 | yes | no | | [the error envelope](#the-error-envelope) | Wait for the server's data store to open, then retry. |
| `unsupported_media_type` | 415 | yes | yes | | [the error envelope](#the-error-envelope) | Send the body as JSON, with Content-Type\: application/json. |
| `upgrade_required` | 400 | yes | yes | | [the error envelope](#the-error-envelope) | Install the client release the message names. |
| `wire_mismatch` | 409 | yes | yes | | [the error envelope](#the-error-envelope) | Reload the page, or update the program\: it was built for a version of the API this server does not have. |

## Shapes

### Shape `ArrFailure`

An answer may carry members not listed here; a client ignores them.

Members of ArrFailure

| Member | Type | Required | Constraints |
| --- | --- | --- | --- |
| `app` | string | yes | |
| `status` | integer | no | `-2147483648` to `2147483647` |
| `transient` | boolean | yes | |

### Shape `Envelope`

An answer may carry members not listed here; a client ignores them.

Members of Envelope

| Member | Type | Required | Constraints |
| --- | --- | --- | --- |
| `code` | string | yes | |
| `detail` | any JSON value | no | |
| `fields` | array of [`EnvelopeField`](#shape-envelopefield) | no | |
| `message` | string | yes | |
| `reason` | string | no | |
| `remediation` | string | yes | |
| `request_id` | string | yes | |
| `retry_after_ms` | integer | no | `0` to `9007199254740991` |
| `upstream` | [`Upstream`](#shape-upstream) | no | |

### Shape `Envelope.arr_failure`

An answer may carry members not listed here; a client ignores them.

Members of Envelope.arr\_failure

| Member | Type | Required | Constraints |
| --- | --- | --- | --- |
| `code` | `"arr_failure"` | yes | |
| `detail` | [`ArrFailure`](#shape-arrfailure) | no | |
| `fields` | array of [`EnvelopeField`](#shape-envelopefield) | no | |
| `message` | string | yes | |
| `reason` | string | no | |
| `remediation` | string | yes | |
| `request_id` | string | yes | |
| `retry_after_ms` | integer | no | `0` to `9007199254740991` |
| `upstream` | [`Upstream`](#shape-upstream) | no | |

### Shape `Envelope.outcome_unknown`

An answer may carry members not listed here; a client ignores them.

Members of Envelope.outcome\_unknown

| Member | Type | Required | Constraints |
| --- | --- | --- | --- |
| `code` | `"outcome_unknown"` | yes | |
| `detail` | never sent | no | |
| `fields` | array of [`EnvelopeField`](#shape-envelopefield) | no | |
| `message` | string | yes | |
| `reason` | string | no | |
| `remediation` | string | yes | |
| `request_id` | string | yes | |
| `retry_after_ms` | integer | no | `0` to `9007199254740991` |
| `upstream` | [`Upstream`](#shape-upstream) | no | |

### Shape `EnvelopeField`

An answer may carry members not listed here; a client ignores them.

Members of EnvelopeField

| Member | Type | Required | Constraints |
| --- | --- | --- | --- |
| `code` | string | yes | |
| `message` | string | yes | |
| `path` | string | yes | |
| `range` | [`EnvelopeRange`](#shape-enveloperange) | no | |

### Shape `EnvelopeRange`

An answer may carry members not listed here; a client ignores them.

Members of EnvelopeRange

| Member | Type | Required | Constraints |
| --- | --- | --- | --- |
| `max` | integer | no | `-9007199254740991` to `9007199254740991` |
| `min` | integer | no | `-9007199254740991` to `9007199254740991` |
| `of` | [`RangeUnit`](#shape-rangeunit) | yes | |

### Shape `Job`

An answer may carry members not listed here; a client ignores them.

Members of Job

| Member | Type | Required | Constraints |
| --- | --- | --- | --- |
| `id` | string | yes | |

### Shape `JobStart`

A member not listed here is refused.

Members of JobStart

| Member | Type | Required | Constraints |
| --- | --- | --- | --- |
| `kind` | string | yes | |

### Shape `ListsWord`

An answer may carry members not listed here; a client ignores them.

Members of ListsWord

| Member | Type | Required | Constraints |
| --- | --- | --- | --- |
| `at` | map of string to string or null | yes | |

### Shape `Note`

An answer may carry members not listed here; a client ignores them.

Members of Note

| Member | Type | Required | Constraints |
| --- | --- | --- | --- |
| `id` | string | yes | |
| `tag` | string | yes | |
| `text` | string | yes | |

### Shape `NoteChanged`

An answer may carry members not listed here; a client ignores them.

Members of NoteChanged

| Member | Type | Required | Constraints |
| --- | --- | --- | --- |
| `id` | string | yes | |

### Shape `RangeUnit`

Type\: one of `"value"`, `"characters"`, `"bytes"`, `"items"`

### Shape `Registration`

A member not listed here is refused.

Members of Registration

| Member | Type | Required | Constraints |
| --- | --- | --- | --- |
| `name` | string | yes | |

### Shape `Upstream`

An answer may carry members not listed here; a client ignores them.

Members of Upstream

| Member | Type | Required | Constraints |
| --- | --- | --- | --- |
| `service` | string | yes | |
| `status` | integer | no | `100` to `599` |

### Shape `User`

An answer may carry members not listed here; a client ignores them.

Members of User

| Member | Type | Required | Constraints |
| --- | --- | --- | --- |
| `id` | string | yes | |
| `name` | string | yes | |

Generated by wiregen from the OpenAPI document of version `1.0`.
