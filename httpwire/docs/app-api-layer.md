# Building an app's API layer on httpwire

This guide is for the developer of an app that serves its HTTP API with httpwire and renders its clients with wiregen. It settles how that API layer is laid out. It covers where routes are declared, what a handler does and how error codes are declared. It also covers which writes need an idempotency key, how the HTTPS and HTTP ports treat a request, how host-only acts are served, which clients an app ships, how a second API is added and how the API is tested.

It covers the mechanics only. Every security rule is a rule of the [security standard for apps built on access][std], cited here by its number, and this guide does not restate it. Rule numbers are those of access commit `446302f`. The binder's own contract is in [binder.md](binder.md), the wire's in [wire.md](wire.md) and the test helpers' in [testing.md](testing.md).

The key words MUST, MUST NOT, SHOULD, SHOULD NOT and MAY are to be read as described in [BCP 14][rfc8174] when they appear in capitals. Each rule gives the instruction, its reason, the published practice it rests on, and the API that implements it. A rule that names no API is one the app carries out in its own code.

## Which tag carries what

httpwire is in its v1.0.0 dev series, and several rules here depend on a tag that has not shipped yet. "This release" means the Keyed tag, the next after `httpwire/v1.0.0-dev.55`, which an app adopts with the wiregen release that pins it. This guide names each unshipped tag by what it ships, not by a version it does not yet have, and each name gives way to its version once that tag ships. The tags this guide names are these:

- **v1.0.0-dev.17**, the server half: strict request reading, each row's security schemes, and the expected-account check (`Account-Expect`, `Account-Hint`, `account_mismatch`). From it, `New` refuses every `Keyed` row. v1.0.0-dev.18 pins httpserver back to its v2.0.0-dev.16, and v1.0.0-dev.19 pins sealed v1.0.0-dev.6, whose commit names key-file durability, so an app adopts dev.20, which keeps both pins, rather than dev.17. `go list -m github.com/cplieger/go/sealed` must report that version or a later dev release that carries it, such as v1.1.0-dev.1, which httpwire v1.0.0-dev.22 pins, since sealed v1.0.0 sorts above v1.0.0-dev.6 and lacks the fix.
- **v1.0.0-dev.29**, the response-ownership tag: the guard and the hold as values, the catalog built in one call from each library's code set and the app's, with each retryable code's delay, no outage gate, no per-row `HTTPS` flag, each row's own person-action names, `outcome_unknown` on any write that may have run, the If-Match tag as the store's opaque string, enum and union types that state their members in Go, a bodiless 202 on a JSON row, and one binder-owned writer.
- **The Keyed tag**, this release: `Keyed` rows start again, under the replay-record design 2.2 and 2.4 describe, and the code `action_unresolved` (4.7) joins the built-in catalog.
- **The person-actions-and-resend tag**: a write's resend class, and the wrapping binding.
- **The upgrade tag**, an additive tag after the person-actions-and-resend tag: upgrade rows (section 11).

A rule that a later tag brings names that tag and names no API that is not yet on httpwire's default branch.

## 1. One table per contract

### 1.1 Declare every route as one row of its contract's table

Every route of the app's product API MUST be one row of one `httpwire.Table`, declared in the package `internal/wirespec`. Each further contract, such as the admin socket (section 6) or a second API (section 11), MUST be a table of its own. A row is named `<area>.<verb>`, for example `jobs.start`, and httpwire binds the handlers to the table at run time. A read is a `GET` row and MUST NOT change state. A custom action with side effects is a `POST` row, and a write that replaces a resource's state is a `PUT` row.

A row's name MUST be its area, any further dotted segments, then its verb, each segment in lowercase snake case, such as `runners.stop_now`. A row whose verb is reserved MUST have that verb's shape:

| Verb | Shape |
| --- | --- |
| `list` | a `GET` row with `List` set |
| `get` | a JSON or Raw `GET` row that answers one resource, not a list |
| `create` | a JSON `POST` row whose one success is 201 with `Location` |
| `save` | a `PUT` row under `If-Match` (4.2) |
| `delete` | a `DELETE` row with no request body; a delete that needs a proof or options is a `POST` custom method ending in its verb |
| `start` | a `POST` row that answers 202, with `409 job_running` in its error union |
| `cancel` | a `POST` row |
| `stream` | a `GET` row of kind `Stream` |

Any other verb makes the row a custom method: a `GET` row when it only reads, otherwise a `POST` row, never a `PUT` or `DELETE` row. A custom method's path MUST end in one segment that is its verb with each `_` written as `-`, so `runners.stop_now` is `POST /api/runners/{id}/stop-now`. A `GET` custom method ends in its verb the same way. `Derive` refuses a custom method whose path ends otherwise, naming the row, the number of the `Path` segment and the segment it wants, and a `delete` row with a `Request` or `RequestTypes`.

`Derive` holds each row to the shape of its declared verb, so the verb says what a read answers: a `list` row is a `List` row, whose `Query` embeds `Page` and whose `Response` is or embeds `List[T]`; a custom method ends its path in its verb; and a `get` answers one resource. A read of a whole collection is therefore a `list` row, or a `GET` custom method such as `sources.all` at `/api/sources/all`. `Derive` refuses a custom method's path that one request could match together with a wildcard row's, such as `/api/jobs/all` beside `/api/jobs/{id}`, so a read of every job there is the `list` row at `/api/jobs`. `Derive` refuses a `get` row whose answer, its `Response` or an extra success's, is a JSON array: through pointers and `httpwire.Null`, a slice or an array with no JSON or text method of its own. A slice of a byte type that has no such method either, such as `[]byte`, is a base64 string, not an array. An object that holds a list, such as `{"codes": [...]}`, is one resource, and `Derive` takes a type with its own JSON or text method at its word.

Every row MUST carry a `Summary` of one line of at most 200 bytes, and a `Description`. Each area, the first segment of a row's name, MUST be described once: in `Table.Areas` for the app's areas, or in an adapter library's `Adapter.Areas` for the areas its rows bring, which then cover the app's own rows in that area too. wiregen writes each area as the tag its rows carry, with its description.

One declaration gives the router, the access checks, the document and the generated clients a single source, so they cannot disagree. The `<area>.<verb>` name is a design choice, and wiregen writes it into the document as the row's `operationId`. A reserved verb tells a client and a reviewer the row's method and answer from its name alone. AIP-136 ends a custom method's path in `:verb`; the path segment in its place is a design choice.

- Rests on: [Zalando rule 100][z100], API first. [AIP-136][aip136] and [RFC 9110 section 9.2.1][rfc9110-safe] for the methods. [Zalando rule 129][z129] for kebab-case path segments.
- API: [`httpwire.Table`][Table] with `Areas`, [`httpwire.Endpoint`][Endpoint] with `Name`, `Method`, `Path`, `Summary`, `Description` and `List`, [`httpwire.Area`][Area], [`httpwire.New`][New], [`httpwire.Bind`][Bind], [`httpwire.BindProducer`][BindProducer] for `Raw` and `Redirect` rows and [`httpwire.BindStream`][BindStream]. [`httpwire.Derive`][Derive] refuses a name that is not two or more dot-separated segments of lowercase snake case, a reserved verb on a row of another shape and any other verb on a `PUT` or `DELETE` row; a row's method is never `PATCH`. [`httpwire.New`][New] refuses a `create` row whose binding cannot set `Location`, and a `create` row's 201 with no `Location` answers `internal_error`.

### 1.2 Generate from the derived table, commit the document and let CI diff it

wiregen MUST render the TypeScript client and the contract's OpenAPI document from the table as `httpwire.Derive` returns it. The product table's document is `docs/openapi.json`, with its human reference, `docs/api-reference.html` and `docs/api-reference.md`, rendered by wiregen from it, and each other table's document and reference, such as the admin socket's or a second API's, sit beside them in `docs/` under their own names. The TypeScript client goes in `web/src/api/`. The app MUST commit all of them, and its CI MUST regenerate them and fail on any difference. The app MUST pass each table's own committed document to its `httpwire.New` through `httpwire.WithSchema`, never another table's document. A row MUST NOT declare custom request headers through `Endpoint.Headers` while wiregen cannot generate them: this wiregen release refuses such a row.

The document is rendered from the same Go types the handlers use, so a diff is the only way the two can drift, and CI catches it before release. wiregen refuses a table that has not been through `Derive`, since only the derived table carries the catalog and each row's error union.

- Rests on: [Zalando rules 101][z101] and [192][z192], a specification kept in version control and published.
- API: [`httpwire.Derive`][Derive], [`wiregen.Registry`][Registry] with `Table` and `OpenAPI`, [`Registry.Generate`][Generate], [`wiregen.WithTSDir`][WithTSDir] set to `web/src/api`, [`wiregen.WithOpenAPIFiles`][WithOpenAPIFiles], [`httpwire.WithSchema`][WithSchema].

### 1.3 Serve the product API under `/api` and carry its version in `Wire-Version`

The product table's `Prefix` MUST be `/api`, unchanged across the app's major versions, and the API's version MUST travel only in `Wire-Version` (10.2), never in the path. An answer that a cache may store and whose content depends on the request's `Wire-Version` MUST carry `Vary: Wire-Version`. A reverse proxy in front of the app MUST pass `Wire-Version` through unchanged in both directions. `/healthz`, `/readyz` and `/metrics` stay outside the product prefix, on the ops listener. The prefix is the table's one `Prefix` constant: an app's remediation text names a path through it, never as a literal.

A fixed prefix keeps every link and stored URL valid across a major change, for the reason section 11 gives. A version segment that never changes, such as `/api/v1`, would carry no information and suggest a `/v2`. Without `Vary`, a cache could serve an answer built for one document to a client built against another. A proxy that drops the header makes every keyed write answer `wire_mismatch` (409).

- Rests on: [Zalando rules 113][z113] and [115][z115], no URL versioning. [RFC 9110 section 12.5.5][rfc9110-vary] for `Vary`.
- API: [`Table.Prefix`][Table] and [`httpwire.WireVersion`][WireVersion]. httpwire sets `Wire-Version` and `Cache-Control: no-store` on every answer of a table, so no row's answer is stored by a cache and none needs `Vary`. The `Vary` rule binds an answer the app serves outside its tables.

## 2. Handlers and the domain owner

### 2.1 Keep the handler to decode, call and encode

A handler MUST decode the request, call one domain owner and encode the answer. A handler MUST NOT open a store transaction or call an upstream service. It passes the owner the decoded command and, on a `Keyed` row, the slot and the fingerprint (2.2).

A domain owner MUST translate an adapter's failure, such as a store driver's or an upstream client's error, into one of its own sentinels or a declared `*httpwire.Error` before it returns it, and its own log lines follow [security standard rule 10.2][std]. No member of that refusal carries text the upstream sent: `Upstream` names the service and its status, and the owner words any reason itself from facts it checked. httpwire logs only an unmatched handler error's Go type, never its text, so an untranslated adapter error leaves no cause in the log. The translation rule stays.

The domain owner is the one package that owns the effect, so the effect and everything recorded with it commit together, and the handler stays a thin adapter that tests can ignore. No published API guideline sets this split. It is a design choice.

- API: [`httpwire.Bind`][Bind] with a [`httpwire.Handler`][Handler], which receives the decoded [`httpwire.Call`][Call] and reads who is signed in through [`httpwire.PrincipalOf`][PrincipalOf]; the request it gets carries no credential. A JSON row that starts work and returns before the work ends answers a bodiless 202: `Status: http.StatusAccepted` with no `Response`.

### 2.2 Open the one transaction in the domain owner

The domain owner MUST open the one transaction a local write runs in, and commit the effect and its receipt together. On a `Keyed` row it MUST insert the row's replay record, the answer a resend with the same key gets back, in that same transaction, so the key is unique within the effect's transaction. The app's store MUST keep that record for the whole window the row advertises, across a restart. A table whose `Keyed` rows each refuse a resend after a restart through their own state, such as a join row whose token the first use spends, MAY keep its records for the process's life only, and its rows' descriptions say so, including what a resend after a restart answers.

A replay record written in another transaction can commit without the effect, or the effect without the record. A resend then either repeats the effect or replays an answer for something that did not happen. A row whose own state refuses the resend after a restart is safe without the record, because the resend meets that state.

- Rests on: [Zalando rule 230][z230], which asks that the resource and the key store be updated with transaction semantics.
- API: Inside a `Keyed` row's handler the domain owner calls [`httpwire.KeepAnswer`][KeepAnswer] with the answer and the error, commits the returned `KeptAnswer` in the effect's transaction when `kept` is true, rolls back and returns the error on `tooLarge`, and inserts no record when `kept` is false. For an answer over `IdempotencyOptions.MaxAnswer` (64 KiB by default) `KeepAnswer` returns `tooLarge`, and the run answers `internal_not_run` whatever the handler returns, so a row with large answers is not `Keyed`. The app passes httpwire its [`httpwire.IdempotencyStore`][IdempotencyStore] through [`httpwire.WithIdempotency`][WithIdempotency]. `New` refuses a `Keyed` table without one, httpwire ships no store of its own, and each `New` gets its own store value. The store answers two calls, a lookup and the read-or-insert that settlement uses, and expires its own records.

### 2.3 Commit an outside write's intent before dispatch

For a write whose effect lands outside the app and whose repeat would create a second effect, such as a comment posted to a forge, the domain owner MUST commit the intent first, send the request outside that transaction, then record the confirmed or unresolved outcome. An outside write that is idempotent, such as a refresh the upstream merges, needs none of this. To confirm it, the owner MUST reuse an operation key the provider supports, or settle the outcome with an authoritative read of the upstream where one exists. When the request may have succeeded and neither way can tell:

- a `Keyed` row, or a row whose own store commit returned without saying whether it landed, MUST answer `outcome_unknown`, with the recovery action for that operation;
- an unkeyed row that records its own outcome (the last shape of 4.2) MUST record the outcome as unresolved and answer a success whose body names that state and its recovery action, and it MUST NOT answer the `outcome_unknown` code, unless the commit that records that outcome itself returned unknown, which the first bullet covers.

The gate's half of the call, judging the write's result apart from the gate's health and the two kinds of write that need no intent, is the [callgate guide][upstreams]'s section 8. When a job carries the outside write, the job's record holds the confirmed or unresolved outcome with its recovery action, and the start answers as the [jobs guide][jobs] says.

A resend MUST NOT send that intent again, and a resend of an unresolved flow returns its recorded state and recovery action. Where the write is a person's press that 4.7 covers, a further press under a new intent is refused `action_unresolved`, whose `action_id` names the row that holds that state and its recovery action. A same-key resend on a `Keyed` row is answered by httpwire from its key and never reaches the domain owner: it replays the kept answer when the first run kept one (2.2), such as a job start's receipt, answers `idempotency_in_flight` at once while a first run is still in flight (2.4), and otherwise answers `outcome_unknown` again. After a restart, the app MUST resume outstanding work from its committed state.

The upstream can act before the app records anything, so a kept answer alone cannot make an outside write safe to repeat.

- Rests on: [RFC 9110 section 9.2.2][rfc9110-idem], no automatic resend of a request that is not idempotent, and [Stripe's idempotent requests][stripe], an operation key a provider supports.
- API: the code `outcome_unknown` (502) in httpwire's built-in catalog.

### 2.4 Bind a kept answer to its caller and request, and keep it a receipt

On a `Keyed` row, the replay record MUST be bound to the credential identity the first request came with, the row, the key and the request. The app MUST give httpwire, as that identity, the key's id or the session's id, never a secret. httpwire binds the principal's kind with it, so a session and a key of one user are different callers ([security standard rule 3.15][std]). A resend MUST be answered from the record only after it passes authentication, the row's class and scope, and the expected-account check, like any request. access keeps a key's id across a rotation and a session's id across renewal and step-up, so a resend made with a rotated key's new secret matches its original record, and revoking the key ends what the record guards ([security standard rule 3.6][std]). A request with the same key whose target, preconditions or body differ from the first MUST be refused. Two identical requests that arrive together MUST commit at most one effect. The row MUST state how long an answer is kept.

A new sign-in or a restarted command is a new intent. A client that cannot reproduce the first attempt, with the same credential, key and request, MUST read the outcome before it acts again, never resend under another credential.

A `Keyed` row's kept answer MUST be a receipt or a kept refusal ([security standard rule 3.15][std]). A success answer's receipt is the new item's ids, its status and its revision, never the object's data. A job start's receipt is the job at admission, as the [jobs guide][jobs] defines it. The client reads the object through its read row. A refusal of a resend discloses no kept data and performs no write. A replay skips the handler, so the owner's object check is not repeated for a resend inside the row's window: an app whose object access must end inside the window revokes the credential or its scope. An answer that carries one-time material is marked `ShownOnce` and is never `Keyed` ([security standard rule 3.15][std]), and access's resend class for its row applies (4.6).

A record keyed by the row and key alone would hand one caller's result to another caller, or one request's result to a different request. A kept answer holding object data could show a caller data their current rights no longer allow. A receipt shows that credential nothing beyond what it already received for that request.

- Rests on: the [Idempotency-Key draft][idem], sections 2.3 (expiry), 2.4 (fingerprint), 2.6 (a concurrent duplicate is a conflict), 2.7 (a reused key with another payload answers 422) and 5 (a lookup key that combines the client's key with attributes of the client known only to the server).
- API: every behaviour on this line is the Keyed tag's. httpwire keeps one record per row and key; the credential it binds is that id with the principal's kind, never a secret, and the record is keyed by a digest of the row and the key, and carries the digest of the kind and the credential, so an arrival under another credential meets the record and answers `idempotency_credential_changed` (409). The guard's admitted principal carries that credential, `SessionPrincipal` or `KeyPrincipal`'s first argument. access's [`account.Service.RotateAPIKey`][RotateAPIKey] gives a key a new secret and keeps its id. The fingerprint covers the row, the query, the declared headers, `If-Match` and the path values as sent, and the body bytes as received, so a resend sends the same bytes. A `Keyed` row is always a JSON row. A key reused with another fingerprint answers `idempotency_key_reused` (422). The row's guard, its class and scope check and the expected-account check run on every arrival, a replayed resend included, against the row's current `Access`. A duplicate whose first run is still in flight answers `idempotency_in_flight` (409) at once, with `Retry-After` and `retry_after_ms` carrying the run's remaining time, and never waits. httpwire caps keyed requests itself, per credential and in total, and answers `idempotency_store_full` (503) over the cap. `httpwire.Derive` refuses a row that is both [`ShownOnce`][Endpoint.ShownOnce] and `Keyed`. [`Endpoint.Window`][Endpoint.Window] and [`Table.Window`][Table.Window] set how long an answer is kept, and the document publishes each row's window. From the Keyed tag `httpwiretest.Contract` checks the receipt rule as the row author's duty.

## 3. Error codes

### 3.1 Declare codes in the package that owns them

Each owner package MUST declare its sentinel errors and their codes as one `httpwire.Owner`. `internal/wirespec` imports the owners and assembles the rows. An owner package MUST NOT import `internal/wirespec` or `internal/wire`. It imports httpwire for its `Owner` declaration and its code types.

A code MUST be `<area>_<condition>` in lowercase snake case, where the area is the owning package or domain noun and the condition is a state, such as `job_running`. No code carries the app's name as a prefix. A library's codes carry its area, such as `auth_` and `job_`. httpwire's own transport codes, such as `wire_mismatch` and `idempotency_key_invalid`, carry no `httpwire_` area.

A code then lives beside the error that causes it, and the domain stays free of routes and handlers. A code named for its owner and state reads the same in every app that answers it.

A domain module that imports no httpwire names its sentinels and error types, and its adapter module supplies the `Owner`, listing the error types in `Types`: an `OwnerCode` matches one by type and builds its detail, fields or retry delay in `Answer`.

- API: [`httpwire.Owner`][Owner] with `Name`, `Sentinels`, `Types`, `Outside`, `Through` and `Codes`, [`httpwire.OwnerCode`][OwnerCode] with `Err` or `Type`, `Code` and `Answer`. The catalog refuses a code that is not one or more of `a` to `z`, `0` to `9` and `_`; the area and the condition are the app's to choose. [`httpwiretest.Sentinels`][Sentinels] fails the owner's test when a sentinel or an exported error type has no code.

### 3.2 List the owners each row reaches, and give every 429 and retryable 503 its wait

Each row MUST list the owners it reaches. Its error union then holds the listed owners' complete code sets, the binder's and the guard's codes that apply to it, and the codes the listener's gates answer in front of every row, such as `non_canonical_path`, the codes listed in the row's `Codes`, and no other code. An owner every row shares, such as a store's, MAY be listed once in the table's `Owners` instead: it answers on a row only a code that row's union already holds. The handler of a row that is not `Keyed` answers a guard's code, such as `auth_forbidden` for an object the principal can't read, by listing it in the row's `Codes` or mapping it through an owner, and, when the code is `NoEffect`, only on paths that keep it. A row lists no 401, which only the guard's `Admit` answers, with its challenge, and a 401 written through the catalog after admission is refused; a handler that refuses a proof the person typed or presented answers a 403 code of its own. A body rule the row's types cannot state, such as naming exactly one of two members, answers `invalid_body` with `fields`, listed in the row's `Codes`, never an app code of its own. A store's own error reaches the wire the same way, through an owner on the row; a store outage follows 3.2's outage rule. An owner's code describes only the call that returned the error, so a handler returns an owner's error unchanged only while nothing earlier in the request had an effect, and answers its own code once a write has committed.

Every 429, and every 503 whose catalog entry is retryable, MUST carry a positive wait as `Retry-After`, whoever writes it: the `Error`'s own when it gives one, else its entry's default. Outages follow [security standard rules 12.2 and 12.3][std]. A store's outage reaches the wire through the row's `Owners`, which map the store's could-not-begin error (bolttable's `ErrClosed`) to `store_unavailable`, and the handler returns that error. Each such code carries its default wait in its catalog entry, and httpwire writes `Retry-After` for it whoever answers: 5 seconds for httpwire's `store_unavailable`, `accounts_unavailable` and `sealing_key_unavailable`, 60 for `idempotency_store_full` and httpserver's `too_many_auth_failures`, 1 for `held_limit` and httpserver's `rate_limited`, and the entry's `RetryAfter` for the app's own, which `NewCatalog` requires on every 429 the app or a library gives. The app's tests check `Retry-After` on every 429 and retryable 503 its rows can answer.

A client then handles only codes the row can really answer, and the document lists them per row. A 503 with no delay leaves a client to guess when to try again.

- Rests on: [Zalando rule 151][z151], every row specifies its success and error answers. [RFC 9110 section 10.2.3][rfc9110-ra] for `Retry-After`.
- API: [`Endpoint.Owners`][Endpoint.Owners], [`Table`][Table] `Owners`, [`Endpoint.Codes`][Endpoint.Codes], [`httpwire.Union`][Union], [`Spec`][Spec] `RetryAfter`, and [`Error.RetryAfter`][Error], which takes the default's place when it is positive.

### 3.3 Keep one catalog for the whole app

An app MUST build one catalog, in one package every table imports, and use it for every table it serves, so a code has one status everywhere in the app.

Two catalogs could give one code two statuses, and a client branching on the code would then be wrong on one of them.

- Rests on: [AIP-193][aip193], one reason for one error across a service.
- API: [`httpwire.Catalog`][Catalog] and [`httpwire.NewCatalog`][NewCatalog], set as [`Table.Catalog`][Table] on each table. `NewCatalog` takes every code's [`Spec`][Spec] in one call, its status, remediation, flags, retry delay and detail type included, with each library's code set and the app's passed as separate arguments. A library below httpwire that answers plain `errcode.Spec` values, such as toolbelt's `httpapi.CodeSpecs()`, joins through [`httpwire.PlainSpecs`][PlainSpecs]: `httpwire.NewCatalog(httpwire.PlainSpecs(httpapi.CodeSpecs()), appCodes)`. It refuses a code two sets both give, and a catalog never changes after it. An HTTP adapter library's codes come in through its [`httpwire.AdapterUse`][AdapterUse], never through `NewCatalog`: `Derive` folds them into each derived table's catalog that lists the adapter, so the base catalog holds the app's and the libraries' plain sets only.

### 3.4 Answer every error in httpwire's envelope

Every error answer MUST be httpwire's envelope, served as `application/json`. A client MUST read it with `httpwire.DecodeEnvelope`, never with a problem-details decoder. How a client reads it is otherwise [security standard rule 10.3][std]. The envelope is not `application/problem+json`. The table below compares the purposes of its members with those of [RFC 9457][rfc9457] problem details. It is not a serialization mapping: the HTTP status travels on the response, and `code` and `request_id` keep httpwire's meanings.

| Envelope member | RFC 9457 member with the same purpose |
| --- | --- |
| `code` | `type`, as a short code in place of a URI |
| `message` | `detail` |
| the HTTP status | `status` |
| `request_id` | `instance`, as a plain id in place of a URI reference |
| `remediation` | no member; RFC 9457 has none for what to do next, and this envelope carries no `title` |
| `reason`, `fields`, `retry_after_ms`, `upstream`, `detail` | extension members |

A code whose refusal carries facts, such as the ids of the accounts a credential is in use by, MUST declare one struct type as its detail in the catalog. httpwire then refuses to answer that code with a detail of another type, and the envelope carries the value as `detail`.

Each entry of `fields` carries a field code in `code`: one of errcode's eight (`malformed`, `required`, `unknown`, `enum`, `union`, `range`, `pattern`, `duplicate`), or a code of the row's union for a domain refusal that points at one field, such as `auth_username_taken`. A domain module returns them as `errcode.Field` values, often in an `errcode.FieldErrors`, and imports no httpwire; the writer words each, so no domain supplies a field's message. A wire type's `Refusal` method names a code of its own, which must be in each using row's union ([binder.md](binder.md)). From the response-ownership tag `pattern` is answered only for a declared header value outside visible ASCII and spaces, and a `,string` integer or an integer map key that is not one decimal spelling answers `malformed`. A length bound answers `range`.

One envelope for every answer lets a client decode any refusal with one function, and a declared detail type gives the document and the tests a shape to check.

- Rests on: [RFC 9457][rfc9457], whose members this envelope's purposes follow without adopting its media type.
- API: [`httpwire.Envelope`][Envelope] and its `Detail`, [`httpwire.DecodeEnvelope`][DecodeEnvelope], the `Detail` type of the code's [`Spec`][Spec], and [`Error`][Error] `Detail`.

### 3.5 Write remediation for CLI and client readers

The catalog's remediation text MUST be written for a person at a terminal or a client reading the answer. The web UI MUST word each code itself. Error text follows [security standard rule 10.3][std].

The browser knows the screen the person is on, so it can say what to do there. A CLI has only the text the server sends.

- Rests on: [AIP-193][aip193], a machine-readable reason with a developer-facing message. That the web UI words each code itself is a design choice.
- API: the `Remediation` of each code's [`Spec`][Spec], given to `NewCatalog` (3.3). [`Envelope.Remediation`][Envelope] carries it.

## 4. Writes and repeats

### 4.1 State what a repeat can change

Each write row MUST state what a repeat of it can change after the first request completed, after a restart and after another write in between. It SHOULD use a stable target and a precondition where those are enough. Otherwise it MUST bind the intent to a lasting domain operation or to an idempotency key for the retry window it advertises.

A write that claims the next free task, for example, gets a different task on each repeat, so a stable path alone does not make it safe.

- Rests on: [RFC 9110 section 9.2.2][rfc9110-idem], idempotent methods.
- API: none in this release.

### 4.2 Make a write safe to repeat by its shape first

A write SHOULD be safe to repeat by its shape before any key is added. The shapes that are safe are these:

- a `PUT` that sets state, with a client-supplied id where the row creates something. It is safe across another write in between only when its overwrite or create precondition allows that result.
- a save under a revision, which sends `If-Match`. The domain owner MUST compare the complete `Call.IfMatch` with the current tag inside the transaction that applies the edit, and on a mismatch return `stale_version` (412) and change nothing.
- a start that refuses a second start of a running scope with a 409, while the client reads the running job from the job list (the [jobs guide][jobs] owns the start's codes)
- a write whose own row claims a unique, lasting state before it acts, such as a flow row moved to `converting`, so that no resend and no restart can send it again. Its row exposes an unresolved outcome as a state with its recovery action (2.3). The state alone proves neither success nor failure.

A shape that holds its own answer needs no key store and no window.

- Rests on: [Zalando rule 229][z229], which prefers conditional and secondary keys to an idempotency key. [AIP-133][aip133], user-specified ids on create. [RFC 9110 section 15.5.13][rfc9110-412] and [RFC 6585 section 3][rfc6585] for 412 and 428.
- API: [`Endpoint.IfMatch`][Endpoint.IfMatch], [`Call`][Call] `IfMatch`, the text inside the request's `If-Match` quotes. The tag is the store's opaque text, visible ASCII other than `"`, and the owner compares it with the current one byte for byte. A tag read before a restore or a restart MUST never match after it: the store's revisions increase strictly across both, or its tag carries a per-open epoch, as bolttable's settingstore does with `db.Epoch()`. The binder answers a missing `If-Match` with `if_match_required` (428) and a malformed one with `if_match_invalid` (400). It does not compare the tag with the current one: a well-formed stale tag reaches the handler, and the code `stale_version` is the owner's to return.

### 4.3 Key only a write whose repeat makes a second effect

A row MUST be `Keyed`, taking an `Idempotency-Key`, when a repeat would create a second effect that its shape cannot prevent and that the duplicate makes someone act on. Three cases qualify:

- an effect outside the app, such as a posted comment, unless its target is a row that records the outcome (the last shape of 4.2)
- an effect inside the app where the server assigns the new item's id or picks the item, and the duplicate is acted on and is neither removable nor self-voiding, such as a post others read, a reservation that others are refused behind, or claiming the next task
- a job start whose kind declares it keyed; whether a kind's start is keyed is the kind's, by the effect of a duplicate run ([jobs guide][jobs] 3.4)

A server-assigned create whose duplicate the owner can see and remove, that expires unused, or that voids the one before it (a new token replacing the last) SHOULD NOT be keyed. After a lost answer on such a create, the client reads the outcome before it offers the create again. Every other write SHOULD NOT be keyed. A client-supplied id with `PUT` is preferred to a key wherever the client can name the new item.

- Rests on: [Zalando rules 230][z230] and [231][z231], the [Idempotency-Key draft][idem], [AIP-155][aip155], and [Stripe's idempotent requests][stripe] for the server-assigned id case.
- API: [`Endpoint.Keyed`][Endpoint.Keyed], [`httpwire.PolicyOf`][PolicyOf]. A keyed request with no key answers `idempotency_key_required` (400). Every keyed behaviour in 2.2, 2.4, 10.2 and 12 is the Keyed tag's; before it `New` refused every `Keyed` row.

### 4.4 Never resend a write automatically

A client MUST NOT resend a write on its own, except the one retry 10.2 allows a command a person or a client ran. A write that may have run, because no answer came or the answer is `outcome_unknown`, MUST be shown to the person once as "may have run". A person's act that 4.7 covers is shown as in progress instead. A same-key resend of it is answered from its key (2.3) and sends nothing, and a further press is refused `action_unresolved` (4.7) until the act settles or its bound passes. A resend is the choice of the person or client, and it MUST reuse the same credential, key and request, inside the row's window. After the window has passed, a client MUST NOT resend it silently. The gate's half of the call, judging the write's result apart from the gate's health and the two kinds of write that need no intent, is the [callgate guide][upstreams]'s section 8.

A key makes an automatic resend safe on paper, but a person who sees "may have run" can check first, and a resend after the window would run the write again.

- Rests on: [RFC 9110 section 9.2.2][rfc9110-idem], which this rule exceeds, and the [Idempotency-Key draft][idem], section 2.7.
- API: the code `outcome_unknown` (502).

### 4.5 Read a start's outcome before offering another start

After a start whose answer was lost or ambiguous, the client MUST read the job list, or the domain row that records the outcome, before it offers a new start. The start's refusals and the cooldown after a run are the [jobs guide][jobs]'s (3.2 and 3.7).

A start that refuses a running scope is safe to repeat while the job runs. Once it has finished, only a read tells the client whether the first start ran.

- API: none in httpwire. The start rows and their codes are the jobs guide's.

### 4.6 Keep access's resend classes on its rows

Each of access's account rows has one of five resend classes: `replaces_secret`, `creates_revocable`, `single_use`, `rotates_session` and `converging`. An app that serves them MUST keep each row's class, and a client MUST follow it before offering a resend.

A resend of a single-use answer or of a session rotation would hand out one-time material twice.

- API: none in this release. From the person-actions-and-resend tag a row declares its resend class, and the document publishes it.

### 4.7 Refuse a further press while an outside act is unresolved

While an object has an outside act whose outcome is unresolved, as the [callgate guide][upstreams]'s rule 8 defines it, the domain owner MUST answer `action_unresolved` (409) to a further press on that object of any act that keeps a row, and send nothing. The code is answered with no effect. Its detail carries `action_id`, the unresolved act's row, and `since`, the time of the press the row waits on. The answer MAY carry `Retry-After`, set to the time left in the act's bound, after which the block ends. The client reads the act's row and shows the act as in progress, never as an error, in the web UI's own words (3.5). The callgate guide's rule 8 lists what that line says. A same-key resend on a `Keyed` row never reaches the domain owner: httpwire answers it from its key (2.3).

A person who sees no answer presses again, and a second send of a write that takes no key can make a second effect. The refusal sends nothing, so a second tab or a reload cannot repeat the write. A 409 says the request conflicts with the target's current state, and the unresolved act is that state.

- Rests on: [RFC 9110 section 15.5.10][rfc9110-409], 409 Conflict. The block itself is a design choice, the callgate guide's.
- API: the code `action_unresolved` (409) is in httpwire's built-in catalog with its `NoEffect` flag and its detail `httpwire.ActionUnresolved` (`action_id`, `since`); the handler sets `Error.RetryAfter` to the time left in the act's bound.

## 5. Who a row admits

### 5.1 Declare each row's route kind

Each row MUST declare who it admits by the standard's route kinds ([security standard rules 4.1 to 4.3][std]). A row is `Public`, `Session`, `Key`, or `Scoped` with a scope. No row admits "a key or a recent sign-in" ([security standard rule 4.1][std]). A host-only act is not a route kind of the product table: it is a row of the socket table (section 6).

A person action is declared in one of two ways:

- A whole-row person action, such as one [security standard rule 4.2][std] lists, MUST be a `Session` row with `PersonOnly` and a `RecentAuth` form set, `RecentFullSignIn` where the action needs a full sign-in a code step-up never gives, and its handler enforces the owner or role the action needs ([security standard rules 4.2 to 4.5][std]). `PersonOnly` alone refuses keys but admits a session of any age.
- A protected action inside a mixed row MUST be declared in the row's `PersonActions`, and the handler MUST call `RequirePerson` before that action's effect.

A person-only row, and each socket row, MUST say why in its `Description` ([security standard rule 4.1][std]). For key transport, see [security standard rule 3.2][std].

The app's guard decides each request and writes nothing: its `Admit` returns an admission built by `Admitted`, `Refuse` or `Unknown`, and its `Codes` name every code it can refuse with for a row's `Access`, so the binder writes every answer and each row's union lists those codes. For a `SchemeBearer` scheme the guard reads the credential with `textsafe.BearerCredential(r.Header)`. A guard that tracks a person's activity reads [`httpwire.HeaderPassive`][HeaderPassive] too: `Wire-Passive: ?1` marks a read the client started on its own, such as the change feed's re-read or catch-up, which is a poll and not the person's activity, and any other value counts as activity. No row lists the header, and the binder neither reads nor strips it.

- API: [`httpwire.Access`][Access] with `Class`, `Scope`, `PersonOnly` and `RecentAuth` (`RecentStepUp` or `RecentFullSignIn`), the classes [`httpwire.Public`, `Session`, `Key` and `Scoped`][Class], [`Endpoint.PersonActions`][Endpoint.PersonActions], [`httpwire.RequirePerson`][RequirePerson], which answers `person_required` (403) to a key and the guard's step-up refusal to a session that is not recent. The guard is a [`httpwire.Guard`][Guard] with `Admit` and `Codes`; its principals are [`httpwire.Anonymous`, `SessionPrincipal` and `KeyPrincipal`][Principal]. Each row names its own actions as strings, such as `"secret_retarget"`, and a row listing one needs a guard implementing [`httpwire.PersonGuard`][PersonGuard], which the binder asks before a `PersonOnly` row's handler runs. `Derive` refuses a name outside the error-code grammar or longer than 64 bytes, a name listed twice, any `PersonActions` on a `Public` or `GET` row, and any on a `Keyed` row that is not `PersonOnly`.

### 5.2 Serve the HTTPS port and the HTTP port

Every app built on access MUST serve two ports, always: the HTTPS port of [security standard rule 5.2][std] and an HTTP port. Credential transport follows [security standard rule 5.1][std], under which a request counts as HTTPS only when the client used HTTPS, and no stored credential is changed over plain HTTP. A protocol surface's own credential on the HTTP port (8.2) is that rule's one exception, and it opens only the surface's reads. A direct peer is one outside the app's trusted-proxy set; a request from a trusted peer counts by its `X-Forwarded-Proto` alone, never by its address. On the HTTP port the listener MUST treat each request in one of these ways:

- A request from a peer in the trusted-proxy set that carries `X-Forwarded-Proto: https` counts as HTTPS, and its credential is read as on the HTTPS port.
- A request from a trusted peer that sends no single `X-Forwarded-Proto: https` field counts as plain HTTP, and a credential it carries is refused, never served in clear: a missing, repeated or listed header fails closed.
- A credential carried by a direct peer is refused, save a protocol surface's own credential under the next bullet. The listener enforces the configured set and nothing more.
- A protocol surface's own credential (8.2) is served from a direct peer on a private or loopback address; forwarded by a trusted peer, it counts by that peer's `X-Forwarded-Proto` alone, so a feed credential it forwards is accepted only with `https`.
- A `GET` or `HEAD` from a direct peer that has no body, no `Authorization` header, no cookie bearing a name the app sets and no query parameter a route declares as a credential is redirected with 308 to the HTTPS port. Cookies do not isolate by port ([RFC 6265 section 8.5](https://www.rfc-editor.org/rfc/rfc6265#section-8.5)), so another service's cookie on the same host reaches this port too, and a cookie of any other name is neither read nor counted. A plain request carrying one of the app's own cookie names stays refused. A request from a trusted peer that counts as plain, a credential-free `GET` included, is never redirected: it gets 400 with a remediation naming the fix that works on either port: the proxy replaces any `X-Forwarded-Proto` with the scheme its client used, as exactly one field, and serves credential entry only over its client's HTTPS. Forwarding to the HTTPS port alone does not fix it, since a trusted peer that sends no such field counts as plain there too. A plain write gets 403 `auth_https_required` before its body is read, never a redirect.
- Every other request from a direct peer gets 403 `auth_https_required`, never served in clear, and no refusal on this port echoes a credential the request carried.

An answer to a request that does not count as HTTPS, the HTTP port's own 308, 400 and 403 included, MUST NOT carry `Strict-Transport-Security` ([security standard rules 5.2 and 11.5][std]): [RFC 6797 section 7.2](https://www.rfc-editor.org/rfc/rfc6797#section-7.2) forbids HSTS over plain HTTP, and the 308 is what it asks a host to send instead.

The redirect MUST target the entry of the app's one authority list that the request's `Host` matched, an exact entry, or the IP literal or `localhost` the list always admits, at the HTTPS port, and never the raw `Host`. A `Host` that matches no entry is refused by the `Host` check of [security standard rule 5.4][std], never redirected. The same list's names and addresses name the serving certificate, which covers an IP literal only when the list names it, and feed that `Host` check ([security standard rules 4.5, 5.2 and 5.4][std]), so the redirect target cannot drift from either.

The trusted-proxy set is an in-app setting ([security standard rule 4.5][std]), and the operator keeps it to same-host addresses. Each entry is one address that nothing but the proxy can send from: loopback only where the app shares its network namespace with the proxy and nothing else, and never in an app that runs jobs or commands for a person ([security standard rule 4.8][std]), whose own jobs connect from loopback; such an app refuses a loopback entry at each save, as it refuses a range; or one fixed address on a network the proxy and the app share (a /32 or /128, with the proxy container's address pinned, for example through Compose's `ipv4_address`). An entry is never a range, so never a subnet, and never a gateway: Docker shows outside clients as the bridge gateway: its default userland proxy relays a published port's IPv6 clients to an IPv4-only bridge's container ([port publishing](https://docs.docker.com/engine/network/port-publishing/)), rootless Docker's port forwarding does not propagate source addresses by default ([rootless source addresses](https://docs.docker.com/engine/security/rootless/troubleshoot/#docker-run--p-does-not-propagate-source-ip-addresses)), and a connection from the host itself under Docker's masquerading arrives from the gateway too, which Docker's tracker calls a security risk wherever the subnet's clients are trusted ([moby/moby#45629](https://github.com/moby/moby/issues/45629)), so a subnet entry makes a LAN client a trusted proxy that can claim `X-Forwarded-Proto: https` for a password it sent in clear. The app MUST read its own default gateway addresses, IPv4 and IPv6, at start, on each save and whenever its network interfaces change while it runs, and refuse an entry equal to one. At start, or after such an interface change, such an entry makes the whole setting broken, so the app trusts no proxy and shows a condition naming the entry's position ([security standard rule 12.1][std]). Every comparison, for the trusted set, the gateway check and the private-peer test, reads an IPv4-mapped IPv6 address as the IPv4 address it holds ([security standard rule 4.5][std]). `httpserver.ResolveClient` already compares unmapped, and Go's `netip.Addr.IsPrivate` and `IsLoopback` read a mapped address as its IPv4 address, so the gateway check is the comparison left to unmap. On the HTTP port a peer equal to the default gateway never counts as a direct private peer for a protocol surface's credential (8.2), because behind that NAT path it can stand for any client; the app's documentation says that allowance needs a deployment that propagates source addresses. The plain same-host hop stays: on a network the proxy and the app share with other containers, a compromised container can read that hop (Docker grants `NET_RAW` by default), so an owner who wants it closed gives the proxy and the app a network of their own, or forwards to the HTTPS port. The same-host proxy sets `X-Forwarded-Proto` as [security standard rule 4.5][std] asks of an edge proxy. httpserver counts only one field holding `https`: a proxy that adds its own field beside a client's reads as plain, and one that passes the client's field through, as nginx does unless `proxy_set_header X-Forwarded-Proto $scheme` is set, lets the client choose. The app's documentation MUST describe both setups: a reverse proxy on the same host forwards to the HTTP port from an address in the set, and a reverse proxy on another machine forwards to the HTTPS port and verifies the app's local root. It MUST also say that the same-host proxy redirects its own public plain port to HTTPS, as Caddy does for a site it serves over HTTPS (other proxies need a redirect server), and forwards the HTTPS request to the app's HTTP port with `X-Forwarded-Proto` set; the app's own redirect serves only a direct visit to its HTTP port. It MUST give the break-glass URL `https://<address>:<HTTPS port>` in full, say that a name the browser holds an HSTS policy for never reaches the redirect on an HTTP port other than 80, and tell the admin to compare the fingerprint of the serving certificate the browser shows with the one the host command prints before typing a password or setup token past the certificate warning, and again after each re-issue ([security standard rule 5.2][std]). It also says that an IP address never matches an HSTS policy, so the address form always reaches the redirect, and tells the operator to publish the HTTPS port under the number the app listens on, since the redirect names it. It says that a proxy running on the host outside any container reaches a bridged app from the gateway address, so it forwards to the HTTPS port. For a protocol surface (8.2) it gives a working URL for each way in and tells an owner whose client crosses a network they do not trust to use the HTTPS port or a tunnel ([security standard rules 4.5 and 5.2][std]). The root's fingerprint in the chain the browser shows proves nothing about the serving certificate, since the server sends that chain.

An owner who types `http://<address>:<HTTP port>` because the reverse proxy is down then lands on `https://<address>:<HTTPS port>`, where a fixed public address would send the browser back through the dead proxy. A forwarded credential is trusted only from a peer the operator named, because any other peer can set `X-Forwarded-Proto` itself.

[security standard rule 5.2][std] lists what the HTTP port serves, [security standard rule 4.5][std] lets a proxy on the app's host reach it from its address in the trusted-proxy set, and the client-address map of [security standard rule 5.4][std] sets `Secure` for a trusted peer only from its one `X-Forwarded-Proto: https` field, whatever the proxy's own hop used. From access v1.0.0-dev.24, access takes no credential over plain HTTP on any row, so an app leaves `Access.HTTPS` unset. [security standard rule 5.1][std] names access's remaining gap: `accesshttp` reads the session and device cookies before its own transport check, and its `authLogout` ends the session a plain request's cookie names. The HTTP port's answers above come before any route, so no plain request on the HTTP port reaches `accesshttp`. On the HTTPS port only a trusted proxy's request that counts as plain reaches it, and the edge proxy's duties of [security standard rule 4.5][std], setting `X-Forwarded-Proto` from its client's scheme and refusing a credential its client sends over plain HTTP, keep a credential out of such a request. Only access can close this gap, so the app does not work around it.

- Rests on: [RFC 9110 section 7.2][rfc9110-host] for `Host`, and [RFC 7239 section 8.1][rfc7239] and [MDN on `X-Forwarded-Proto`][mdn-xfp] for a forwarded scheme being only as trustworthy as the peer that set it.
- API: the forwarding header is read by go/httpserver's [`httpserver.ResolveClient`][ResolveClient], whose [`ClientResolution`][ClientResolution] reports `PeerTrusted` for a peer in the set and `ForwardedHTTPS` for a trusted peer's single `X-Forwarded-Proto: https` field, as [security standard rule 5.4][std] names; the app's client-address map of that rule turns them into `access.ClientAddr`'s `Secure`. The two-port listener that applies this treatment is also go/httpserver's: [`HTTPSGate`][HTTPSGate] guards the HTTPS port and [`HTTPGate`][HTTPGate] the HTTP port, both from one [`GateConfig`][GateConfig], as its [listener guide][listener] wires them. httpwire's `Access` carries no HTTPS flag: access refuses a credential sent over plain HTTP on every row itself. Each gate applies go/httpserver's [`SecurityHeaders`][SecurityHeaders] from `GateConfig.Security` to every answer, so each carries `nosniff` and `Referrer-Policy` ([security standard rule 11.5][std]), and sets `Strict-Transport-Security` from `GateConfig.HSTS` only on an answer to a request that counts as HTTPS. The app mounts no `SecurityHeaders` of its own on a product port. Pass `api.Responder()` as `GateConfig.Errors`, so the refusals the gates write themselves (`forwarded_proto_required`, `cross_origin_refused`, the host check's `host_not_allowed`, the canonical-path check's `non_canonical_path`, and `auth_https_required` for a plain request a gate refuses itself) answer the catalog's envelope under the API's `Wire-Version`, which a generated client needs to read the code, and pass it to every other httpserver writer in front of the API, such as `WithRecoverResponder` and `WithLoopbackResponder`. Every listener writer is built from what the listener serves: `api.Responder()` for one API, `httpwire.ListenerResponder(catalog, apis...)` for a port that serves several (section 11), and `httpwire.ListenerResponder(catalog)` for a listener that serves no API. A protocol surface's refusal on the HTTP port goes through that surface's own `Refuse`, whose body is the protocol's, as [8.2](#82-serve-a-surface-whose-wire-an-outside-protocol-fixes-beside-the-api) says.

### 5.3 Complete a third party's return with a same-origin POST

A third party's return to the app, such as an app-registration flow at a forge, MUST arrive on a `Public` `GET` row. That row writes nothing and renders the fixed landing [security standard rule 4.1][std] describes. A separate same-origin `POST` row completes the flow under [security standard rules 4.1 and 11.3][std]. The validated single sign-on callback that [security standard rule 11.3][std] accepts cross-site is access's row and keeps its own shape. Every UI action has a published row with its real access contract.

A `Public` row cannot check the session that started the flow, so the step that needs it is a row that can.

- API: [`httpwire.Access`][Access] with `Class: httpwire.Public` on the `GET` row and `Class: httpwire.Session` on the `POST` row.

### 5.4 Let the gates check cross-origin writes

The app's `HTTPSGate` and `HTTPGate` are the one cross-origin check, under [security standard rule 11.3][std]: a write a browser may send with a credential it attaches by itself, or to a listener that admits on nothing the request carries, passes only from the app's own origin. The gate checks a write that carries one of its `CredentialNames` cookies, and every write when those names set `EveryWrite`. A checked write passes only with `Sec-Fetch-Site: same-origin` or, when it sends no `Sec-Fetch-Site`, with one `Origin` the gate admits as the app's own; any other answers `cross_origin_refused` (403), a script's write with no admitted `Origin` included. The app MUST build `GateConfig.CredentialNames` from `table.CredentialNames()` of each table the port serves, merged with its own names, so every credential a table names reaches that check. httpwire mounts no check of its own. A write of a table whose `Table.CredentialNames` names a credential answers `internal_not_run` when it is reached with no gate in front, or below a gate whose check does not cover the table's names (its `GateConfig.CredentialNames` miss a cookie the table answers, or do not set `EveryWrite` where the table needs it), since then nothing checked it for that credential; each of the two cases is logged at Error once per row. A table whose names are empty needs no gate in front of its writes. Every row lists `cross_origin_refused`, a read's included, since every row lists the codes the gates answer before any route.

- API: [`httpwire.Table.CredentialNames`][CredentialNames] answers the names the gate checks a table's writes by; go/httpserver's [`GateConfig`][GateConfig] takes it as `CredentialNames`, and [`HTTPSGate`][HTTPSGate] and `HTTPGate` apply it. The refusal is `cross_origin_refused` (403).

### 5.5 Record every refusal of the caller through the guard

An app's guard MUST implement `httpwire.RefusalAuditor` and record each refusal it is handed, as it records the refusals of its own `Admit` and `Person`. The binder hands it every 403 refusal written through the catalog after admission that the guard did not decide itself, since a 401 is the guard's alone: a binding's own refusal, such as jobhttp's `job_not_owned`, a hold's, and the binder's `person_required` for a key. It hands each once, just before the answer is sent, with the row's name, a copy of the refusal and a request holding only the method, the socket peer's address and the handler's context, whose `PrincipalOf` is the admitted principal (`Anonymous()` on a `Public` row); a refusal the writer replaces, or a `Keyed` run prepared but did not send, is not handed. The binder selects by status, so the app MUST answer another service's refusal with a code that is neither 401 nor 403. The guard MUST record the refusal's code, the row and the principal, and MUST NOT record its message or field paths as written, which can hold what the request sent ([security standard rule 10.2][std]). The gates' refusals before admission stay in the request log ([security standard rule 10.5][std]), and a replay of a kept refusal is not handed again. access/fleet's guard implements it over its audit from the access release that adds `Refused`, so an app on that guard then records these refusals with nothing to wire; an app with its own guard adds the one method.

The guard already records who was refused at the door, so a refusal decided past it lands in the same record. An option the app had to remember would leave every app that forgot it unrecorded, with no error.

- API: [`httpwire.RefusalAuditor`][RefusalAuditor] with `Refused(r, row, e)`, an optional part of the [`httpwire.Guard`][Guard] beside [`httpwire.PersonGuard`][PersonGuard].

## 6. Host-only acts

### 6.1 Serve host-only acts as a second table on the admin socket

A host-only act MUST be a row of a second `httpwire.Table`, served on the app's ownersock listener. Its rows are `Public` to httpwire, because the socket's kernel peer check is the trust ([security standard rules 9.1 and 9.2][std]). An account verb goes through access's account service with `account.OutOfBand` as its actor, so access's checks, events and security log record the host actor ([security standard rule 9.3][std]). The verb's own log line records the peer's UID ([security standard rule 9.5][std]). The socket table uses the same envelope and the same catalog as the product table. An app MUST NOT keep a separate socket command table or a socket protocol of its own.

One table shape for both listeners gives the socket the same decoding, codes and tests as the product API.

- API: [`httpwire.New`][New], [`ownersock.Listen`][Listen], [`ownersock.Peer`][Peer], [`account.OutOfBand`][OutOfBand].

### 6.2 Build, bind and serve the socket in this order

The app MUST build the socket API before it opens the listener, so a bad table never leaves a socket bound. It MUST bind the socket's own path with `ownersock.Listen`, in a directory as [security standard rule 9.2][std] requires. It MUST serve the socket API only on that listener, through an `http.Server` whose `ConnContext` is `ownersock.ConnContext` and whose body-read and write timeouts are finite, run under the app's shutdown context. The app MUST close the stores the verbs write only after the server has drained its requests. The bare socket API MUST stay private to this wiring, never mounted on another mux. Every socket request whose context carries no verified peer MUST be refused before any effect. The wiring is the app's own code, shown here once:

```go
socketAPI, err := httpwire.New(socketTable, socketBindings, socketOptions...)
if err != nil {
	return err
}
ln, err := ownersock.Listen(ownersock.Config{Path: socketPath, Logger: log})
if err != nil {
	return err
}
srv := httpserver.New(requirePeer(socketAPI))
srv.ConnContext = ownersock.ConnContext
srv.ReadTimeout = 30 * time.Second
srv.WriteTimeout = 30 * time.Second
return httpserver.Run(ctx, srv, ln, httpserver.WithTeardown(closeStores))
```

`requirePeer` is the app's wrapper: it calls `ownersock.Peer` on the request's context and, when that reports false, writes a refusal through the app's catalog and returns at once. `httpserver.New` bounds only header reads by default, so the two timeouts bound a stalled local client. `httpserver.Run` shuts the server down when `ctx` ends and calls `closeStores` after the drain. `http.Serve(ln, socketAPI)` cannot be used, because it installs no `ConnContext`, and `ownersock.Peer` would then report no peer on every request.

- API: [`ownersock.ConnContext`][ConnContext], [`ownersock.Peer`][Peer], [`httpserver.New`][httpserverNew], [`httpserver.Run`][httpserverRun], [`httpserver.WithTeardown`][WithTeardown], [`Catalog.WriteError`][WriteError].

## 7. What is not a route

For secret responses, see [security standard rules 4.6 and 7.1][std]. A row MUST NOT write an upstream object that a reconciler derives from settings.

The reconciler is that object's one writer, and a second writer through the API would be undone at its next pass.

## 8. Surfaces outside the table

### 8.1 Publish everything the web UI does as a row with its real principal

Everything the web UI does MUST be a row, published with the principal that may really do it ([security standard rules 4.1 to 4.3][std]). A product feature is key-reachable, and a person action is a person-only row (5.1). Host-only acts are rows of the socket table (section 6), and a second API is a table of its own (section 11).

Besides the API's tables, the only surfaces are these:

- the ops listener's health and metrics, which read no credential ([security standard rule 5.2][std])
- the static files of the web client, which carry no data
- a surface whose wire an outside protocol fixes (8.2)
- commands run with the app stopped, such as a restore ([security standard rule 8.6][std]). Each offline command's documentation says why it is offline. A restore at first setup runs through the setup flow, as the [bolttable store guide][store]'s "Restore at first setup" says.

- Rests on: [Zalando rule 100][z100], API first.

### 8.2 Serve a surface whose wire an outside protocol fixes beside the API

A surface whose authentication and error wire a third-party protocol's specification fixes, and which clients the app does not control call, MAY be served outside the tables. seadex-scout's Torznab feed is such a surface. It MUST be mounted on the product listeners, HTTPS and HTTP (5.2), behind the same ingress controls as the API, and it owns that protocol's authentication and errors. Every UI action, the screens that manage the surface included, still uses a product row (8.1).

- Its credential is the protocol's own, never an access key, and it travels as [security standard rule 3.2][std] allows such a protocol. On the HTTP port it is served from a direct peer, one outside the trusted-proxy set, on a private or loopback address other than the app's default gateway; a trusted peer counts by its `X-Forwarded-Proto` alone, so a feed credential it forwards is accepted only with `https` (5.2). [security standard rule 3.2][std] lets the surface take it on the HTTP port from a direct loopback or private peer, under [security standard rule 5.2][std], which holds that allowance to a deployment that keeps each client's source address.
- [security standard rules 5.1, 5.4 and 10.2][std] apply to it from the reverse proxy onward.
- Its handler sets `Referrer-Policy: no-referrer` and `Cache-Control: private, no-store` on every answer, the two headers [security standard rule 3.2][std] requires for a URL credential; the listener's own headers ([security standard rule 11.5][std]) still apply.
- The app's API documentation pins its answer to a bad credential: the protocol's error, its status and its body. For Torznab, that is `200 OK` with an XML `<error code="100" .../>` body, the Newznab code for a bad credential. The coverage cases of [testing-coverage.md](testing-coverage.md), "The coverage table", check it with the rest of the surface.

The protocol's clients cannot be changed to send httpwire's headers or read its envelope, so a table row would refuse them or answer in a format they cannot read. Keeping the same ingress controls gives the surface the API's `Host` check, limits and logging.

- Rests on: the [Torznab specification][torznab], which fixes the feed's `apikey` query parameter and its XML answers, as an example of such a protocol, and the [Newznab Web API][newznab] it inherits, whose `<error code="100">`, answered with `200 OK`, is a bad credential.
- API: none in httpwire. The surface is an ordinary handler on the product listener's mux.

## 9. Wire types

Wire types, the request and response types of the rows, MUST live in a leaf package, `internal/wire`, which imports no other package of the app. Owners and rows are assembled in `internal/wirespec` (3.1). A second table's wire types MUST live in that contract's own package. Every JSON member and query parameter MUST be snake_case, such as `retry_after_ms`. An HTTP header name keeps its HTTP case, such as `Wire-Version`.

wiregen reads registered types from source and cannot load `package main`, so the types must sit in an importable package, and `internal/` keeps them private to the module. One case for every member lets each client read every answer the same way.

An enum type MUST list its members in `Values() []string`, and a tagged union's struct MUST name its tag and each case's type in `Cases()`. The binder checks a value against them, answering the field codes `enum` (in a path, `invalid_path`) and `union`, and `Derive` refuses a `Values` or `Cases` its type cannot decode. The Go type and its methods are the only request check, and the document's `enum` and `oneOf` come from them.

- Rests on: [Organizing a Go module][golayout] for `internal/`. [Zalando rules 118][z118] and [130][z130] for snake_case members and query parameters, and [132][z132] for header names.
- API: [`wiregen.Registry`][Registry]. A `,string` integer member or an integer map key that is not one decimal spelling answers the field code `malformed`.

## 10. Clients outside the browser

### 10.1 Write the CLI by hand

An app MUST NOT derive a CLI from the table. An app's CLI uses `net/http`'s `http.Client` and decodes error answers with `httpwire.DecodeEnvelope`.

A command line has its own verbs and output, which a row-per-command mapping would not give a person.

- API: [`httpwire.DecodeEnvelope`][DecodeEnvelope].

### 10.2 Send keyed writes from Go as a person would

A Go client that sends keyed writes MUST follow these steps:

1. Make one key per command from a cryptographic source, such as `crypto/rand.Text`, and send it as one quoted Structured Fields string, for example `Idempotency-Key: "K7Q2..."`. Send no key on a row that is not `Keyed`.
2. Keep the request's bytes, so any resend sends the same request.
3. Resend by itself at most once, and only when no answer arrived at all: `Client.Do` returned an error and no response. The one retry stays inside the row's window and uses a fresh connection, the same credential, the same key and the same request.
4. Never resend by itself once response headers have arrived. A later timeout while reading the body, a redirect it did not follow, and any answer, `outcome_unknown` included, end automatic retry. Report a confirmed success, a definite refusal or "may have run" by what arrived, and leave any resend to the person or client that ran the command, with the same key and request.
5. Send on every keyed write the `Wire-Version` of the committed document the client was built against, by embedding `docs/openapi.json` or its version constant. After any document change those writes answer `wire_mismatch` (409) until the client is rebuilt.
6. Refuse redirects: `CheckRedirect` returns `http.ErrUseLastResponse` ([security standard rule 11.8][std]).
7. Use a fresh HTTP/1.1 connection for each attempt.
8. Never send it through `github.com/cplieger/go/httpclient`, whose transport retries any request carrying an `Idempotency-Key`.
9. Before it attaches a credential, check that the request's destination is HTTPS with a host name, and verify the server through the app's local root or a verified pin, under [security standard rules 5.1 and 5.2][std]. Plain HTTP is only for a probe of the ops listener that rule 5.2 allows, which carries no credential. The app's HTTP port (5.2) is for browsers and a reverse proxy, never for this client.

Go's own transport treats a request that carries `Idempotency-Key` as replayable, and may resend it by itself when a reused connection fails, which is a resend no person chose. A fresh connection per attempt removes that resend. The certificate pool takes effect only when the request uses TLS, so the scheme check is what keeps a key off a plain connection. A client built this way looks like this:

```go
client := &http.Client{
	Timeout: 30 * time.Second,
	Transport: &http.Transport{
		TLSClientConfig:   &tls.Config{RootCAs: appRoot},
		DisableKeepAlives: true,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func send(client *http.Client, req *http.Request, token string) (*http.Response, error) {
	if req.URL.Scheme != "https" || req.URL.Hostname() == "" {
		return nil, errors.New("credentialed API requests require an HTTPS destination")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return client.Do(req)
}
```

`appRoot` is a pool holding only the app's local root. A transport with its own TLS configuration and `ForceAttemptHTTP2` unset speaks HTTP/1.1 only, and `DisableKeepAlives` gives each attempt its own connection. `Client.Timeout` also covers reading the body, so a timeout after `Do` returned a response is an answer cut short, never "no answer".

- Rests on: the [Idempotency-Key draft][idem], sections 2.1 (a Structured Fields string) and 2.2 (a unique key), [RFC 9110 section 9.2.2][rfc9110-idem], and Go's [`crypto/rand.Text`][randText], [`http.ErrUseLastResponse`][ErrUseLastResponse], [`Client.Timeout`][Client] and [`Transport`][Transport] `DisableKeepAlives` and `ForceAttemptHTTP2`.
- API: Go's standard library and [`httpwire.DecodeEnvelope`][DecodeEnvelope]. httpwire ships no Go client. httpwire refuses a key whose quoted string is not 22 to 255 base64url characters ([RFC 4648 section 5][rfc4648]; a UUID and `crypto/rand.Text` pass) with `idempotency_key_invalid` (400), and a key on a row that is not `Keyed` with `idempotency_key_unsupported` (400). [`httpwire.WireVersion`][WireVersion] is the `Wire-Version` value the client sends: the first 16 hex characters of the SHA-256 of the committed document's bytes. httpwire answers every write with `Wire-Version`, and refuses a write naming another one, or a keyed write naming none, with `wire_mismatch` (409).

### 10.3 Check the account and the client version

An editable browser view MUST be bound to the account that supplied its data. A browser client MUST send `Account-Expect` on every write, naming the account the view was bound to as the last answer's `Account-Hint` gave it. httpwire compares it with the principal before any effect, and answers `account_mismatch` (409) to a missing, malformed or unequal value on a session's write. On a mismatch the page drops the view and its pending writes and reloads who is signed in and its data. A row never declares `Account-Expect` among its own headers. A client with no session sends `Account-Expect: ""` on a row that sets a credential, which carries no account to bind, and a key client never sends the header at all.

On a table whose `ClientVersion` is set, a CLI or other client the app ships is held to the server's client floor instead: it sends its version in `Client-Version`, and a version below the floor answers `upgrade_required` with the one install line the server sets. A client someone else builds from the published document may send no `Client-Version`, so an app that has such clients MUST NOT make the header required.

A form left open while another person signs in on that browser would otherwise send its edit under the new account.

- API: httpwire's binder makes the account check from v1.0.0-dev.17: `Account-Expect`, `Account-Hint` and `account_mismatch` ([wire.md](wire.md)). [`Table.ClientVersion`][Table], [`httpwire.HeaderClientVersion`][HeaderClientVersion], [`httpwire.ClientFloor`][ClientFloor] and [`httpwire.WithClientFloor`][WithClientFloor]. On a table whose `ClientVersion` is set, a present `Client-Version` is always checked. `ClientFloor.Required` names the requests that must carry it, and a request it marks that omits the header answers `upgrade_required`. `ClientFloor.Message` is the install line every floor refusal carries, and `New` refuses an empty one.

## 11. A second API

A second API MUST be a second `httpwire.Table` with its own `Prefix` and its own committed document (1.2), built with its own `httpwire.New` and sharing the app's one catalog (3.3 above). A port that serves both APIs mounts each at what it claims, its `Prefix` with the paths under it and its `/.well-known/` rows' paths, and builds its writers' responder with `httpwire.ListenerResponder(catalog, product, second)`. That responder answers each refusal under the `Wire-Version` of the API claiming the request's decoded path once cleaned, else as sent, and a refusal no API claims through `catalog` with no `Wire-Version`. It panics when it is built if two APIs' claims meet, naming the path and the fix: one `Prefix` at or under the other's, an empty `Prefix` beside another API (an empty `Prefix` serves its listener alone), or one `/.well-known/` path. Its wire types live in that contract's own package (section 9). Its version token's major number is the app's own. The token travels in the handshake or in a header the table reads, and MUST NOT be a segment of the URL path. A second table's `Prefix` names what it serves (`/host`, `/admin`), or is empty when its listener serves that API alone. It never holds a version segment such as `/v1`, for the reason 1.3 gives. A second API MAY be served by another role of the same binary, over a connection that role dialled.

The upgrade to that connection is a row of the table, bound through httpwire's upgrade binding from the upgrade tag. httpwire admits the upgrade request through the client floor, the cross-origin check (which runs on the upgrade `GET` as on a write), the guard, `Account-Expect` and the key rate, and hands the handler the principal. The handler's WebSocket library owns the handshake, the `426` answer with the `Upgrade` header the answer requires, negotiation and the connection's end, shutdown included, since `http.Server.Shutdown` does not close upgraded connections. Until the upgrade tag the app serves no upgrade on a table.

A path segment would put two versions of one resource at two URLs, which breaks every link and stored URL at each major change.

- Rests on: [Zalando rules 113][z113] and [115][z115], no URL versioning. Google's [AIP-185][aip185] puts the major version in the path; this guide does not, because a second table's version travels in its handshake or header. [RFC 9110 section 15.5.22][rfc9110-426] for `426` and `Upgrade`. Go's [`Server.Shutdown`][ServerShutdown] and `RegisterOnShutdown` for upgraded connections.
- API: [`httpwire.Table`][Table] `Prefix`, [`httpwire.New`][New], [`httpwire.WithSchema`][WithSchema]. The upgrade binding has no API on this release.

## 12. Held requests

An app with `Held` rows, such as long polls, MUST pass `httpwire.WithHold` a hold that caps held requests per credential and in total, and refuses over the cap with `held_limit` (429). `httpwire.New` refuses such a table without one. An app with `Stream` rows MUST cap open streams per credential and in total. The guard counts open streams, refuses past the cap with `held_limit` and lists it in its `Codes`. httpwire counts no held requests and no streams itself. How held requests and upgraded connections end at shutdown is the app's composition root's, outside this guide.

Each held request and each open stream keeps a connection and a goroutine open, so one credential with no cap could take them all.

- API: [`Endpoint.Held`][Endpoint.Held] and [`httpwire.WithHold`][WithHold]. The hold is a function of the request that returns a release function or a refusal: it never writes, the binder writes its refusal, and httpwire calls the release once when the request ends. It counts per credential from `PrincipalOf(r.Context()).Credential()`. Only a `Held` row publishes `held_limit`; a `Stream` row's guard lists it in its `Codes`.

## 13. Testing

### 13.1 Keep a coverage table as data

Every feature or screen, and every CLI command of an app that ships a CLI, MUST map to an entry in a coverage table kept as data in the app's test. Each entry names its rows by table and row, the principals allowed, each exercised by at least one case, and the transport, and has at least one outside-in test that makes an allowed call and a relevant refusal. The transports, and the entry for a surface outside the tables (8.2), are those of [testing-coverage.md](testing-coverage.md), "The coverage table". The app's test MUST compare the entries with the app's own list of features, screens and commands, and with each table's `Endpoints`, so a second screen on an existing row needs its own entry.

A table kept as data lets a test fail when a feature has no case, which a list in prose cannot do.

- API: none for the check in this release. [`Table.Endpoints`][Table] holds the rows the check reads.

### 13.2 Drive the built binary from outside, and assert each answer

API tests MUST drive the app's built binary, built with the `noui` tag, one case per coverage entry. Each case exercises a principal its entry names over its transport, as [testing-coverage.md](testing-coverage.md), "Running the cases against the built binary", lists them, the HTTP port's cases included. Commands run with the app stopped are tested with the app stopped.

For each answer a case exercises, the test MUST assert its expected status, media type, required headers and body rule. A JSON body MUST be one complete value, with its required members present, its nullability, its enum or union membership and its bounds checked. A refusal MUST be checked against the envelope and the catalog: its status, `code` and, where the row lists reasons, `reason`. An empty, raw, redirect or stream answer is checked by its own contract.

The app's tests MUST NOT carry an OpenAPI interpreter of their own. CI's regenerate-and-diff holds the document to the table (1.2 above), and the generated decoders' regressions are wiregen's own tests. Decoding into the row's Go type with unknown fields refused is not enough on its own: Go's decoder leaves a missing member at its zero value, takes `null` into a scalar with no error, accepts any string for a string enum, and can decode the members of the wrong union variant.

The app's `TestMain` builds the binary and mints the credentials. An app with a CLI or hooks runs them against the built server. The socket table gets one real call over the socket, one refusal of a request with no verified peer, and a check that no socket row answers on the HTTPS port.

A test from outside meets the same router, checks and listener a client meets.

- Rests on: the [OpenAPI Responses Object][oasResponses], which declares each status's answer, and the forms Go's `encoding/json` writes and reads ([`json.Unmarshal`][jsonUnmarshal]) for what strict decoding does not check.
- API: none for the run against the built binary in this release. [`httpwiretest.Contract`][Contract] checks an in-process API's answers against its rows (13.3).

### 13.3 Run httpwire's checks on the app's table

The app's tests MUST run `httpwiretest.Contract` against each table and `httpwiretest.Sentinels` in each owner package.

They catch a row whose answers leave its shapes, and a sentinel with no code, before the binary is built.

An unkeyed write whose store commit is unknown answers `outcome_unknown` through its owner (2.3), and `Contract` passes it.

- API: [`httpwiretest.Contract`][Contract], [`httpwiretest.Sentinels`][Sentinels].

## Reviewer checklist

- Every route is a row of its contract's table, the product table in `internal/wirespec`, and no `GET` row changes state (1.1).
- Each row is named area, further segments, then verb, in lowercase snake case, a reserved verb has its shape, any other verb is a `GET` or `POST` custom method, and a custom method's path ends in its verb with `-` for `_` (1.1).
- wiregen generates from `httpwire.Derive`'s table, the product document is `docs/openapi.json` with its reference pages and each other table's document and reference beside it under their own names, the TypeScript client is in `web/src/api/`, CI regenerates the client and each document and fails on a difference, each `New` gets its own table's document through `WithSchema`, and no row declares `Headers` (1.2).
- The product table's prefix is `/api`, the version travels only in `Wire-Version`, a cacheable answer outside the tables that depends on it carries `Vary: Wire-Version`, the proxy passes the header through unchanged, `/healthz`, `/readyz` and `/metrics` stay outside the prefix on the ops listener, and remediation text names a path through the table's one `Prefix` constant, never as a literal (1.3).
- No handler opens a transaction or calls an upstream, and every adapter error is translated before it leaves the owner (2.1).
- A keyed write's replay record commits in the effect's transaction through `KeepAnswer` and is kept for the row's window across a restart, unless each row's own state refuses a resend after one, and the app passes its own store (2.2).
- A replay record is bound to the credential identity, row, key and request, each key and session is named by its id, never a secret, and httpwire binds its kind, a resend passes the guard, class and scope and expected-account checks before a replay, a kept answer is a receipt or a kept refusal, object access that must end inside the window ends by revoking the credential or its scope, and no `ShownOnce` row is keyed (2.4).
- An outside write whose repeat makes a second effect commits its intent before dispatch, never dispatches it twice, answers `outcome_unknown` on a keyed row or after an unknown store commit, or records an unresolved state on its own row or job when it cannot tell, and resumes from committed state after a restart (2.3).
- Each owner package declares its own codes, named `<area>_<condition>` with no app prefix, and imports neither `internal/wirespec` nor `internal/wire` (3.1).
- Each row lists the owners it reaches, a store outage reaches the wire through `Owners`, every 429 and retryable 503 the app's own code answers has its default wait in its catalog entry, and the tests check `Retry-After` on every 429 and retryable 503 the rows can answer (3.2). The app has one catalog, built in one `NewCatalog` call (3.3).
- Refusals are read with `DecodeEnvelope`, no client branches on `message`, a code that carries facts declares its detail type, and the web UI words each code itself (3.4, 3.5).
- Each write states what a repeat can change (4.1) and is safe by shape unless 4.3 keys it, and a job start is keyed as its kind declares (4.2, 4.3). A save under a revision compares `Call.IfMatch` in its transaction and answers `stale_version` (4.2).
- No client resends a write automatically beyond 10.2's one retry, and a "may have run" write is shown once (4.4).
- A start's client reads the job list, or the row that records the outcome, after an ambiguous answer (4.5).
- access's rows keep their resend classes (4.6).
- A further press on an object with an unresolved outside act answers `action_unresolved` (409) with `action_id` and `since` and sends nothing, and the web UI shows the act as in progress, never as an error (4.7).
- Each row declares its route kind; a whole-row person action sets `PersonOnly` and a `RecentAuth` form, a mixed row lists `PersonActions` and calls `RequirePerson`, and a person-only row says why (5.1).
- The app serves the HTTPS port and the HTTP port. Each trusted-proxy entry is one address only the proxy sends from, never a range or a gateway, and never loopback in an app that runs jobs or commands for a person; an entry equal to the app's default gateway, compared unmapped, is refused at each save, and at start or after an interface change makes the whole setting broken, so no proxy is trusted. On the HTTP port a credential counts only from a trusted peer with one `X-Forwarded-Proto: https` field, save a protocol surface's own credential from a direct private or loopback peer (8.2), any other credential is refused, a `GET` or `HEAD` from a direct peer with no body, no `Authorization`, none of the app's cookies and no credential query parameter is redirected with 308 to the matched authority-list entry at the HTTPS port, a request from a trusted peer that counts as plain gets 400 naming the `X-Forwarded-Proto` fix, no answer to a plain request carries HSTS, a plain write gets 403 `auth_https_required`, every other request is refused, and the app's documentation describes both proxy setups and the break-glass fingerprint check (5.2).
- A third party's return, other than access's sign-on callback, is a `Public` `GET` landing plus a same-origin `POST` (5.3).
- Each port's `GateConfig.CredentialNames` holds `table.CredentialNames()` of every table it serves, merged with the app's own names, so the gates check for cross-origin every write carrying one of those cookies, and every write of a port whose names set `EveryWrite` (5.4).
- The app's guard implements `RefusalAuditor` and records every 403 it is handed (5.5).
- Host-only acts are rows of a socket table, account verbs run as `account.OutOfBand`, the socket API is built before `Listen`, served through `httpserver.Run` with `ownersock.ConnContext` and finite timeouts, kept private, and refuses a request with no verified peer (6.1, 6.2).
- No row writes a reconciler's object, and secret responses follow the standard (7).
- Everything the UI does is a row with its real principal, the only surfaces outside the tables are those 8.1 lists, and each offline command says why it is offline (8.1).
- A surface whose wire an outside protocol fixes sits on the product listener behind the API's ingress controls, takes only its own credential, sets its two headers and pins its bad-credential answer (8.2).
- Wire types are in `internal/wire`, owners and rows are assembled in `internal/wirespec`, a second table's types are in its own package, and every JSON member and query parameter is snake_case (9).
- The CLI is hand-written and decodes errors with `DecodeEnvelope` (10.1).
- A Go client of keyed writes follows the nine steps of 10.2, sends `Wire-Version`, checks the HTTPS destination before attaching a credential, and retries at most once before any answer.
- An editable browser view is bound to its account and sends `Account-Expect` on every write, a no-session client sends `Account-Expect: ""` on a credential-setting row and a key client sends none, on a table whose `ClientVersion` is set the CLI and other clients the app ships send their version in `Client-Version`, and an app with clients it does not ship never requires that header (10.3).
- A second API is a second table with its own document, its `Prefix` names what it serves (`/host`, `/admin`) or is empty when its listener serves it alone, its version is never a path segment, a fixed `/v1` included, and an upgrade is a row whose handler owns its handshake, `426` and shutdown (11).
- An app with `Held` rows caps them per credential and in total through `WithHold`, and an app with `Stream` rows caps open streams per credential and in total, in its guard (12).
- The coverage table covers every feature, screen, CLI command and endpoint by table and row, with every allowed principal exercised (13.1).
- The tests drive the built binary with each entry's principal and transport and assert each answer's status, media type, headers and body rule, and offline commands run with the app stopped (13.2).
- The tests run `Contract` on each table and `Sentinels` in each owner package (13.3).

[std]: https://github.com/cplieger/access/blob/446302f/docs/app-security-standard.md
[jobs]: https://github.com/cplieger/go/blob/dev/scheduler/docs/app-jobs.md
[store]: https://github.com/cplieger/bolttable/blob/dev/docs/app-store.md
[upstreams]: https://github.com/cplieger/go/blob/dev/callgate/docs/app-upstreams.md
[rfc4648]: https://www.rfc-editor.org/rfc/rfc4648#section-5
[torznab]: https://torznab.github.io/spec-1.3-draft/torznab/Specification-v1.3.html
[newznab]: https://torznab.github.io/spec-1.3-draft/external/newznab/api.html
[rfc8174]: https://www.rfc-editor.org/rfc/rfc8174
[rfc9110-safe]: https://www.rfc-editor.org/rfc/rfc9110#section-9.2.1
[rfc9110-idem]: https://www.rfc-editor.org/rfc/rfc9110#section-9.2.2
[rfc9110-ra]: https://www.rfc-editor.org/rfc/rfc9110#section-10.2.3
[rfc9110-409]: https://www.rfc-editor.org/rfc/rfc9110#section-15.5.10
[rfc9110-412]: https://www.rfc-editor.org/rfc/rfc9110#section-15.5.13
[rfc9110-426]: https://www.rfc-editor.org/rfc/rfc9110#section-15.5.22
[rfc9110-vary]: https://www.rfc-editor.org/rfc/rfc9110#section-12.5.5
[rfc9110-host]: https://www.rfc-editor.org/rfc/rfc9110#section-7.2
[rfc7239]: https://www.rfc-editor.org/rfc/rfc7239#section-8.1
[mdn-xfp]: https://developer.mozilla.org/en-US/docs/Web/HTTP/Reference/Headers/X-Forwarded-Proto
[rfc6585]: https://www.rfc-editor.org/rfc/rfc6585#section-3
[rfc9457]: https://www.rfc-editor.org/rfc/rfc9457
[idem]: https://datatracker.ietf.org/doc/html/draft-ietf-httpapi-idempotency-key-header-09
[oasResponses]: https://spec.openapis.org/oas/v3.1.1.html#responses-object
[aip133]: https://google.aip.dev/133
[aip136]: https://google.aip.dev/136
[aip155]: https://google.aip.dev/155
[aip185]: https://google.aip.dev/185
[aip193]: https://google.aip.dev/193
[z100]: https://opensource.zalando.com/restful-api-guidelines/#100
[z101]: https://opensource.zalando.com/restful-api-guidelines/#101
[z113]: https://opensource.zalando.com/restful-api-guidelines/#113
[z115]: https://opensource.zalando.com/restful-api-guidelines/#115
[z118]: https://opensource.zalando.com/restful-api-guidelines/#118
[z129]: https://opensource.zalando.com/restful-api-guidelines/#129
[z130]: https://opensource.zalando.com/restful-api-guidelines/#130
[z132]: https://opensource.zalando.com/restful-api-guidelines/#132
[z151]: https://opensource.zalando.com/restful-api-guidelines/#151
[z192]: https://opensource.zalando.com/restful-api-guidelines/#192
[z229]: https://opensource.zalando.com/restful-api-guidelines/#229
[z230]: https://opensource.zalando.com/restful-api-guidelines/#230
[z231]: https://opensource.zalando.com/restful-api-guidelines/#231
[stripe]: https://docs.stripe.com/api/idempotent_requests
[golayout]: https://go.dev/doc/modules/layout
[jsonUnmarshal]: https://pkg.go.dev/encoding/json#Unmarshal
[randText]: https://pkg.go.dev/crypto/rand#Text
[ErrUseLastResponse]: https://pkg.go.dev/net/http#ErrUseLastResponse
[Client]: https://pkg.go.dev/net/http#Client
[Transport]: https://pkg.go.dev/net/http#Transport
[ServerShutdown]: https://pkg.go.dev/net/http#Server.Shutdown
[Table]: https://pkg.go.dev/github.com/cplieger/go/httpwire#Table
[Table.Window]: https://pkg.go.dev/github.com/cplieger/go/httpwire#Table.Window
[Endpoint]: https://pkg.go.dev/github.com/cplieger/go/httpwire#Endpoint
[Area]: https://pkg.go.dev/github.com/cplieger/go/httpwire#Area
[Endpoint.Window]: https://pkg.go.dev/github.com/cplieger/go/httpwire#Endpoint.Window
[Endpoint.Owners]: https://pkg.go.dev/github.com/cplieger/go/httpwire#Endpoint.Owners
[Endpoint.Codes]: https://pkg.go.dev/github.com/cplieger/go/httpwire#Endpoint.Codes
[Endpoint.IfMatch]: https://pkg.go.dev/github.com/cplieger/go/httpwire#Endpoint.IfMatch
[Endpoint.Keyed]: https://pkg.go.dev/github.com/cplieger/go/httpwire#Endpoint.Keyed
[Endpoint.Held]: https://pkg.go.dev/github.com/cplieger/go/httpwire#Endpoint.Held
[Endpoint.ShownOnce]: https://pkg.go.dev/github.com/cplieger/go/httpwire#Endpoint.ShownOnce
[Endpoint.PersonActions]: https://pkg.go.dev/github.com/cplieger/go/httpwire#Endpoint.PersonActions
[New]: https://pkg.go.dev/github.com/cplieger/go/httpwire#New
[Derive]: https://pkg.go.dev/github.com/cplieger/go/httpwire#Derive
[WithSchema]: https://pkg.go.dev/github.com/cplieger/go/httpwire#WithSchema
[Bind]: https://pkg.go.dev/github.com/cplieger/go/httpwire#Bind
[BindProducer]: https://pkg.go.dev/github.com/cplieger/go/httpwire#BindProducer
[BindStream]: https://pkg.go.dev/github.com/cplieger/go/httpwire#BindStream
[Handler]: https://pkg.go.dev/github.com/cplieger/go/httpwire#Handler
[Call]: https://pkg.go.dev/github.com/cplieger/go/httpwire#Call
[Owner]: https://pkg.go.dev/github.com/cplieger/go/httpwire#Owner
[OwnerCode]: https://pkg.go.dev/github.com/cplieger/go/httpwire#OwnerCode
[HeaderPassive]: https://pkg.go.dev/github.com/cplieger/go/httpwire#HeaderPassive
[Union]: https://pkg.go.dev/github.com/cplieger/go/httpwire#Union
[Error]: https://pkg.go.dev/github.com/cplieger/go/httpwire#Error
[Catalog]: https://pkg.go.dev/github.com/cplieger/go/httpwire#Catalog
[AdapterUse]: https://pkg.go.dev/github.com/cplieger/go/httpwire#AdapterUse
[NewCatalog]: https://pkg.go.dev/github.com/cplieger/go/httpwire#NewCatalog
[PlainSpecs]: https://pkg.go.dev/github.com/cplieger/go/httpwire#PlainSpecs
[Spec]: https://pkg.go.dev/github.com/cplieger/go/httpwire#Spec
[WriteError]: https://pkg.go.dev/github.com/cplieger/go/httpwire#Catalog.WriteError
[Envelope]: https://pkg.go.dev/github.com/cplieger/go/httpwire#Envelope
[DecodeEnvelope]: https://pkg.go.dev/github.com/cplieger/go/httpwire#DecodeEnvelope
[WireVersion]: https://pkg.go.dev/github.com/cplieger/go/httpwire#WireVersion
[PolicyOf]: https://pkg.go.dev/github.com/cplieger/go/httpwire#PolicyOf
[KeepAnswer]: https://pkg.go.dev/github.com/cplieger/go/httpwire#KeepAnswer
[IdempotencyStore]: https://pkg.go.dev/github.com/cplieger/go/httpwire#IdempotencyStore
[WithIdempotency]: https://pkg.go.dev/github.com/cplieger/go/httpwire#WithIdempotency
[Access]: https://pkg.go.dev/github.com/cplieger/go/httpwire#Access
[Class]: https://pkg.go.dev/github.com/cplieger/go/httpwire#Class
[Guard]: https://pkg.go.dev/github.com/cplieger/go/httpwire#Guard
[PersonGuard]: https://pkg.go.dev/github.com/cplieger/go/httpwire#PersonGuard
[RefusalAuditor]: https://pkg.go.dev/github.com/cplieger/go/httpwire#RefusalAuditor
[Principal]: https://pkg.go.dev/github.com/cplieger/go/httpwire#Principal
[PrincipalOf]: https://pkg.go.dev/github.com/cplieger/go/httpwire#PrincipalOf
[RequirePerson]: https://pkg.go.dev/github.com/cplieger/go/httpwire#RequirePerson
[ClientFloor]: https://pkg.go.dev/github.com/cplieger/go/httpwire#ClientFloor
[HeaderClientVersion]: https://pkg.go.dev/github.com/cplieger/go/httpwire#HeaderClientVersion
[WithClientFloor]: https://pkg.go.dev/github.com/cplieger/go/httpwire#WithClientFloor
[WithHold]: https://pkg.go.dev/github.com/cplieger/go/httpwire#WithHold
[Contract]: https://pkg.go.dev/github.com/cplieger/go/httpwire/httpwiretest#Contract
[Sentinels]: https://pkg.go.dev/github.com/cplieger/go/httpwire/httpwiretest#Sentinels
[httpserverNew]: https://pkg.go.dev/github.com/cplieger/go/httpserver/v3#New
[ResolveClient]: https://pkg.go.dev/github.com/cplieger/go/httpserver/v3#ResolveClient
[ClientResolution]: https://pkg.go.dev/github.com/cplieger/go/httpserver/v3#ClientResolution
[SecurityHeaders]: https://pkg.go.dev/github.com/cplieger/go/httpserver/v3#SecurityHeaders
[HTTPSGate]: https://pkg.go.dev/github.com/cplieger/go/httpserver/v3#HTTPSGate
[HTTPGate]: https://pkg.go.dev/github.com/cplieger/go/httpserver/v3#HTTPGate
[GateConfig]: https://pkg.go.dev/github.com/cplieger/go/httpserver/v3#GateConfig
[CredentialNames]: https://pkg.go.dev/github.com/cplieger/go/httpwire#Table.CredentialNames
[listener]: ../../httpserver/docs/listener.md
[httpserverRun]: https://pkg.go.dev/github.com/cplieger/go/httpserver/v3#Run
[WithTeardown]: https://pkg.go.dev/github.com/cplieger/go/httpserver/v3#WithTeardown
[Registry]: https://pkg.go.dev/github.com/cplieger/go/wiregen/v3#Registry
[Generate]: https://pkg.go.dev/github.com/cplieger/go/wiregen/v3#Registry.Generate
[WithTSDir]: https://pkg.go.dev/github.com/cplieger/go/wiregen/v3#WithTSDir
[WithOpenAPIFiles]: https://pkg.go.dev/github.com/cplieger/go/wiregen/v3#WithOpenAPIFiles
[Listen]: https://pkg.go.dev/github.com/cplieger/go/ownersock#Listen
[ConnContext]: https://pkg.go.dev/github.com/cplieger/go/ownersock#ConnContext
[Peer]: https://pkg.go.dev/github.com/cplieger/go/ownersock#Peer
[OutOfBand]: https://pkg.go.dev/github.com/cplieger/access/account#OutOfBand
[RotateAPIKey]: https://pkg.go.dev/github.com/cplieger/access/account#Service.RotateAPIKey
