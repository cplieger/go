# Testing an API

This page covers the `httpwiretest` package and the TypeScript fixtures, for anyone writing tests of an httpwire API or of a client that calls one.

## Contract

`httpwiretest.Contract(t, api, cases)` serves each `Case` through the API and fails the test, naming the row, on any answer outside the row's declared shapes:

- a success status the row does not declare;
- a body that is not one strict JSON value (UTF-8 text with no unpaired surrogate escape, naming no member twice), is not the form `encoding/json` writes for the status's `Response` type (a required member missing, `null` where Go holds no nil, a value of another JSON type), or breaks its bound, `Values` or `Cases` methods; a member the type lacks passes, since an answer is open, and no reading method of the type runs: a form a type's own JSON method writes is held to the JSON grammar, and a text form to a JSON string within its bounds and `Values`, a list that declares `Open` aside ([binder.md](binder.md));
- a `Raw` answer of a media type outside the row's `ContentTypes`, read from the header its status went out with, so a producer whose type only `net/http`'s sniffing of the body would give fails: set the type before the status;
- a `Redirect` answer whose `Location` is not one nonempty value, under any spelling;
- on a `List` row, a page that breaks a rule of [Pages](concepts/paging.md);
- on a `Conditional` row, a 200 with no `ETag`, more than one value, or one that is no entity-tag, a 200 to a case whose own `If-None-Match` matches that `ETag`, and a resend of the case naming that `ETag` in `If-None-Match` that does not answer 304, and a 304 whose request's `If-None-Match` does not match, by weak comparison, the `ETag` the request answers without it, and a 304 missing or changing the `ETag`, `Cache-Control`, `Vary` or `Expires` that 200 sends; on any row, a 304 with a body, a 304 to a request with no `If-None-Match`, and a 304 on a row that is not `Conditional`;
- an error that is not an envelope of a code in the row's union, at the catalog's status, or whose detail does not decode strictly into its code's `Detail` type or breaks its bounds;
- a refusal whose `request_id` is missing or not a valid request id.

Contract never compares a refusal's `request_id` with its `X-Request-Id`, because a replayed answer keeps the first request's `request_id` ([wire.md](wire.md)). Which answers replay, and for whom, is the server's rule ([binder.md](binder.md)).

Each case's request carries its own principal, built by the test. On a table whose `Table.CredentialNames` names a credential, a write case whose request carries no gate mark covering the table's credential names fails before it is served, since the binder would answer it `internal_not_run` with no handler run: build it under `httpserver.WithTestAuthorityCovering(ctx, host, table.CredentialNames())`, a gate whose check covers the table's credential names. A HEAD answer's body is not read. A case naming no row, a `Stream` row, or a request the API routes to another row fails, so a case always tests the row it names.

### Every call is tried

Without this option, a row that has no case passes unseen. `WithEveryRow(leftOut)` fails for each row of the table whose handler no case ran, the rows that a library brings with it included. A row whose cases are all refused counts as not tried. Name a row that another test tries, with the reason:

```go
httpwiretest.Contract(t, api, cases, httpwiretest.WithEveryRow(map[string]string{
	"events.live": "a stream, in TestEvents",
}))
```

`Contract` takes no case for a `Stream` or a `Socket` row, so those are always named. A name that the table does not have, a name with no reason, and a name that a case ran fail as well. With nothing to leave out, pass `nil`.

### A refused request does nothing

Set `Refused` on a `Case` whose request must be refused before your handler runs. Examples are a request with no sign-in, one with a key that lacks the right, and one with a name that is too long. The case fails when the row's handler ran, when the request passed, and when the server failed instead. Give each row that writes one such case for each way it refuses:

```go
httpwiretest.Contract(t, api, []httpwiretest.Case{
	{Row: "notes.add", Request: addNote("a reader's key"), Refused: true},
	{Row: "notes.add", Request: addNote("the writer's key")},
}, httpwiretest.WithSecrets(log.String, password))
```

A refusal that your handler decides, as for a note that is not there, is a case without `Refused`. A row that an adapter admits itself takes no `Refused` case, since the adapter's handler decides and always runs.

### A secret shows nowhere

`WithSecrets(logs, secrets...)` proves that no refusal and no log line shows a secret. Put made-up secrets into the requests of your cases and into your test's store, for example a password and the key of another service. `logs` answers all that the app has logged so far. Give the app a logger that writes to a buffer, and pass the buffer's `String`.

A case fails where a secret stands in a refusal, its fields and detail included, in a success of a row that is neither `ShownOnce` nor `Raw`, or in a line logged while the case ran. The case of a `Keyed` row is served twice, so the answer that was kept for a repeat is read too. A secret is at least eight letters, digits, `-` or `_`, because an answer writes any other character in several ways.

### Two people, one shape

`WithSameShape(SameShape{A, B})` serves every case of a read row with `Changes` and no `Personal` mark as both principals, two of one shape that own different records in the fixture store. It fails the row when the guard, which must implement `httpwire.ShapeGuard`, gives the two principals two shapes, refuses either of them, or their answers differ as JSON values, cursors left out. Every such row then needs a case. A read whose rows differ per principal is marked `Personal`, and this check finds the one that is not.

## AccessMatrix

`httpwiretest.AccessMatrix(t, table, guard, creds, expect, options...)` holds an app's guard to its own policy on every row. It builds an API of the table with the guard and options, every row bound to a stub, and serves each row once per `Credential` over HTTPS, with each path wildcard filled. Each request is marked as passed by httpserver's gate checking the table's credential names, with `httpserver.WithTestAuthorityCovering`, so a write of a table whose `Table.CredentialNames` names a credential reaches the guard. A matrix over many key rows spends the key rate limiter's burst, so pass `AccessMatrix` a `WithKeyRate` sized for the run. Each credential is a `Kind` and an `Apply` that adds it to a request: `None`, `Session` (a session past its recent-authentication window, with the `Scopes` its role grants), `SessionStepUp` (a session that stepped up recently by a code only, with its role's `Scopes`), `SessionRecent` (a session that signed in in full recently, with its role's `Scopes`), `Key` (with the `Scopes` it passes), `KeyInvalid` (a revoked or expired key) or `SessionInvalid` (a revoked or expired session). Give one credential for the expired session and one for the revoked one, and the same for keys. A credential's `Scopes` list every scope it passes, those its scopes imply included.

`expect` is an `httpwiretest.Expect`, `func(row *httpwire.Endpoint, c Credential) errcode.Code`: the code the guard refuses `c` with on `row`, the derived row with its `Access` and `PersonActions`, or `""` where it admits `c`. The guard's owner writes it from the guard's own policy and ships it beside the guard, so the matrix copies no guard's codes. It refuses `None`, `KeyInvalid` and `SessionInvalid` on every row that is not `Public`, since the matrix has no principal to hold such an admission to. The matrix fails the test, naming the row and the credential:

- where `expect` gives a code and the answer is not that code at the catalog's status, whether the guard refused it in `Admit` or in its `PersonGuard`'s `Person`, as a step-up is. An answer the binder or the row gives after the guard admitted it fails. So does a 401 with no challenge, or one `Person` returns, since only `Admit` answers a 401 ([Answers and errors](binder.md#answers-and-errors));
- where `expect` admits `None`, `KeyInvalid` or `SessionInvalid` on a row that is not `Public`;
- where `expect` gives a code only the binder answers, one `New` refuses a guard declaring ([The order on every row](binder.md#the-order-on-every-row), step 2), such as `internal_not_run`, `bad_body` or `account_mismatch`, the binder's `Account-Expect` check after admission;
- where `expect` admits the credential and the guard does not admit it as the credential's principal (anonymous on a `Public` row, else a session or a key holding exactly its scopes, with a `Shape` that names the admitted principal's own kind), or the binder then refuses that principal with `internal_not_run` or `account_mismatch`, or the guard's `Person` refuses it. A refusal of the bodiless request itself passes.

The guard must implement `httpwire.ShapeGuard`, whose `Shape` names each admitted principal. A table `New` refuses, or a nil `expect`, fails at once.

## AccessEnded

`AccessMatrix` binds every row to a stub. `httpwiretest.AccessEnded(t, api, cases, end)` takes the API that your app builds, with your own handlers and store, and proves that a sign-in that ended opens nothing. Each case is a request that its sign-in may make, and `end` ends the sign-in:

```go
httpwiretest.AccessEnded(t, api, cases, func() { sessions.Revoke(session) })
```

Call it once for each way a sign-in ends in your app: a session that is signed out, one that expires, and a key that is revoked. It serves every case, calls `end`, and asks again for all that an app could answer without looking the sign-in up:

- the same request, which reads the kept answer on a `Keyed` row and downloads once more on a `Raw` one;
- the next page of a `List` row, by the cursor that the first page gave;
- the 304 of a `Conditional` row, by the `ETag` that the first answer gave.

It fails the test where one of these is not refused with a code of `Guard.Codes`, and where a handler ran. That finds a guard that remembers whom it admitted. A case of a `List` row needs a next page, so give it a small `limit`. On a row that an adapter admits itself, any answer from 400 to 499 passes.

## AccessDocument

A program chooses its credential by your API's document. `httpwiretest.AccessDocument(t, api, creds)` proves that the document states what the guard asks for. `creds` are the credentials of `AccessMatrix`, best one of each kind, and keys that lack a scope your rows name. For each row and credential it compares the guard's decision with `x-access` and `security` in the document that `WithSchema` gave the API. It fails the test, naming the row and the credential:

- where the document lets a credential in that the guard refuses, or the other way round;
- where the guard admits by a scheme that the row's `security` does not name, or names only with a scope that the credential lacks;
- where the document states no `x-access` for a row, so it was not generated from this table.

It asks your guard alone, so no handler of your app runs. `AccessMatrix`, `AccessEnded` and the `Refused` cases of `Contract` prove what the API answers. The rows of an adapter that admits them itself are left out.

## AccessReads

A write with `If-Match` sends the tag that the read at its path answered. `httpwiretest.AccessReads(t, api)` proves that your table lets an API key with the one right for the write make that read too. It fails the test, naming both rows:

- where the write's `Scope` alone does not open the read. Name it in `Or` of the read's `Access`;
- where the write takes API keys and the read takes none.

It does not ask your guard: give `AccessMatrix` a key with this right alone for that. It looks at no write that is for persons. A write whose tag comes from another path, such as from a list, needs a case of your own: a key with this one right reads, takes the tag and saves.

## Sentinels

`httpwiretest.Sentinels(t, owner)` runs in the owner package's own test. It fails unless the exported `Err*` variables and error types the package declares ([`Sentinels`](https://pkg.go.dev/github.com/cplieger/go/httpwire/httpwiretest#Sentinels) says which types count), in its non-test files for this build, are exactly the keys of `owner.Sentinels` and `owner.Types`, and unless the owner passes every owner check `Derive` makes but the catalog's. So a new sentinel or error type with no code, or one named in `Outside` or `Through` without a reason, fails where it is added.

## Offers

`Contract` opens no socket: give it a case for the socket's check. `AccessMatrix` serves both. Test the function that takes the connection against a real server (`httptest.NewServer`).

`httpwiretest.Offers(t, api, pull.Offers, request)` calls each call that an answer says is blocked, and fails the test when the call answers another code, reason or detail, or none. `request` builds the request for a call by its name, on the same thing in the same state. It finds a check that stands in the call and not in the rule ([What can be done with a thing now](binder.md#what-can-be-done-with-a-thing-now)). An open offer is not called, since its call would act: test that it works in the call's own test. An offer that was left out for a wrong code is not in the answer, so this check cannot see it: let your tests fail on a log line at ERROR. `Contract` fails a success answer that leaves out offers nobody filled, those of a list only for a case that asks for them with `offers=true`.

## Rule and Check

`httpwiretest.Rule(t, stored, sent, rule)` holds [a rule of a form](binder.md#what-a-form-learns-before-it-is-sent) to what its findings say they rest on. It runs the rule on `sent`, and again with one field at a time as it is stored. A finding that names fields and goes, or comes, with a field it does not name fails the test: after a change of that field it would pass as a mere warning. The rule also runs with every field empty, as it does in a check, and a rule that names a field the body does not have fails the test.

`httpwiretest.Check(t, api, save)` sends one request to the check and then to the save, and fails when the two do not refuse the same fields with the same codes. Use one request for each finding, and one that lands.

## Resend

`httpwiretest.Resend(t, rewrite)` plays the client that saved something and got no answer ([Sending a write again](concepts/resend.md)). A `Rewrite` names the write, another write to the same thing, another caller who may do both, the reads that show everything the write saves, and how the app starts. The test runs it for each row whose `x-resend` is `tag` or `key`. Under a tag that is a `PUT` or a `DELETE` with `If-Match` that takes JSON or no body, is neither `Public` nor `ShownOnce`, and signs nobody in or out. It sends about a hundred requests as one caller in a moment, so give a limit of requests that the app sets room for them, as for `AccessMatrix`. It fails the test where a repeat does more than the first sending or gets no success:

- sent again at once, after a restart, and four times at the same moment;
- sent again after another row wrote what the save writes beside the tagged thing (`Beside`): that write stays;

and where a write that is no repeat passes for one, or a tag cannot tell:

- the same tag with other content, or from another caller, who gets one answer whether they guess the content or not;
- the first write once more after the caller's own change, after another caller's, and after the content was changed back;
- a save that lands and leaves the tag as it was, and a tag that the thing had before;
- a repeat after the caller lost the right to the thing (`Revoke`).

A write under a key it sends four times at the same moment, again, and after a restart, and wants one effect and one answer. The key with other content has to answer `idempotency_key_reused`, and from another caller `idempotency_credential_changed`. `Reads` have to show the effect, such as the list that a new entry stands in. That finds an app that keeps its answers in memory alone.

A `DELETE` sent again answers the row's `Gone`, and never removes a new thing that has the old one's place (`Remake`).

## The TypeScript fixtures

The `@cplieger/httpwire/testing` entry holds what a client's tests need, described in [web/README.md](../web/README.md):

- `ENVELOPE_FIXTURES`, the envelopes both decoders accept or refuse;
- `PAGE_FIXTURES`, three page tables with the answer a listener gives for each path, which a client-side router is held to: the gates' 400 `non_canonical_path` (`refused`) for a path `httpserver.CanonicalPaths` refuses, else the match `httpserver.PageMatcher` gives;
- `TRANSPORT_FIXTURE` and `serveTransportCase`, which serve each case's exchanges so a transport can be called with the case's spec and its requests and result compared;
- `RESEND_CASES`, each a write whose answer may be lost, what every sending of it gets back, and how it ends: saved, refused, or shown as "may have run", after how many sendings ([Sending a write again](concepts/resend.md));
- `createFakeServer`, which answers a generated endpoint list by the rules `Contract` checks.

The envelope and page fixtures are written by the Go tests that pin them, `TestEnvelopeFixtures` and `TestPageFixtures`, and `UPDATE_GOLDEN=1 go test . -run <test>` regenerates one; a mismatch names that command. The transport fixture's one hand-written source is `web/testdata/transport.json`: a case carrying `params`, a list of `{ "name", "patch" }`, stands for one case per entry, named `<case> (<name>)`, its `patch` merged over the case as an RFC 7396 merge patch. The Go suite reads the expanded cases, and `TestTransportFixtureModule` writes them to `web/src/testing/transport-cases.ts`, which `TRANSPORT_FIXTURE` is built from (`UPDATE_GOLDEN=1 go test . -run TestTransportFixtureModule` after an edit).
