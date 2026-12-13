# Testing an API

This page covers the `httpwiretest` package and the TypeScript fixtures, for anyone writing tests of an httpwire API or of a client that calls one.

## Contract

`httpwiretest.Contract(t, api, cases)` serves each `Case` through the API and fails the test, naming the row, on any answer outside the row's declared shapes:

- a success status the row does not declare;
- a body that is not one strict JSON value (UTF-8 text with no unpaired surrogate escape, naming no member twice), does not decode strictly into the status's `Response` type (a required member missing, `null` where Go holds no nil, a value of another JSON type), or breaks its bound, `Values` or `Cases` methods; a member the type lacks passes, since an answer is open;
- a `Raw` answer of a media type outside the row's `ContentTypes`;
- on a `List` row, a page that breaks a rule of [the wire's pages](wire.md#pages), holds more items than the request's `limit` (50 when absent), or names a `next_cursor` with no items;
- on a `Conditional` row, a 200 with no `ETag` or one that is no entity-tag, and a resend of the case naming that `ETag` in `If-None-Match` that does not answer 304, and a 304 whose request's `If-None-Match` does not match, by weak comparison, the `ETag` the request answers without it, and a 304 missing or changing the `ETag`, `Cache-Control`, `Vary` or `Expires` that 200 sends; on any row, a 304 with a body, a 304 to a request with no `If-None-Match`, and a 304 on a row that is not `Conditional`;
- an error that is not an envelope of a code in the row's union, at the catalog's status, or whose detail does not decode strictly into its code's `Detail` type or breaks its bounds;
- a refusal whose `request_id` is missing or not a valid request id;

Contract never compares a refusal's `request_id` with its `X-Request-Id`, because a replayed answer keeps the first request's `request_id` ([wire.md](wire.md)). Which answers replay, and for whom, is the server's rule ([binder.md](binder.md)).

Each case's request carries its own principal, built by the test. A HEAD answer's body is not read. A case naming no row, a `Stream` row, or a request the API routes to another row fails, so a case always tests the row it names.

`WithSameShape(SameShape{A, B})` serves every case of a read row with `Changes` and no `Personal` mark as both principals, two of one shape that own different records in the fixture store. It fails the row when the guard, which must implement `httpwire.ShapeGuard`, gives the two principals two shapes, refuses either of them, or their answers differ as JSON values, cursors left out. Every such row then needs a case. A read whose rows differ per principal is marked `Personal`, and this check finds the one that is not.

## AccessMatrix

`httpwiretest.AccessMatrix(t, table, guard, creds, options...)` holds an app's guard to every row's `Access`. It builds an API of the table with the guard and options, every row bound to a stub, and serves each row once per `Credential` over HTTPS, with each path wildcard filled. Each credential is a `Kind` and an `Apply` that adds it to a request: `None`, `Session` (a session past its recent-authentication window, with the `Scopes` its role grants), `SessionStepUp` (a session that stepped up recently by a code only, with its role's `Scopes`), `SessionRecent` (a session that signed in in full recently, with its role's `Scopes`), `Key` (with the `Scopes` it passes) or `KeyInvalid` (a revoked or expired key). It fails the test, naming the row and the credential, wherever the answer is not the one the row's `Access` gives:

| Credential | Answer |
| --- | --- |
| any, on a `Public` row | the row runs, as an anonymous principal |
| `None` | `auth_required` |
| `KeyInvalid` | `auth_key_invalid` |
| `Key` on a `PersonOnly` row | `person_required` |
| `Key` on a `Session` row | `auth_session_required` |
| `Key` without the row's `Scope` | `auth_scope_required`, with `error="insufficient_scope"` in `WWW-Authenticate` |
| any session on a `Key` row | `auth_key_required` |
| any session without the `Scope` of a `Scoped` row or a `PersonOnly` `Session` row | `auth_forbidden` |
| `Session` on a `RecentStepUp` row, and `Session` or `SessionStepUp` on a `RecentFullSignIn` row | `auth_recent_auth_required` |
| any other | the guard admits it as the credential's principal (a session or a key holding exactly its scopes), and the binder does not refuse that account; a refusal of the bodiless request itself passes |

Each refusal must come at the catalog's status, and a 401 must carry `WWW-Authenticate`. A row's `Scope` is checked only where the row names one, a session's before its step-up, and `RecentAuth` steps up sessions only. The guard must implement `httpwire.ShapeGuard`, whose `Shape` names each admitted principal, and a table `New` refuses fails at once. The package's own test serves ten: no credential, a session, a session that stepped up by a code and a session that signed in in full recently, each of whose role grants every scope, a session whose role grants none, keys holding `read`, `read` and `operate`, and every scope, a key of a scope no row names, and a revoked key. A credential's `Scopes` list every scope it passes, those its scopes imply included.

## Sentinels

`httpwiretest.Sentinels(t, owner)` runs in the owner package's own test. It fails unless the exported `Err*` variables the package declares, in its non-test files for this build, are exactly the keys of `owner.Sentinels`, and unless the owner passes every owner check `New` makes but the catalog's. So a new sentinel with no code, or one named in `Outside` without a reason, fails where it is added.

## The TypeScript fixtures

The `@cplieger/httpwire/testing` entry holds what a client's tests need, described in [web/README.md](../web/README.md):

- `ENVELOPE_FIXTURES`, the envelopes both decoders accept or refuse;
- `PAGE_FIXTURES`, three page tables with the answer `httpserver.PageMatcher` gives for each path, which a client-side router is held to;
- `TRANSPORT_FIXTURE` and `serveTransportCase`, which serve each case's exchanges so a transport can be called with the case's spec and its requests and result compared;
- `createFakeServer`, which answers a generated endpoint list by the rules `Contract` checks.

The envelope and page fixtures are written by the Go tests that pin them, `TestEnvelopeFixtures` and `TestPageFixtures`, and `UPDATE_GOLDEN=1 go test . -run <test>` regenerates one; a mismatch names that command. The transport fixture's one hand-written source is `web/testdata/transport.json`: a case carrying `params`, a list of `{ "name", "patch" }`, stands for one case per entry, named `<case> (<name>)`, its `patch` merged over the case as an RFC 7396 merge patch. The Go suite reads the expanded cases, and `TestTransportFixtureModule` writes them to `web/src/testing/transport-cases.ts`, which `TRANSPORT_FIXTURE` is built from (`UPDATE_GOLDEN=1 go test . -run TestTransportFixtureModule` after an edit).
