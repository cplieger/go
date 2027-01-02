# Migrating

This page lists, newest first, the steps each change to httpwire asks of you. To see the steps between two pins, run `git diff httpwire/v1.0.0-dev.<old>..httpwire/v1.0.0-dev.<new> -- httpwire/docs/migrating.md`.

## A code that only stands at a field or warns has a place of its own

A rule refuses a field with a code of your app, such as `profile_unknown`. The document listed that code among the answers of the call, under a status that no answer ever had, and a program that reads it waited for that answer. It did not say either what the code of a warning means. Mark such a code in your catalog now:

```go
"profile_unknown": {Finding: true, Remediation: "Choose a profile that the list has."},
```

1. Look at each code that a rule gives to `Refuse` or `Close`, and at each that a type of a body or a query answers from `Refusal`. Where no handler answers with it alone, write its `Spec` with `Finding` and its `Remediation`, and without `Status`, `NoEffect` and `Detail`. It stays in the `Codes` of the row.
2. Give each code in the `Warns` of a row a line in the catalog, with `Finding` if it is no answer too. `Derive` refuses a warning without one. A row that answers a `Checked` by itself, such as the check of a file, can have `Warns` now too.
3. A handler that answers with a finding alone now fails with `internal_error`. Answer an `invalid_body` that names the field, or keep the `Status`.
4. Raise the second number of your table's `Version`, then generate again. The document lists the codes under `x-finding-codes`, at the 400 of the call and at the 200 of a check, and says under `x-findings` at its root what each means. The client has `FINDING_CODES` beside `ERROR_CODES`, so take the words of such a code from there.

`Catalog.Lookup` finds no finding, since none is an answer. `Catalog.Finding` does.

## Whoever may change something can also read it

A row's `Access` has a new field, `Or`. It names more of your app's permissions, each of which opens the row in place of its `Scope`. Somebody can give an API key one right alone, such as the right to change your settings. Such a key needs the tag of the settings before it can save them. With a read that asks for the right `view` it got no tag, so it could save nothing.

```go
Access: httpwire.Access{Class: httpwire.Scoped, Schemes: both, Scope: "view", Or: []string{"settings"}},
```

Nothing changes for a table without `Or`. To use it:

1. Let your guard ask for any one of `a.Scopes()` where it asked for `a.Scope`, in `Admit` and in `MayRead`, and name them all in its refusal. A guard that does not know the field goes on asking for `Scope` alone.
2. On each read, name the rights that change what this read shows, and no others. `Derive` refuses `Or` on a write and on a `Socket`.
3. Raise the second number of your table's `Version`, then generate again. The document says all rights of a row in `x-access` and in `security`.
4. Call `httpwiretest.AccessReads(t, api)` in a test. It finds each write with `If-Match` where your table does not let an API key with its one right make the read at the same path. It does not ask your guard. So give `AccessMatrix` and `AccessDocument` a key with that right alone, and let your `Expect` ask for any one of `row.Access.Scopes()`.

## A store that cannot write has a code of its own

`store_saves_failing` (503) is httpwire's own code now, beside `store_full` and `store_damaged`. It says that the store cannot write, because the disk is failing, gone or read-only, or the folder is closed to the app, and that the handler's first save did not happen. Before, such a save ended as `internal_error`, and under a key as `outcome_unknown`, which a client sends again by itself. The new code ends the write at once.

You have to do nothing if your app answers the errors of its store through `storewire`: a coming version of it maps them. If a page of yours has a sentence for each code, add one for this. `NewCatalog` refuses a code of your own with this name and another status.

## The error envelope begins with what a script needs

You have to do nothing but generate again. The part "The error envelope" of the document and of the reference begins with what a script does with `code`, `remediation` and `retry_after_ms`, and when a write can have run although its answer is an error. The rules of the form come after it. Only text has changed, so leave the `Version` of your table as it is.

## The message of a log line is a name

Each message was a sentence that began with `httpwire:`. It is a name now, and what the sentence said beyond the name stands in the new field `detail`, where the name does not say it by itself. The level and the other fields are as before, but `httpwire.rule.field_unknown` says `code_bytes` in place of `code` for a code that is no field code, when the findings have no row to hold the code against. If a test, an alert or a log query of yours looks for an old message, look for the name. [Log lines](logs.md) says when each one comes.

| Old message | Name |
| --- | --- |
| `httpwire: an adapter's SessionTopics answered a topic none of its Topics grants, dropped it` | `httpwire.adapter.topic_ungranted` |
| `httpwire: a handler's answer breaks its row's conditional rule` | `httpwire.answer.condition_broken` |
| `httpwire: a handler's answer does not encode as JSON` | `httpwire.answer.encode_failed` |
| `httpwire: a handler answered a header that breaks its rule` | `httpwire.answer.header_invalid` |
| `httpwire: a create row answered no Location` | `httpwire.answer.location_missing` |
| `httpwire: an answer leaves out Offers that OffersOf never filled` | `httpwire.answer.offers_unfilled` |
| `httpwire: a handler answered a status its row does not declare` | `httpwire.answer.status_undeclared` |
| `httpwire: the guard's RefusalAuditor panicked; the refusal is sent` | `httpwire.auditor.panicked` |
| `httpwire: a request body did not decode` | `httpwire.body.decode_failed` |
| `httpwire: WithCursorOwner answered "" for an admitted principal, answered internal_not_run` | `httpwire.cursor.owner_missing` |
| `httpwire: a List row's handler answered without opening the cursor its request sent` | `httpwire.cursor.unopened` |
| `httpwire: an error envelope is over MaxEnvelopeBytes, its fields cut` | `httpwire.envelope.fields_cut` |
| `httpwire: an error envelope is over MaxEnvelopeBytes without fields` | `httpwire.envelope.too_large` |
| `httpwire: the gate of a write or a WebSocket does not check it for cross-origin over every credential the table names; build GateConfig.CredentialNames from Table.CredentialNames` | `httpwire.gate.credential_uncovered` |
| `httpwire: a write or a WebSocket reached the API with no HTTPSGate or HTTPGate in front` | `httpwire.gate.missing` |
| `httpwire: the guard refused with a 401 and no challenge` | `httpwire.guard.challenge_missing` |
| `httpwire: the guard refused with a code outside Guard.Codes for the row's Access` | `httpwire.guard.code_undeclared` |
| `httpwire: the guard admitted a held or streaming row with no context to end it by, answered internal_not_run` | `httpwire.guard.context_missing` |
| `httpwire: the guard admitted a principal the row does not admit, or by a scheme it does not accept, answered internal_not_run` | `httpwire.guard.principal_ineligible` |
| `httpwire: a handler answered a code its row answers only before the handler` | `httpwire.handler.code_reserved` |
| `httpwire: a handler answered a code outside its row's union` | `httpwire.handler.code_undeclared` |
| `httpwire: a handler returned a nil *Error as its error` | `httpwire.handler.error_nil` |
| `httpwire: a handler's error matches no code of its row` | `httpwire.handler.error_unmatched` |
| `httpwire: a row's handler panicked` | `httpwire.handler.panicked` |
| `httpwire: a row's handler panicked after reading past its upload cap` | `httpwire.handler.panicked_over_cap` |
| `httpwire: a handler wrote 101 Switching Protocols, which only a Socket row's function does; not sent` | `httpwire.handler.switch_dropped` |
| `httpwire: SetAccountHint named a hint that is not 128 bits of base64url, ignored` | `httpwire.hint.invalid` |
| `httpwire: SetAccountHint outside a SetsCredential row's producer run, ignored` | `httpwire.hint.misplaced` |
| `httpwire: the hold refused with a code the row may not answer from it, answered internal_not_run` | `httpwire.hold.code_undeclared` |
| `httpwire: a Keyed row's answer is larger than MaxAnswer, so its run committed nothing` | `httpwire.idempotency.answer_too_large` |
| `httpwire: the idempotency store could not confirm an answer` | `httpwire.idempotency.confirm_failed` |
| `httpwire: the idempotency store could not look up a key` | `httpwire.idempotency.load_failed` |
| `httpwire: the idempotency store panicked during a lookup` | `httpwire.idempotency.load_panicked` |
| `httpwire: the committed record differs from the handler's answer, which the record replaces` | `httpwire.idempotency.record_differs` |
| `httpwire: the record Confirm found holds another credential or request, so the run's outcome is unknown` | `httpwire.idempotency.record_foreign` |
| `httpwire: handler returned an effectful refusal without a confirmed replay record` | `httpwire.idempotency.refusal_unrecorded` |
| `httpwire: a Keyed request runs under its own request id` | `httpwire.idempotency.request_id_minted` |
| `httpwire: handler returned success without a confirmed replay record` | `httpwire.idempotency.success_unrecorded` |
| `httpwire: the guard cannot say who may read the live lists, so nobody is told of them` | `httpwire.lists.guard_failed` |
| `httpwire: an offer is left out: its rule refused with a code that is not its handler's to answer` | `httpwire.offer.code_reserved` |
| `httpwire: an offer is left out: its rule refused with a code outside its row's union` | `httpwire.offer.code_undeclared` |
| `httpwire: an offer is left out: it ends with no time, no code or a code its call does not answer` | `httpwire.offer.end_invalid` |
| `httpwire: an offer is left out: its rule's refusal cannot be written, as logged before this` | `httpwire.offer.refusal_invalid` |
| `httpwire: an offer is left out: no OfferOf made it; a call that is not offered has a rule answering ErrNotOffered` | `httpwire.offer.unset` |
| `httpwire: an owner's Answer returned nil, answered internal_error` | `httpwire.owner.answer_nil` |
| `httpwire: an owner's Answer returned another code, answered internal_error` | `httpwire.owner.code_changed` |
| `httpwire: a handler answered a server-side owner code` | `httpwire.owner.server_fault` |
| `httpwire: a List row answered an inconsistent page` | `httpwire.page.inconsistent` |
| `httpwire: RequirePerson called with an action its row does not list in PersonActions` | `httpwire.person.action_undeclared` |
| `httpwire: the guard's PersonGuard answered a code only the binder answers` | `httpwire.person.code_reserved` |
| `httpwire: the guard's PersonGuard answered a code outside its row's union` | `httpwire.person.code_undeclared` |
| `httpwire: the guard's PersonGuard answered an error with no non-nil first *Error` | `httpwire.person.error_unmatched` |
| `httpwire: RequirePerson called with a context that holds no row's scope` | `httpwire.person.scope_missing` |
| `httpwire: a row's producer wrote short of or past its Content-Length, or past the held-answer bound` | `httpwire.producer.answer_incomplete` |
| `httpwire: a row's producer failed` | `httpwire.producer.failed` |
| `httpwire: a handler wrote a success status its row does not declare` | `httpwire.producer.status_undeclared` |
| `httpwire: a row's producer read past its upload cap after its answer started` | `httpwire.producer.upload_over_cap` |
| `httpwire: a code the catalog does not flag PreLookup was attempted before any slot was read` | `httpwire.refusal.code_unflagged` |
| `httpwire: error code with no catalog row` | `httpwire.refusal.code_unknown` |
| `httpwire: an error's detail breaks its code's detail type or the detail bounds` | `httpwire.refusal.detail_invalid` |
| `httpwire: an error's field code is neither a field code nor in the row's union` | `httpwire.refusal.field_code_undeclared` |
| `httpwire: an error's field breaks errcode's rules` | `httpwire.refusal.field_invalid` |
| `httpwire: an error's field path is over the envelope's string bound` | `httpwire.refusal.field_path_too_long` |
| `httpwire: a handler wrote a refusal into an answer it is not the whole of` | `httpwire.refusal.late` |
| `httpwire: a nil *Error was answered` | `httpwire.refusal.nil` |
| `httpwire: error reason outside the code grammar or over 64 bytes, left out` | `httpwire.refusal.reason_dropped` |
| `httpwire: a 401 was written after admission, which only the guard's Admit answers, so it is refused` | `httpwire.refusal.unauthorized_late` |
| `httpwire: upstream service outside the code grammar or over 4096 bytes, left out` | `httpwire.refusal.upstream_dropped` |
| `httpwire: an error's RetryAfter is negative; its code's default, if any, is answered` | `httpwire.refusal.wait_negative` |
| `httpwire: what a guard or a hold does at the end of a call panicked` | `httpwire.release.panicked` |
| `httpwire: a rule cannot be used, and its request fails: it closes a value that the field cannot have` | `httpwire.rule.closed_impossible` |
| `httpwire: a rule cannot be used, and its request fails: it closes a value where no answer can name it, which Refuse can refuse` | `httpwire.rule.closed_unnameable` |
| `httpwire: a rule cannot be used, and its request fails: a closed value cannot be written as JSON` | `httpwire.rule.closed_unwritable` |
| `httpwire: a rule cannot be used, and its request fails: it refuses with a code that is none of the row's own` | `httpwire.rule.code_undeclared` |
| `httpwire: a rule cannot be used, and its request fails: it names a field the body does not have` | `httpwire.rule.field_unknown` |
| `httpwire: a rule cannot be used, and its request fails: it refuses with a limit that no answer can carry` | `httpwire.rule.limit_invalid` |
| `httpwire: a rule cannot be used, and its request fails: a value of a rule cannot be written as JSON` | `httpwire.rule.value_unwritable` |
| `httpwire: a rule cannot be used, and its request fails: it warns with a code outside the row's Warns` | `httpwire.rule.warning_undeclared` |
| `httpwire: the sealer holds no key` | `httpwire.sealer.key_missing` |
| `httpwire: a socket's function returned and took no connection` | `httpwire.socket.not_taken` |
| `httpwire: a socket's function panicked, and its connection is closed` | `httpwire.socket.panicked` |

The `message` of a refusal changes a little too: an error of an owner stands there without the name of its package in front, "there is no such note" in place of "notes: there is no such note". A page goes by the code, so only a test that compares the text has to follow.

## A value of your own names an entry of a map by its key

You have to do nothing. `FieldsRefused` names an entry of a map by its key now, as in `[nas].hours`, and finds a wrong value in a section of settings that is a map. A pointer that is nil counts as left out. If you put these fields into an `Error` yourself, look at `errcode.Field.Valid` first: a key can hold what no answer can carry.

## The status of an app has one form

A row named `status.get` is `GET /status`, and its answer embeds `httpwire.Conditions` ([What is wrong with the app now](binder.md#what-is-wrong-with-the-app-now)). `Derive` refuses any other form. On the wire only the document changes: `code` lists its values under `x-extensible-enum`, since a page has to show a new one too.

1. Give your codes a type of their own with `Values`, `Open` and `Bytes`, if they have none.
2. In the answer of `status.get`, embed `httpwire.Conditions[YourCode]` with no JSON name in the place of the member `conditions`, and fill it with `httpwire.ConditionsOf`.
3. Where you call wiregen, register the type of your codes and `health.Level` with `wiregen.StringEnum`. The type of one condition is `Condition_YourCode` in the client. `TSNames` gives it another name.
4. Generate the document and the client again. A code your page has no words for can come, so show it as it is.
5. If your row `status.get` says something else, give it another name.

## A key outlives an update that changes how it is kept

Nothing to do. When a later version keeps the answers of `Keyed` rows in another form, a resend of a write from before that update answers `outcome_unknown` and runs nothing a second time. An `IdempotencyStore` of your own finds each record by `IdempotencyKey.Sum`, as before.

## A refusal is held to the rules of the API that sends it

1. A handler that writes a refusal through a catalog other than its own API's gets the status, the remediation and the rules of its own API's catalog. A code that only the other catalog holds answers `internal_error`, logged. Give `NewCatalog` each code your handlers write.
2. A `Raw`, `Stream` or `Redirect` handler that writes the status 401 itself, such as for a wrong password, now answers `internal_error`, logged. Answer a 403 code of your own through `Catalog.WriteError`. The rows of an adapter that admits its callers itself keep their 401. The same holds for a 401 that `ListenerResponder` wrote to a writer of its own and that the handler then forwards.
3. A `RefusalAuditor` also gets each 403 that such a handler writes as a bare status, or forwards from a writer of its own that `ListenerResponder` wrote to. Its `Error` has no code, so record the row and the principal.
4. A 429 that such a handler writes with no `Retry-After` goes out as before, and is logged at ERROR. Set the header, or answer through the catalog, which always says a wait.
5. A `WithHold` that refuses with a code the row may not answer from it answers `internal_error` unless the catalog holds that code with `NoEffect`. Until now it answered `internal_not_run`, which says that nothing ran. The line in the log no longer names the answer. A guard's `Admit` or `Person` that refuses with a code the catalog does not hold answers `internal_error` too.
6. `New` asks a guard's `Codes` once for each `Access`. A guard whose list can change is held to the list it gave then.

## A whole number needs no Range of its own

You have to do nothing, unless a type of yours carries larger numbers. A generated client could send those only inside a case of a union whose member is raw JSON. An `int`, `int64`, `uint`, `uint64` or `uintptr` with no `Range` now has the limits of a JavaScript number: -(2^53 - 1) to 2^53 - 1, or 0 to 2^53 - 1 for an unsigned one.

- You can delete a type that exists only to declare exactly these limits, and use the plain Go type. A `Range` you keep counts as before.
- Every integer type also works as a path, query or header value with no `Range`. A smaller one, such as an `int32`, has the limits of its kind there.
- A request with a number past the limit is refused with `range` and the limits. An answer with one breaks its type, as it does past a `Range`. Send a number that can be larger with `,string`, which keeps the whole range of its kind, as a map key does.

## A list is searched, sorted and counted in one form

`Search`, `Orders`, `OrderOf`, `AskCounts`, `Counted` and `Endpoint.Searches` are new ([A list that is searched, sorted and counted](binder.md#a-list-that-is-searched-sorted-and-counted)). `Derive` holds two names to them, so a table that has these changes:

1. A query parameter `q` is an `httpwire.Search`. It finds every word that is typed, without case and accents, where an app of yours may have looked for the text as it stands. No other parameter is a `Search`.
2. A query parameter `sort` has a type whose `Values` are those of `httpwire.Orders`. Each order but `match` has both directions, so sort by it both ways.
3. Name the numbers behind your filters `counts` by embedding `AskCounts` and `Counted`, and count only when they are asked for.
4. Name the ends of a span `<field>_from` and `<field>_to`, both included.

## A test can prove that a refusal does nothing and that no row is forgotten

Nothing changes for a test that does not use it. New in `httpwiretest` are the field `Refused` of a `Case`, `WithSecrets` and `WithEveryRow` for `Contract`, `AccessEnded`, `AccessDocument`, and the credential kind `SessionInvalid` ([Testing an API](testing.md)).

If you own a guard and ship an `Expect` for it, add `SessionInvalid`: name the code your guard refuses an ended session with. An app that gives `AccessMatrix` such a session fails until you do.

## A page learns by its version that a list changed

[Live lists](live-lists.md) take the place of the change feed of `@cplieger/sse`.

### Source

1. Remove `Table.Sources`, `Table.Kinds`, `Endpoint.Feed` and `WithFeed`, and the row that served the feed. An adapter's `Sources` and `Kinds` go too.
2. Set `Table.Lists` to the `Access` your feed's row had. `Changes` stays on each read. Name every list its rows depend on, the rights to single rows included.
3. A read whose rows are one person's can name a list now: set `Personal`, and call `Moved` with the persons.
4. Call `API.Moved` where your app bumped a kind. With sqlitestore, one `OnSaved` listener does it for the whole store ([When a list changes](live-lists.md#when-a-list-changes)). Give it a change's `Keys` only where they are persons.
5. Your guard says who may hear of a list: implement `ListGuard`, which is `MayRead` for all reads at once and `PersonOf` for the name you give `Moved`.
6. Call `API.Shutdown` beside the server's `Shutdown`.
7. What counted a page as open where its stream began, such as toast's `PageOpen`, goes into the `PageOpen` of an adapter. An app without an adapter for it lists one that holds nothing else: `&httpwire.Adapter{Name: "toasts", PageOpen: toasts.PageOpen}`.
8. An adapter's `Events` go into the table's one other `Stream` row. A table with several is refused.
9. The store's log of changes, and the call that read it, have no reader any more. A page and a script no longer learn which entry changed, only that the list did.

### Wire

1. A read says `List-Version` in place of `Feed-Position`.
2. `lists.live` and `lists.now` are new rows. `x-feed` is gone from the document. Regenerate it and the client.
3. The page uses `liveLists` of `@cplieger/httpwire/lists` in place of `createFeed`. It needs no log and no call to catch up: give it the read, and how to draw the answer.

## A guard hears the end of a call, and a right stands on any row

1. A `Stream` row needs somebody who counts how many are open, as a `Held` and a `Socket` row do, and `New` refuses it without. A guard that counts them says so with `CountsHolds()` (`HoldGuard`) and refuses with `held_limit`. A `Public` row, whose caller no guard knows, needs `WithHold`: give it a function that counts for each address, or in all. If your app has a `WithHold` for its `Held` rows, it is asked for each stream too.
2. A guard that counts held calls gives the place back through `Admitted(...).OnEnd(f)`. Until now it could only watch the request's context, which ends a moment after the answer, so a client that asked again at once could be refused. The release of `WithHold` runs at that earlier moment too. A panic in either is logged and changes no answer.
3. `Access.Scope` is taken on a `Session` row. Before you use it, see that your guard's `Admit` checks the scope of every row that names one, not of `Scoped` rows alone, and lists the refusal in `Codes` for it. If your app decides by an event's `Readers` who gets it, it holds a session to the scope there too. A row that people alone may call, and that asks for a right, was written as `Scoped` with the session's scheme alone: it can say `Session` now. The document then says `session` with the scope.
4. `Derive` asks the guard's `Codes` for the `Readers` of each event as well. They name no `Schemes`, so `Codes` must not expect one. A guard that stops at a scope it does not know then stops at a misspelt one there too.

## A WebSocket is a row of the table

A row of the new kind `Socket` opens a WebSocket behind every check that other rows have ([Two-way connections](binder.md#two-way-connections)). A connection you open outside your table can move in.

### Source

1. This release needs httpserver v3.0.0-dev.83, whose gates check where a WebSocket comes from.
2. A guard that counts held requests and streams for each session or key implements `HoldGuard` and refuses with `held_limit` in `Admit`. Do not name it in `Codes`. A `Held` row then needs no `WithHold`. A guard that refused with a code of its own there can drop it.
3. A switch over `Kind` gets `Socket`. `Admit` hears `holds` for it and for its check, which asks under the socket's name.

### Wire

Each `Stream` row publishes `held_limit`, and `websocket_required` (426) is a new code of httpwire's. Regenerate the document and the generated client.

## A secret in a request has a type of its own

Nothing changes for an API that does not use it. Give a password or a key in a `Request` the type `httpwire.Secret` ([A secret in a request](binder.md#a-secret-in-a-request)): the handler then holds it as a `masked.Secret`, and `Derive` refuses it in an answer. The JSON a client sends stays the same.

## A form can learn what is wrong before it is sent

Nothing changes for an API that does not use it. `Endpoint.Check` and `Warns`, `BindCheck`, `FindingsOf`, `Findings`, `Checked` and `FieldsRefused` are new, and so are `httpwiretest.Rule` and `httpwiretest.Check` ([What a form learns before it is sent](binder.md#what-a-form-learns-before-it-is-sent)). Generate with the wiregen version that names them.

## A refusal says one waiting time, and an answer is kept only in the row's type

1. `Retry-After` and `retry_after_ms` always say the same. A handler that sets the header itself before `Catalog.WriteError` gives the time in `Error.RetryAfter` instead: the writer takes a header off that the envelope does not repeat. `ListenerResponder` also reads a time given as a date.
2. A refusal that takes the place of another, such as `internal_error` for one whose detail does not fit, no longer carries the other's `WWW-Authenticate`.
3. `KeepAnswer` panics for a value of another type than the handler answers, such as a pointer to it. Before, the kept value went out in place of the handler's own.
4. A `Raw` or `Redirect` producer that returns an error before it has written anything answers it as a JSON handler does: an `*Error` with a code of the row, or an owner's. Return it in place of a call of `Catalog.WriteError` where that is shorter.
5. `httpwiretest.Resend` also takes a write under a key. Run it for each `Keyed` row ([Testing an API](testing.md#resend)).

## A client sends a save again by itself after a lost answer

A connection that breaks before the answer to a save arrives leaves the page asking whether it was saved. Clients now send such a save again on their own ([Sending a write again](concepts/resend.md)), and the server does it once.

### Source

The steps concern each `PUT` and `DELETE` row under `If-Match`, but for an upload, a sign-in, a `ShownOnce` row and a `Public` row, which no client sends again by itself.

1. Give each such `DELETE` row its `Gone`: the code, at 404 or 410, by which the handler says that the thing is not there. `Derive` refuses the row without it. `not_found` is refused, since it also says that the server has no such call. The row answers 204 with no body: a client that finds the thing gone on a repeat takes that for the success, and would have nothing to hand on.
2. Give `New` the option `WithSealer` with the `Sealer` of a `sealed.KeyFile`, if your app does not yet. The key makes the mark by which a repeat is known, and it has to be the same after a restart. `New` refuses the table without it.
3. In the handler of each such row, hand `httpwire.Attempt(ctx)` to the store together with the tag. A store of your own keeps two values more beside a thing's tag: the tag that its newest change started from, and that change's attempt. A write whose tag is no longer the current one was here already when both are its own. An empty attempt is equal to none.
4. For a write that was here already, run nothing and answer a success with what is there now. Look at who may write the thing before you compare. This is right only where one transaction has everything the save does: save what has to happen outside as an intent in it, or take `If-Match` off the row ([2.3](app-api-layer.md#23-commit-an-outside-writes-intent-before-dispatch)).
5. Give a new tag with every save that lands, also when nothing in it is new. No two states of a thing share a tag, so never make it from the content alone. Do this step before you generate the document: with a tag that comes back, a repeat can land over somebody else's newer change.
6. Run `httpwiretest.Resend` for each of these rows ([Testing an API](testing.md#resend)).
7. Keep the answers of `Keyed` rows in the transaction of the effect, across a restart. The guide no longer allows a store that forgets them when the app stops ([2.2](app-api-layer.md#22-open-the-one-transaction-in-the-domain-owner)). A `Keyed` row that calls another service before it has saved, or that answers `outcome_unknown` for such a call, would do it again at each repeat: let it save the intent with its answer, and send it from somewhere else ([2.3](app-api-layer.md#23-commit-an-outside-writes-intent-before-dispatch)).
8. A handler's refusal of a `Keyed` row that has `NoEffect` and a `Retry-After` is no longer kept, so whoever comes back after that time with the same key is looked at again. Any other refusal still answers its key until the window ends.
9. `ShapeGuard` holds `Shape` alone. Nothing called `Shapes` and `Admits`, so a guard may drop both.

A row whose handler does not do steps 3 and 4 yet answers a repeat with `stale_version`, as before, and the client then says that the save may have run.

### A client of your own

These steps concern a client that sends its requests with a transport of its own, not with `@cplieger/reactive`.

1. Send a write again as [Sending a write again](concepts/resend.md) says, and hold your transport to `RESEND_CASES` from `@cplieger/httpwire/testing`.
2. In a test over `TRANSPORT_FIXTURE`, read the key of a case from `c.key`, where it was `c.opts.key`: a transport makes the key itself, so it is no option of a call. The cases about a key that a caller gives are gone.
3. Each failure in `TRANSPORT_FIXTURE` has `mayHaveRun` in its `want`. Give it from your transport, or compare without it.

### Wire

Nothing changes until you generate the document with a wiregen version that writes `x-resend`.

## A row that never runs twice takes a session and an API key

A `Keyed` row may now name several cookie, header or bearer schemes in `Access.Schemes`, so a page and a program start the same job at one address. Each is a caller of its own: neither gets the other's kept answer.

A kept answer and a handle of `Seal` are bound to the scheme too. One that an app kept before the update answers `idempotency_credential_changed` to a resend after it, until its window ends, and an older handle no longer opens.

An app that admits keys of two issuers puts the issuer into the credential it gives `KeyPrincipal`, such as `partner:7`. The rate of a key (`WithKeyRate`) and an owner check that compares `Principal.Credential` read that text alone.

## A full or damaged store has a code of its own

`store_full` (507) and `store_damaged` (503) are httpwire's own codes now, beside `store_unavailable`. All three say that the handler's first save did not happen. A `Keyed` row answers them as they are and never keeps them, so a resend under the key runs once the store is well. A row holds one when an owner of its `Owners` maps an error to it. If your app has a code for the same, map its store's error to these instead, but only where the request has surely done nothing: a save of which nobody knows how it ended stays `outcome_unknown`. `NewCatalog` refuses a code of your own with one of these names and another status.

## Derive refuses a version in an address, and Cases that nothing reads

### Source

1. `Derive` refuses a `Prefix` or a row's `Path` with a segment such as `v1`. The API's version is `Table.Version`, and `Wire-Version` carries it ([The version of an API](api-version.md)). Take the segment out of the path.
2. `Derive` refuses `Cases` that nothing reads: on a list, on a type that crosses only as text, and on a union whose members another struct takes for its own without its `Cases`, as with the `embed` option or two unions embedded side by side. Declare them on the struct whose tag they name, and hold that struct in a named field.
3. `Derive` refuses a case that the tag's own type does not take: one its `Values` lack, one outside its `Bytes`, one its text reader refuses, and one with no name. Let the tag's type take the case, or delete the case.

`NewCatalog`, `CheckHeaders` and `HeaderFields` refuse the same in an error's detail and in headers.

### Wire

1. A union sent without its tag, or with a tag of `null`, answers `required` at the tag, where it answered `union`. Where the tag's type has a `Refusal`, the tag answers that code. A tag that names no case answers `union` as before.

## An answer can say what can be done with a thing now

Nothing changes for an API that does not use it. `Offers`, `Offer`, `OffersOf`, `OfferOf`, `ErrNotOffered`, `OfferEnds` and `AskOffers` are new, and so is `httpwiretest.Offers` ([What can be done with a thing now](binder.md#what-can-be-done-with-a-thing-now)). Generate with the wiregen version that names them.

## Derive refuses three declarations no JSON value fits

### Source

`Derive` refuses these in a request, an answer and an event. A call with one of them answered every request with an error, so an app whose calls work has none:

1. a `json` tag with a `format:` option, for which `encoding/json` refuses every value of the field. Give the field a type that writes that form.
2. a union whose tag member has the `,string` option. Drop the option.
3. a channel, a function or a complex number. Leave the field out with `json:"-"`.

## An API has a version number in place of a fingerprint

### Source

1. `Table.Version` is new, an `APIVersion{Major, Minor}` whose zero value is 1.0. Raise it by the rules of [The version of an API](api-version.md).
2. `WireVersion(doc)` is removed. Use the table's `Version` where you sent or compared it, such as in a test or a Go client: `api.Table().Version.String()`. An app with a change feed takes the `sse` version whose migration steps name this number in the same update, since the feed's `listening` frame carries it too. A generator that marks a reference page takes `DocumentDigest(doc)`, and the page's tag is now `document-digest`.
3. `DescriptionAdapter` has a fourth row, `document.version`, at `/version` under the table's `Prefix`. Mount or skip it in the `AdapterUse`. An app with a row of its own at that path gives it up, or moves what else it answered to another path.
4. An app that tells its installed client which release to fetch passes `WithAppVersion("v1.2.0")`.
5. A type with `Values` may declare `Open() bool`, for a list whose values will grow in answers ([The version of an API](api-version.md)). A type that has a method of this name and signature for another purpose renames it.

### Wire

1. `Wire-Version` is `3.4` in place of 16 hex characters, and a version is served by every later one with the same first number. A write for a version that is served runs; before, any change to the document refused it.
2. A write with an `Idempotency-Key` whose version the API no longer serves gets its kept answer, or `wire_mismatch` when there is none. A resend across this update gets no kept answer: with the old form of `Wire-Version` it answers `wire_mismatch`, and from a rebuilt client `idempotency_key_reused`. Neither says whether the first request ran, so read its result before you send it under a new key.
3. This update itself breaks once every client that sends or compares `Wire-Version`. Regenerate the document, the reference and the clients, deploy server and client together, and say in the release note that an open page has to be reloaded by hand: a page of the version before does not know the new form.

## Derive finds three more mistakes, and a producer gets its row's parts

### Source

1. `BindProducer`'s function takes a third argument, the row's `Call`, whose `Params`, `Query`, `Body` and `Headers` the binder has read and checked: `func(w http.ResponseWriter, r *http.Request, c httpwire.Call[P, Q, B, H]) error`. For a row that declares none, write `_ httpwire.NoParts`. Read the values from `c` in place of `r.URL.Query()` and `r.PathValue`, and delete your own checks of them. `New` refuses types that are not the row's, as it does for `Bind`. An upload is still read from `r.Body`, or from `c.Upload`.
2. `Derive` refuses an answer type that is a pointer, as a row's `Response`, in its `Successes` or as an event's `Data`, a named pointer included: its nil would answer `null`, which the document does not allow. Declare the type itself, and have the handler return it by value, `*T` as `T` and `Status[*T]` as `Status[T]`.
3. `Derive` refuses a `json` tag whose name holds a sign that `encoding/json` does not take, such as a quote or a backslash, in a request, an answer and an event, and `NewCatalog` in an error's detail. Depending on the sign and the build of Go, such a field goes out under its Go name or under a name cut short. Use letters, digits, spaces and ``!#$%&()*+-./:;<=>?@[]^_{|}~``.
4. `Derive` and `CheckHeaders` refuse a rule (`Values`, `Range`, `Bytes`, `Count`, `Set`, `Cases`, `Refusal`) declared on a `Params`, `Query` or `Headers` struct itself, or on a struct whose fields it embeds, which nothing read. Put it on the field's type, or delete it.

### Wire

Nothing changes for a table that `Derive` takes.

## An adapter can admit its own rows

### Source

1. `BindHandler`, `ExpectAccount`, `Table.AdmittedBy` and `AdapterUse.Admits` are new, for a library that checks its own callers ([Rows an adapter admits](binder.md#rows-an-adapter-admits)). An app that lists no such adapter changes nothing in its source. One that does takes a wiregen built on this version first: an older one writes a client function for these rows and does not say who admits them.
2. An `AdapterUse` written without field names no longer compiles. Name the fields.

### Wire

1. A `Redirect` row and a row under `/.well-known/` no longer answer `upgrade_required` for a missing `Client-Version`, whatever `ClientFloor.Required` says: a browser that follows a link sends no header of a page. A version that is sent and too old is refused as before, and a request the row does not take, such as another method, is asked for the header as before.
2. The concept texts on accounts and idempotency name rows with `x-admitted-by`, so `Wire-Version` moves for every table that uses one of them. Regenerate the document, the reference and the clients, and deploy server and client together.

## No answer repeats a name the sender made up

### Source

1. A test that reads a refused field's path changes with the rules below. The codes and statuses stay.

### Wire

1. A member the request does not take answers `unknown` at the object that holds it (`items[1]`), not at the member's own name. At the top level it has no path, so `fields` holds nothing for it. The `message` lists the names the body takes, or else the first such object, at most 20.
2. A query parameter the row does not take is no longer in `fields`. The `message` lists the parameters the row takes.
3. An entry of a map reads as its key only where the app understood the key: a number, a word of the key type's `Values`, or a text its `UnmarshalText` took. Any other entry reads as its place in the body as sent, counted from 1: `labels[#3]`, where it was `labels[whatever]`. A program that builds such a body from an unordered map has to remember the order it wrote.
4. The concept text on bodies changed, so `Wire-Version` moves for every table with a request body. Regenerate the document, the reference and the clients, and deploy server and client together.

## A table declares the headers only its guard reads

### Source

1. `Table.GuardHeaders` is new. An app whose guard reads a header of its own, other than a credential, declares it there with its rows, its principal kinds and whether it is required ([Headers only the guard reads](binder.md#headers-only-the-guard-reads)). An app that declares none changes nothing and keeps every fingerprint, as does each row no use names.
2. Before you declare one, check that no handler, middleware behind the API or row's `Headers` reads the same name. The binder deletes it from the request after admission.
3. `HeaderField` has the field's Go type as `Type`, without the pointer of an optional one. Name the fields where you write one as a literal.
4. `Derive` refuses `Accept` as a field of a row's `Headers`, which wiregen refused before, and `X-HTTP-Method`, `X-HTTP-Method-Override` and `X-Method-Override`.

### Wire

1. On a `Keyed` row where the guard reads a declared header, the fingerprint of every request changes, also of one that leaves the header out. An answer kept before the declaration then replays for no request, since it may belong to another identity. Let pending `Keyed` writes to such rows finish before you deploy the declaration: their resend answers `idempotency_key_reused`.
2. The document changes only once a wiregen that reads `GuardHeaderFields` writes it. Then regenerate the document, the reference and the clients, and deploy server and client together, since `Wire-Version` moves.

## A time.Time crosses in one grammar, the one Go writes

### Wire

1. Every `time.Time` a request carries now holds the text `PatternInstant` matches, within `MaxInstantBytes` (35) bytes and naming a real instant ([Instants](binder.md#instants)). That holds wherever it is: a path, query or header value, a body member at any depth, a list's item, a map's value and a map key's name. Before, the binder took any text Go's reader takes. That included any number of fraction digits, truncated past nine, a one-digit hour, a comma before the fraction and offsets up to `+24:60`.
2. A text over 35 bytes answers `range` (`of: bytes`, `max: 35`), any other spelling `pattern`, and one naming no instant `malformed`. Each answers at its path in `invalid_body` or `bad_query`. A path answers `invalid_path` and a header `bad_header`, with no field, as before. The answer check holds an answer's `time.Time` to the same grammar.
3. `HeaderFields` states a `time.Time` header as the date-time schema, `format`, `maxLength` and `pattern` included, instead of `PatternHeader`.
4. Find what this reaches. In requests, that is every `time.Time` in a row's `Params`, `Query`, `Headers` and `Request`, through aliases, containers, map keys and unions. It is also each caller that sends one. In answers, it is every `time.Time` in a success body, a stream's event data or an error's detail, such as `action_unresolved`'s `since`. It is also the code that writes each.
5. Check what those callers and writers produce. JavaScript `Date.prototype.toISOString()` passes for a year from 0 to 9999. Go's `MarshalJSON`, `MarshalText` and `Format(time.RFC3339Nano)` pass for a year from 0 to 9999 and a whole-minute offset within ±23:59. `Format` also writes an offset of 24 hours or more, such as `+24:00`, which is refused. A serializer writing more than nine fraction digits, a lowercase `t` or `z`, or an instant formatted by hand in another spelling is refused.
6. Before an affected caller's spelling changes, reconcile any `Keyed` write it still has pending. A resend whose body changed answers `idempotency_key_reused` once it reaches the key lookup. That holds under the same row, key and credential while the first attempt's record lives.
7. Take this httpwire and a wiregen that publishes the grammar.
8. Regenerate the document, the reference and the clients.
9. Commit the regenerated files.
10. Deploy server and client together. `Wire-Version` moves wherever the document carries a `time.Time`, in a request or an answer. Until an open client reloads, a write it sends under the old version answers `wire_mismatch` once it reaches the version check.

### Source

1. `PatternInstant` and `MaxInstantBytes` are new, and `IsWirePattern` takes `PatternInstant`.

## The request id, envelope, idempotency and request body pages state their rules exactly

### Wire

1. The request id page says which id a refusal written in front of the APIs carries, the error envelope page which faults answer `internal_not_run`, the idempotency keys page both caps on keyed requests in flight and how the replay window rounds, and the request bodies page how many `fields` a `bad_query` names. No status, code, header or body a row answers changed, but for the served document, its reference and `Wire-Version`, which move once the app regenerates them.
2. Regenerate the document, the reference and the clients with the new httpwire, and commit and deploy them together. Rebuild any client that embeds the old wire version, generated or written by hand.
3. Until an open client reloads, a write it sends under the old version answers `wire_mismatch` once it reaches the version check.

## The Go module builds for Linux only

The Go module supports Linux only. Build and deploy it for Linux; a program that must build for another system keeps its current pin. A Linux build and the TypeScript package need no change.

## The concept pages match the server's account, envelope and cursor rules

### Wire

1. The accounts, error envelope, idempotency keys, pages, request bodies, streams, transport and wire version pages a document carries changed. No status, code, header or body a row answers changed, but for the served document, its reference and `Wire-Version`, which move once the app regenerates them.
2. Regenerate the document, the reference and the clients with the new httpwire, and commit and deploy them together. Rebuild any client that embeds the old wire version, generated or written by hand.
3. Until an open client reloads, a write it sends under the old version answers `wire_mismatch` once it reaches the version check.

## A listener refusal written to a writer of its own inside an API's row is the listener's answer

### Source

1. `ListenerResponder` and `Responder` can write from inside an API's row, its guard's `Admit` or its hold. A refusal they wrote there for a request carrying the row's context, to a writer the row does not judge ([Answers and errors](binder.md#answers-and-errors)), such as a recorder, was still judged by the row.
2. The row's checks could turn a `429`, `403`, `400`, `413` or `401` into `internal_error`, and a code written before the row's decode, such as a `404`, into `internal_not_run`. Once the row's decode had begun, the answer took the row's request id. It carried a refusal name, and the responder added no code to an access line; a wrapper that forwarded the name to the row's writer could have the row log it.
3. Such a refusal is now the listener's own answer, as on a listener with no API. It carries its code at the catalog's status with its wait, and the request id the nested request's context holds: the one its own `httpserver.Logging` or `httpserver.WithRequestID` set, else the dispatching request's. A `413` to an HTTP/1.x request carries `Connection: close`. It carries no refusal name.
4. Its code goes on the access line the nested request's context carries, if any: the line of its own `httpserver.Logging`, else that of the request it was dispatched from.
5. A refusal written to the row's writer, or to a writer that reaches it within 64 `Unwrap` calls, is judged by the row as before.

## A nested API and a listener refusal log to the API they belong to

### Source

1. An API that a row's handler dispatches to, built without `WithLogger`, wrote its diagnostic lines to the outer API's logger. It now writes them to `slog.Default()`, as the [`WithLogger`](https://pkg.go.dev/github.com/cplieger/go/httpwire#WithLogger) godoc says.
2. `RequirePerson` wrote its missing-scope line to `slog.Default()` even inside an API built with `WithLogger`. It now writes it to the logger of the API serving the request.
3. A refusal that `ListenerResponder` or `Responder` writes wrote its diagnostic lines to `slog.Default()`, or to the outer API's logger when an API's handler dispatched to the listener. For a path an API claims they now go to that API's `WithLogger` logger, else to `slog.Default()`; for a path no API claims, to `slog.Default()`.

## Diagnostics keep every cause, and a nested API starts with no row scope

### Source

1. A `Derive`, `New` or `CheckHeaders` diagnostic line that several errors gave kept only the first of them in the error's tree, so `errors.Is` missed the others. Every error behind a line now stays in the tree: `errors.Is` finds each, and `errors.As` the first that matches its target ([Building the API](binder.md#building-the-api)). Update any test that expects such a match to fail.
2. An API that a row's handler dispatches to inherited that row's scope until its own admission, so its guard's `Admit` read the outer principal through `PrincipalOf`, and `RequirePerson` there decided for the outer row. It now starts with no row scope and outside any outer `Keyed` run. In its `Admit`, `PrincipalOf` answers the zero `Principal` and `RequirePerson` answers `internal_error`, logged ([`RequirePerson`](https://pkg.go.dev/github.com/cplieger/go/httpwire#RequirePerson)). In its handlers, `Idempotency` answers false and `KeepAnswer` answers `kept` false, unless the inner row is `Keyed` itself. Its row's handler runs as its own principal, as before.
3. `RequirePerson` with a context that holds no row's scope logged `RequirePerson called outside a request the binder serves`. It now logs `RequirePerson called with a context that holds no row's scope`.
4. The error envelope, paging and transport pages a document carries changed. Regenerate the API document, its reference and its clients together: the regenerated document has a new `Wire-Version` ([the wire version](concepts/wire-version.md)), so a client's write under the old one answers `wire_mismatch` once it reaches the version check, and `New` refuses a reference rendered from another document. An app that keeps its committed document keeps its version.

## A refusal before the handler takes its row's field codes, and an edited issued refusal is judged as issued

### Source

1. `Derive` and `CheckHeaders` could give one diagnostic more than once, and a reserved-header diagnostic named only the header. They now give each diagnostic text once per call, and a reserved-header diagnostic also names its Go field ([Building the API](binder.md#building-the-api), [Request headers](binder.md#request-headers)).

### Wire

1. Take a refusal that the guard's `Admit`, a `PersonOnly` row's `PersonGuard.Person` or the app's hold returns, that would otherwise be sent, and that holds a field whose code is in the row's union and not one of errcode's field codes. It answered 500 `internal_not_run`, or `internal_error` for a code the catalog holds without `NoEffect`, logged. It now goes to the writer with that field, which sends it by its rules ([Answers and errors](binder.md#answers-and-errors)); a hold refusal `WithHold` does not take still answers `internal_not_run`. The log line of any field the writer refuses in a refusal before the handler now names the row, and a hold's 403 sent this way can be handed to the guard's `RefusalAuditor` ([Refusals the guard did not decide](binder.md#refusals-the-guard-did-not-decide)).
2. An `OwnerCode.Answer` that returned a refusal the binder issued for the request, such as `RequirePerson`'s, was judged by the code the `Answer` set on it, so an edit could send it under another code or answer `internal_error`. It is now judged by the code the binder issued: when that is the entry's, the binder's copy goes to the writer, and when it is another, the row answers `internal_error`, logged, which a `Keyed` run settles as any answer it cannot keep ([Answers and errors](binder.md#answers-and-errors)).
3. A `PersonGuard.Person` that returned a refusal the binder issued for the request, such as one `RequirePerson` answered for another action, was judged by the guard's edits. Recoded off the row's union or to a code only the binder answers, such as `wire_mismatch`, it answered `internal_error` inside a handler, and before a `PersonOnly` row's handler the writer's failure for the recoded code, `internal_not_run` for `wire_mismatch`. Edited otherwise, it was sent with the edits, subject to the writer's checks, and a `person_required` took the action asked last as its reason. It is now taken by its issued code and reason and by whether the guard made the decision, and the caller gets a fresh copy, which goes to the writer by its rules when the caller returns or writes it ([Person-only actions](binder.md#person-only-actions)).

Keep your app and client code. Update any assertions that expect the earlier answers or diagnostics above.

## A refusal the binder issued answers as it issued it, and Derive refuses a pointer rule on a part struct

### Source

1. `Derive`, and `CheckHeaders` and `HeaderFields` for a `Headers` type, refuse a rule method with a rule's exact signature (`Range`, `Bytes`, `Count`, `Set`, `Values` or `Cases`) on a row's `Params`, `Query` or `Headers` struct itself when it is declared on the pointer receiver or promoted through an embedded pointer or interface. The binder reads those structs field by field, so such a method checked nothing. Put the rule on the field's type, check a rule across fields in the handler, or delete it; give a method that means something else another name.
2. In a JSON handler, return `RequirePerson`'s refusal, from a call with the request's context or one derived from it (its doc comment names the calls whose refusal is not issued), as it is, wrapped or joined, so that it is the first `*Error` `errors.AsType` finds in the handler's error. The row's writer answers the copy the binder took when it issued the refusal in its place, by the binder guide's rules ("Answers and errors"), as it already did for `OpenCursor`'s, so a `Code`, `Message`, `Reason` or `RetryAfter` the handler sets on it is not sent. When another `*Error` comes first, the row maps the handler's error as any other.
3. In a `Raw` handler, pass that very `*Error` to `Catalog.WriteError` and return nil: the row's writer answers the binder's copy in its place by the same rules.
4. To answer something else, return an `*Error` of your own whose code the row lists in its own `Codes` or its owners' codes; a `Raw` handler writes it with `Catalog.WriteError` and returns nil.
5. For a table with List rows, regenerate the API document, its reference and its clients: the paging page such a document carries changed.

A copy of `RequirePerson`'s refusal, or a code a handler makes itself after `RequirePerson` refused, is the handler's own error and answers as one (the binder guide, "Answers and errors"), so the row sends a `PreLookup` code it holds, such as `person_required` or a guard's step-up code, only if it lists the code in its own `Codes` or its owners' codes. Authorization is unchanged: the request is refused either way. The guard's `RefusalAuditor` gets its own copy of the refusal as the binder issued it, whatever the handler changed in it, when the row sends that refusal as a 403 with its code that the guard's `PersonGuard` did not decide. A rule on a `Params`, `Query` or `Headers` struct's value receiver, direct or promoted through value embeddings alone, is still taken and checks nothing either: step 1's remedies apply to it too. At a slice of a `uint8` kind that crosses as base64 text on a side, `Derive` no longer judges the element against a form it never takes there, so a valid `Values` on the element of a slice that crosses a request as base64 no longer fails for want of a form the element takes there; the element's declaration is still checked, so a `Range` on an unsigned element is refused as before.

### Wire

A JSON request whose handler returned the refusal `RequirePerson` issued for that request as its first `*Error`, or a `Raw` request whose handler wrote that very pointer, is answered from the binder's copy of the refusal, by the binder guide's rules, whatever field of it the handler set; one whose handler returned a copy of it is answered as the handler's own error. A client changes nothing.

## A List handler opens its cursor under a bind

### Source

1. `Call.Position` and `Call.Backward` are removed. In each List handler, in the read that supplies the page, derive the bind of what the handler walks, such as the generation of the table or index it pages, or nil when there is none (nil and empty are one bind).
2. Call `Call.OpenCursor(bind)` once, before any early answer such as an empty page, and return its error as it is or wrapped.
3. Walk from the position and direction it answers, and seal the page's cursors with `SealNext` and `SealPrev` in the same read.
4. For a table with List rows, regenerate the API document, its reference and its clients: the paging page such a document carries changed.

`OpenCursor` now opens the cursor the request sent: a cursor sealed under another bind answers `cursor_invalid`, and, on a nonempty cursor, a key lost after the binder's check `sealing_key_unavailable`, each with its status, envelope and retry fields when the handler returns that error as the first `*Error` in its error. A `cursor_invalid` or `sealing_key_unavailable` a handler makes itself answers `internal_error`. A cursor that does not open reaches the handler once the request passed the binder's earlier checks: before it, only one over 1,416 bytes, checked after the path, query and headers decode and after the sealer's key, or any cursor under a keyless sealer, is refused. An open that succeeds answers a nil position only on the first page; a sealed zero-byte position opens as an empty slice. A request that sent a nonempty cursor answers `internal_error`, with an ERROR line naming the row, when its handler answers a success without an `OpenCursor` that opened that cursor, whether it never called it or ignored its error. `SealNext` and `SealPrev` answer an error, mapped as any error the handler returns, unless an `OpenCursor` of the request succeeded, the first page's included.

### Wire

1. A cursor sealed before this change answers `cursor_invalid`: drop it and read the list again from its first page, as on any `cursor_invalid`. Cursors live 24 hours.

A cursor's purpose now binds the row's name and the route the API registers it at (its method and full path, including any prefix the row is served under), so a cursor also answers `cursor_invalid` once either changes, and on another API that serves the row at another route with the same sealer.

## Derive refuses a rule the binder never reads, and holds event data as an answer

### Source

1. `Derive` and `NewCatalog` refuse a rule method with the rule's exact signature (`Range`, `Bytes`, `Count`, `Set`, `Values` or `Cases`) declared on the pointer receiver, or promoted through an embedded pointer or interface, on every type a row reaches: request and answer types, `Params`, `Query` and `Headers` fields and a query list's items, map keys, union case members, event data and a detail type. The binder never read such a method, so the rule checked nothing. Move a rule on the pointer receiver to the value receiver, and declare a promoted one on the outer type. A method with a rule's exact signature that means something else gets another name, or its type leaves the wire types. A pointer member, such as `*Token`, is judged at the type it points to, so a value rule there stays, and a method of another signature, such as `flag.Value`'s `Set(string) error`, is no rule and stays.
2. `Derive` holds each event's `Data` type on a `Stream` row, an adapter's events included, to every rule it holds an answer's type to, the rule methods of step 1 among them. Fix a refused event type as you would an answer type: for example, move a marshal method on the pointer receiver alone to the value receiver, and give a union's case a member type the union carries.
3. `Derive` refuses a request type with a member promoted through an embedded pointer under an unexported name, an unexported struct or an exported type under an unexported alias, which `encoding/json` cannot allocate to decode into. Embed it under an exported type name, or by value. An answer type keeps it.

### Wire

1. A slice of a `uint8` kind with no reader of its own whose element has a reader of its own, such as `[]Octet` where `*Octet` has `UnmarshalText`, is read as a JSON array of the forms that reader takes: send a value of it as an array, each item read through the element's reader, and never as base64 text, which the binder now refuses for it. On a `Keyed` row, a request the binder refused for base64 text had no effect, so send the array under a new `Idempotency-Key`; a resend of a write the previous release already took, sent with the same bytes, key and credential under the current `Wire-Version` so that it passes the binder's earlier checks and its fingerprint matches, gets that write's answer while its record is kept. An answer of a slice of a `uint8` kind with no writer of its own whose element has a writer is held to the array `encoding/json` writes, which the binder refused before, and `Derive` takes a `Count` on such a slice. A slice of a `uint8` kind with no codec of its own on a side whose element has none there either stays base64 text there.

## A Keyed resend replays only its own request's record

### Wire

1. Settlement answers `outcome_unknown` where the record `Confirm` finds holds another `Credential` or `Fingerprint` than the run's, as a store keeping a record past its `Expires` may answer once its clock steps back; it answered that record. A record whose `RunID` or `Expires` differs is still the answer.
2. A query `url.ParseQuery` refuses is fingerprinted by its raw bytes, so against a record written from this release on, a `Keyed` resend under the same `Idempotency-Key` that corrects such a query, or that sends one where a query that parses ran, answers `idempotency_key_reused`; it replayed the other request's answer. A query that parses keeps its fingerprint, so a record an older release kept for a malformed query still replays to its corrected resend until it expires: send the correction under a new key, since the `bad_query` it answered ran nothing.

## httpwire builds on httpserver/v3 v3.0.0-dev.56 and jsonx/v2

This change requires httpserver/v3 `v3.0.0-dev.56`, whose `DecodeJSONInto` names each refusal with `DecodeRefusalError`, and `github.com/cplieger/go/jsonx/v2`.

### Source

1. Where your code reads an error from `DecodeJSONInto`, take httpserver's steps in [DecodeJSONInto names each refusal with DecodeRefusalError](../../httpserver/docs/migrating.md#decodejsoninto-names-each-refusal-with-decoderefusalerror).

### Wire

1. A refusal the binder's own reading leaves to `encoding/json`, such as one under a member typed as a non-empty interface, falls back to `encoding/json`'s path, which jsonx/v2 does not place where the row's request type holds an interface or a type that decodes itself outside jsonx's standard-library set: it answers `invalid_body` with no field.

## The client floor's message is one fixed line

### Source

1. Set `ClientFloor.Message` to the line your `Message` func returned, as a string: the one line naming this server's version and the client release to install. It is no longer given the client's version, so it names none. An app that also moves to `Client-Version` (next section), such as grelot v2, makes both edits at once.
2. Give every `ClientFloor` a `Message` of one line, a test's included: `New` refuses an empty one, one holding a line break or a control character, and one over 4096 bytes.

### Wire

1. Every `upgrade_required` the floor writes carries that line, for a version below the floor and for a missing `Client-Version` where `Required` asks for one, and no text the request sent.

## One Client-Version header

### Source

1. Replace `ClientHeader: "<name>"` in a `Table` with `ClientVersion: true`, and keep `WithClientFloor`.
2. Have every client the app ships send its version in the `Client-Version` request header (`httpwire.HeaderClientVersion`, `CLIENT_VERSION_HEADER` in `@cplieger/httpwire`) where it sent the table's own name, such as grelot v2's `Grelot-Version`. A response header the server sets under that old name, such as its own version, is another header and stays as it is.
3. Drop the second argument of each `CheckHeaders` and `HeaderFields` call.
4. Rename a row `Headers` field or a header scheme's `Param` named `Client-Version`, and the client that sends it: `Derive` refuses either, as it refuses `Wire-Version`, whether or not the table's `ClientVersion` is set.

### Wire

1. The floor reads only `Client-Version`. A client that still sends the old request header sends no version to the new floor, so `ClientFloor.Required` decides whether it gets `upgrade_required` or its request goes on.
2. On a table whose `ClientVersion` is set, `x-client-floor` and each row's header parameter name `Client-Version`. Regenerate the document, the reference and the clients: Wire-Version moves.

## Upstream carries no message

### Source

1. Remove `Message` from each `httpwire.Upstream` literal: an `Upstream` names the other service and the status it answered, never its text. Where a person should see why that service failed, word it in `Error.Message`, a `Reason` or a typed `Detail` from facts the handler checked, never from the service's own text.
2. A test that read `Envelope.Upstream.Message` drops that check.

### Wire

1. The envelope's `upstream` member is `service` and `status` alone. A decoder ignores a `message` an older server still sends there, but an older decoder, Go's `DecodeEnvelope` and `@cplieger/httpwire`'s `decodeEnvelope` alike, refuses an `upstream` that carries none: rebuild each Go or TypeScript client that decodes the envelope, such as grelot v2's CLI, on this release and ship it together with the server that sends the new member.
2. Regenerate the document, the reference and the clients: Wire-Version moves.

### Testing

1. `ErrorEnvelope.upstream` has no `message`: drop it from `createFakeServer`'s `refuse` options and from the envelopes a test expects.

## A handler may answer a guard's code on a write, only a guard answers a 401, and every 429 carries a wait

### Source

1. A row that is not `Keyed`, a write included, may list in its `Codes`, or map through its owners, a code the catalog flags `PreLookup`, such as `rate_limited` for a write's own throttle. Its handler answers the code only on paths that keep the code's `NoEffect`, when the code has it.
2. `Derive` refuses a `PreLookup` code on a `Keyed` row, and every 401 a row lists or any owner maps, a table's and an adapter's owners included, `PreLookup` or not. Remove or remap each such entry: only the guard's `Admit` answers a 401. A 401 written through the catalog after admission is refused, a `PersonGuard`'s included. Where a handler refuses a proof the person typed or presented, such as a password, a code or a passkey assertion, answer a 403 code of your own instead.
3. `NewCatalog` refuses an app's or library's own 429 with no `Spec.RetryAfter`. Give each one a default wait of at least a second.
4. `NewCatalog` no longer refuses a `PreLookup` code without `NoEffect`. Flag a guard's code that way when its refusal still has an effect, such as a throttled request the guard still counts. Serve such a code to a `@cplieger/reactive` client only once its fetch decides a resend on `no_effect` alone. A `WithHold` refusal is written as returned only when its code is `PreLookup` and `NoEffect`.
5. `RequirePerson`, and the binder on a `PersonOnly` row, refuse a `PersonGuard` answer holding a code reserved from guard answers, such as `wire_mismatch` or `internal_not_run`, as they refuse one off the row's union. Return a code of the row's union that is the guard's own, and `PreLookup` on a `PersonOnly` row.
6. `New` checks the codes your guard's `Codes` answers for a `Session` `Access` of each `RecentAuth` form, which it is asked on a row listing `PersonActions`, as it checks those for each row's own `Access`: answer only `PreLookup` codes there, and none reserved from guard answers.

### Wire

1. An answer carries its `Error`'s own positive `RetryAfter`, else its code's default. A 503 whose handler sets a wait now carries that wait where it carried the catalog's, and `held_limit`, `rate_limited` and `too_many_auth_failures` carry 1, 1 and 60 seconds when the writer gives none.
2. `pre_lookup` no longer implies `no_effect`, and `@cplieger/httpwire/testing`'s contract no longer says `preLookup` is a subset of `noEffect`: a client decides a resend on `no_effect` alone.
3. A guard's refusal the binder cannot write as given answers `internal_error` in place of `internal_not_run` when the catalog holds its code without `NoEffect`, since the guard may have acted. Such a refusal holds a code outside `Codes` for the row's `Access`, is a 401 with no challenge, carries a `Detail` or a field its code cannot carry, or does not fit `MaxEnvelopeBytes` once its fields are cut. A `PersonOnly` row's `Person` answer off the row's union, not `PreLookup`, or holding a code reserved from guard answers, answers the same way, and a bare `internal_error` from the guard still answers `internal_not_run`. Inside a handler, `RequirePerson` answers a `Person` answer off the row's union, or holding a code reserved from guard answers, as `internal_error`. After `internal_error`, read the request's result before you send it again.
4. Regenerate the document, the reference and the clients: the embedded concept docs changed, so Wire-Version moves.

### Testing

1. In a test that refuses an app's own 429 through `createFakeServer`'s `refuse`, give it a positive `retryAfterMs`, a safe integer of milliseconds: `refuse` throws for a 429 with no wait, and knows only the built-in 429 defaults of `held_limit`, `rate_limited` and `too_many_auth_failures`. A positive `retryAfterMs` now replaces a built-in default, as the server's writer does, so a test that gave its own wait expects that wait.

## Derive refuses more type shapes, and the answer check runs no reader

### Source

1. `Derive` refuses a request or answer type whose pointers and `httpwire.Null`s enter a cycle with no JSON object or array between, such as `type P *P` or `type Link *httpwire.Null[Link]`, on the side the row reads or writes it, and `NewCatalog` refuses such a detail type. Hold the inner value in a struct member or a list, such as `type Link struct{ Next *Link }` with the member's JSON name and `omitempty`, so a request may leave the last one out.
2. `Derive` refuses, on the side the row reads or writes it, a type whose JSON or text method is promoted through an embedded pointer or interface at any depth, such as `struct{ *httpwire.Null[T] }`, `struct{ *time.Time }`, `struct{ *net.IP }` or a struct embedding an interface. `Derive` refuses the same for the type of a path, query or header field read through `UnmarshalText` and for a map key's type whose name is read or written through a text method, and `NewCatalog` refuses such a detail type. Hold the value as a named member, embed a concrete type by value, or declare the method on the outer type.
3. `Derive` and `NewCatalog` refuse a type whose preferred marshal method is on the pointer receiver alone even when its value has a marshal method too. An example is a pointer `MarshalJSONTo` beside a value `MarshalJSON`, declared on the type or promoted from an embedded `httpwire.Null`. `encoding/json` writes an addressable value of such a type through the first and any other value through the second. They refuse it where they already refused a type with a pointer-only marshal method. That is by value as a member, an array item, a map value or a Null's `V`, and as an answer or a catalog detail by value. Move the preferred method to a value receiver, or hold the type behind a pointer member. A row may also answer a pointer.
4. On the side a row carries it, `Derive` refuses a union case that names a type holding a set (a slice type with `Set`) in a member the union holds as raw JSON. Raw JSON is a `json.RawMessage` or a pointer to one, and the binder neither sorts its bytes nor rids them of repeats. Hold that member as its type in the union.
5. The answer check, which `httpwiretest.Contract` runs, runs no reading method of an answer's types. It holds a form a type's own JSON method writes to the JSON grammar. It holds a text form to a JSON string within its bounds and `Values`, and a map key's name to its key plan, whatever the type's reader would read. A test that relied on it to catch a writer whose output its own reader refuses checks that round trip in the codec's own test.

### Wire

1. A value moved into a member or a list changes the document, the reference and the generated clients. Regenerate them and update the client code that reads or sends the value.

## A get answers one resource

### Source

1. `Derive` refuses a `get` row whose answer, its `Response` or an extra success's, is a JSON array: through pointers and `httpwire.Null`, a slice or an array with no JSON or text method of its own. A slice of a byte type that has no such method either, such as `[]byte`, is a base64 string and passes. So do a type with its own JSON or text method and an object that holds a list.
2. Make each refused read a `list` row, a `GET` custom method `<noun>.all` at a path ending in `/all`, or a `get` whose answer is one object that holds the list, such as `{"codes": [...]}`, when that object is the resource the row reads. `Derive` refuses a custom method's path that one request could match together with a wildcard row's, such as `/jobs/all` beside `/jobs/{id}`: there, make the read the `list` row at `/jobs`. A list of condition codes read whole, such as `status.codes.get` at `/status/codes` answering health's `Codes`, becomes `status.codes.all` at `/status/codes/all`, answering `Codes` unchanged.
3. For a `list` row, name it `<noun>.list`, set `List: true`, embed `httpwire.Page` in the row's `Query` and answer `httpwire.List[T]`. Its handler reads the request's cursor and limit and answers one page of items with its counts and cursors, as [Paging](concepts/paging.md) states.
4. Give a renamed row's binding the new name: `New` refuses a binding that names no row.

### Wire

1. A changed row changes the document, the reference and the generated clients. Regenerate them and update the client calls. A renamed row renames its operation and its generated function, such as `statusCodesGet` to `statusCodesAll`. A `list` row's function takes the page's `cursor` and `limit` and answers one page, so the client reads the next page through `next_cursor`. An object answer moves the list into its member. Give the change in the app's release note where a client built on the old row has shipped.

## A custom method's path ends in its verb, and a DELETE takes no body

### Source

1. `Derive` refuses a custom-method row, one whose verb is not reserved, when the last segment of its `Path`, unescaped as the router matches it, is not its verb with each `_` written as `-`: `runners.stop_now` is `POST /api/runners/{id}/stop-now`. The refusal names the row, the number of the `Path` segment and the segment it wants.
2. Where the row has a reserved verb's shape (the table in the API layer guide's [section 1.1](app-api-layer.md#11-declare-every-route-as-one-row-of-its-contracts-table)) and that name is free in its table, rename the row to that verb and keep its path, such as `notes.read` to `notes.get`. Otherwise move its path to end in its verb. A read of a whole collection is never a `get`: follow [A get answers one resource](#a-get-answers-one-resource). Describe each area a rename brings in `Table.Areas`, or in `Adapter.Areas` for an adapter's rows.
3. Give a renamed row's binding the new name, such as `httpwire.Bind("notes.get", ...)`: `New` refuses a binding that names no row.
4. A row renamed to `create` returns `httpwire.Status[T]` and sets its `Location`: `New` refuses a binding that cannot set it, and a 201 answered with no `Location` answers `internal_error`.
5. A `Keyed` row keeps each answer under its row name and the request's `Idempotency-Key`, so once the row is renamed, a write resent under the same key finds no kept answer and runs again, one that settled before the deploy included. Before the deploy, let the writes in flight settle; then have each client that never read a write's answer read that write's outcome before it resends the write to the renamed row.
6. `Derive` refuses a `DELETE` row with a `Request` type or `RequestTypes`: a delete takes no request body. A delete that needs a proof or options is a `POST` custom method ending in its verb, such as `hosts.remove` at `POST /api/hosts/{id}/remove`. Move the row and its request type to that shape.

### Wire

1. A moved path or a renamed row changes the document, the reference and the generated clients. Regenerate them and update the client calls: a renamed row renames its operation and its generated function, such as `notesRead` to `notesGet`. Give each change in the app's release note where a client built on the old one has shipped.

## The description rows come from one adapter

### Source

1. `DocumentEndpoint`, `ReferenceEndpoint`, `APICatalogEndpoint`, `DocumentBinding`, `ReferenceBinding` and `APICatalogBinding` are removed. Delete the rows they declared and their bindings.
2. List `httpwire.DescriptionAdapter()` in `Table.Adapters`, `Mount` the description rows the table served before and `Skip` the others. A table that served only its document takes `d := httpwire.DescriptionAdapter()`, then `httpwire.AdapterUse{Adapter: &d, Mount: []string{httpwire.DocumentRow}, Skip: []string{httpwire.ReferenceRow, httpwire.APICatalogRow}}`.
3. Build each table's `New` with `WithSchema` given its regenerated document, and with `WithReference` exactly when the table mounts `httpwire.ReferenceRow`: `New` refuses a mounted reference row without it, and `WithReference` without that row.
4. Mount `httpwire.APICatalogRow` in at most one table per listener, and keep routing `httpwire.APICatalogPath` (`/.well-known/api-catalog`) once on the root mux, to that table's API.
5. The adapter describes area `document`. Delete a `Table.Areas` entry for `document`, and each entry no row is in any more, such as an area only the old description rows were in (`meta` for rows named `meta.openapi`).

### Wire

1. Regenerate the document, the reference and the clients: the adapter's area description and row texts can change them even where the row names already match.
2. Each mounted row is named `document.get`, `document.reference` or `document.api_catalog`, at the path it had. A table that named one otherwise, such as `document.catalog` for the catalog, renames its operation and its generated client's function once: update those client calls, and give the rename in the app's release note where a client built on the old name has shipped.

## No answer carries a trailer

### Wire

1. No answer httpwire sends carries a trailer, on HTTP/1.1 or HTTP/2: as the final status goes out, the writer drops the `Trailer` declaration under every spelling and every key under `http.TrailerPrefix`, and it drops every such key again once the handler returns; `Catalog.WriteError` and the listener responders drop them too. A producer that declared or set a trailer, before or after its status, such as a checksum after an archive's body, now sends none. Send such a value in the body, or as a header set before the status, and have a client read it there. A trailer a middleware in front of the API sets on its own writer, outside the API's, is beyond httpwire.

## A List handler opens its cursor with OpenCursor

### Source

1. httpwire adds `Call.OpenCursor(bind []byte) (pos []byte, backward bool, err error)`. A List handler calls it once per request, before it reads the page, and reads the cursor's position and direction from it in place of `Call.Position` and `Call.Backward`. Those fields still hold the same values in this tag, so a handler that reads them keeps working until it moves. Any second call in one request, and a call on a row that is not a List row, answers an error.
2. This tag takes only a nil or empty bind; any other answers an error, which the handler returns as `internal_error`, and spends the request's one call. Pass `nil`. The binder still opens the cursor before the handler: a cursor that does not open answers `cursor_invalid`, and a `Sealer` holding no key answers `sealing_key_unavailable`, without reaching it.
3. The change that seals a cursor under a bind removes `Position` and `Backward`, and then a sent cursor whose handler never calls `OpenCursor` answers `internal_error`. Move every List handler to `OpenCursor(nil)` now, before any early answer, such as an empty page, so it opens the cursor on every path.

## A scheme for an admission the request does not carry

### Source

1. httpwire adds `SchemeAmbient` after `SchemeNone`, so no `SchemeKind` value moves. Declare it for an admission on nothing the request carries, on a listener a browser can reach, such as a development bypass that admits every request as one principal: list it in `Table.Schemes` with no `Param`, name it in `Access.Schemes` on each row such a request may reach, and have the guard admit that request under its name.
2. `Table.CredentialNames()` answers `EveryWrite` for a table with a `SchemeAmbient` scheme, as for `SchemeMutualTLS`, so a write of that table that no gate covering the table's names checked answers `internal_not_run`: pass the table's names into `GateConfig.CredentialNames`, as for any table.
3. A peer on a socket no browser can reach, such as a Unix socket or an admin link, stays `SchemeNone`, so its gate-less table answers no write `internal_not_run`.
4. A `Keyed` row may name one `SchemeAmbient` scheme beside its one cookie, header or bearer scheme. `Derive` refuses any other count with "a Keyed row names exactly one cookie, header or bearer scheme in Access.Schemes, and at most one SchemeAmbient scheme beside it", in place of "a Keyed row names exactly one scheme in Access.Schemes, not N".

### Wire

1. The document leaves a `SchemeAmbient` scheme out of every row's `security` and out of `components.securitySchemes`, so no `Wire-Version` moves.
2. On a table that declares it, the gate checks every write for cross-origin: a write passes only with `Sec-Fetch-Site: same-origin` or, when it sends no `Sec-Fetch-Site`, with one `Origin` the gate admits as the app's own, and any other, a browser's from another site or a script's, answers `cross_origin_refused` (403). A script that writes to such a listener sends no `Sec-Fetch-Site` and sends `Origin` with the app's own origin.

## A listener's refusals carry the API's Wire-Version

This change requires httpserver/v3 `v3.0.0-dev.52`, whose `PreRouteCodes` lists the codes the listener's gates answer before any route.

### Source

1. `(*Catalog).Responder()` is removed. Build the responder from the API after `httpwire.New`, in the listener's wiring rather than as a package variable: pass `api.Responder()` as `GateConfig.Errors`, to `CanonicalPaths`, `WithHostResponder`, `WithLoopbackResponder`, `WithRecoverResponder` and every other httpserver writer in front of that API. An API with an empty `Prefix` claims every rooted path, so it serves its listener alone. A port that serves two APIs gives each its own `Prefix`, mounts each at what it claims, its `Prefix` with the paths under it and its `/.well-known/` rows' paths, and passes `httpwire.ListenerResponder(catalog, apis...)`, which names the API claiming the request's decoded path once cleaned, else as sent, answers a refusal no API claims through `catalog` with no `Wire-Version`, and panics when two APIs' claims meet: one `Prefix` at or under the other's, an empty `Prefix` beside another API (an empty `Prefix` serves its listener alone), or one `/.well-known/` path. A listener that serves no API passes `httpwire.ListenerResponder(catalog)`. Never hand `api.Responder()` to a library handler mounted outside the API's table.

### Wire

1. Every refusal a listener writer writes for a path an API claims carries that API's `Wire-Version`, `X-Request-Id` and `Cache-Control: no-store`, as the API's own answers do. A generated client now reads `non_canonical_path`, `host_not_allowed`, `cross_origin_refused` and the other codes the gates answer as the code where the operation's union holds it, as every row's does under item 2, where it read `unexpected`.
2. Every row's union, and so its `x-error-codes` and a generated client's codes, holds `httpserver.PreRouteCodes()` plus `internal_error`, `internal_not_run`, `not_found` and `method_not_allowed`. Every row gains `loopback_only`, `auth_https_required` and `forwarded_proto_required`, and `cross_origin_refused` where it lacked it: on a read, and on a write of a table whose `Table.CredentialNames` names no credential. Every document's `Wire-Version` moves: regenerate the document and the client.
3. `Catalog.WriteError` sends each field it writes once, under its canonical key: it first merges every ASCII spelling of each field the response holds into the canonical key, the canonical key's values first, and drops any `Content-Length` and `Transfer-Encoding` set before it, then sets `Content-Type`, `X-Content-Type-Options`, `X-Request-Id`, `Cache-Control`, and `Retry-After` when its envelope gives a delay, each to its own value alone. An inherited `Retry-After`, such as the one httpserver's rate limiter sets, stays when it gives none. `X-Content-Type-Options` is `nosniff` alone, whatever values the response held under any spelling. With no valid id in the request's context, the refusal's `X-Request-Id` and `request_id` are the one valid id the response holds under any spelling of `X-Request-Id`, else a fresh id: two valid ids that differ, under one spelling or two, give a fresh id, since the request's id is then unknown. A map key folding to a field only outside ASCII, such as `X-Requeſt-Id`, names no field: neither httpwire nor `net/http` reads it as one.
4. httpwire holds each field under one key (`docs/binder.md` states the rule). The guard admits the request as it reached the API, in the spelling it was sent. From admission on, the binder and the handler read one copy of the request with every ASCII spelling of each field merged into its canonical key, the canonical key's values first, and the writer merges the response's spellings the same way before the binder sets its fields and as the final status is sent; the caller's own request map is never changed. Two effects reach an app. (a) A handler reading `r.Header["x-name"]`, or any key that is not canonical, no longer finds a value a middleware set there: read `r.Header.Get` or the canonical key. (b) A field the app sets under two spellings on an answer goes out once under its canonical key, holding the values of both. A lowercase map key a middleware sets now counts as the field: an `Idempotency-Key` under it is the request's key on a `Keyed` row and answers `idempotency_key_unsupported` (400) on any other, and a field under two spellings gives two values, so a body sent with two `Content-Type` spellings answers `unsupported_media_type` (415). A field under one canonical key still goes out as one field line per value. A `Raw` producer's `Content-Length` goes out as the one length the writer holds it to, the first value of the merged field trimmed of leading and trailing ASCII whitespace, and as none when that is not digits alone within 63 bits; a `Content-Length` or `Transfer-Encoding` a middleware sets in front of the API is dropped, and so is a `Transfer-Encoding` the producer sets under any spelling, so no answer carries both. A `Headers` field a middleware sets under another spelling now enters the request's fingerprint, so after the upgrade a retry under an `Idempotency-Key` whose record was kept before it can answer `idempotency_key_reused` (reconcile the first write before sending it under a new key), and a `List` cursor issued before it can answer `cursor_invalid` (restart the list from its first page). A read-only census of the fleet's httpwire consumers on 17 December 2026 (twenty repositories) found no app code that indexes a request header map or sets an answer's field under a key that is not canonical, so neither effect needs a change in a known app; keys computed at run time were outside its reach. A stream bound with `BindStream` meets the same rule, its request merged and its answer's fields merged as its status is sent: an `SSE-Topics` or `Last-Event-ID` a middleware sets under another spelling now reaches sse, so it can change the topics the stream serves or the event it replays from. sse sets its own fields under their canonical keys.
5. Each field a write path owns is the path's alone (`docs/binder.md` lists them): the binder sets it to its value alone, or deletes it where the path gives it none, whatever a middleware in front of the API, a wrapper or a handler left under any spelling. (a) A JSON answer drops an inherited `Content-Type`, `ETag` or `Location` it does not set, and a kept answer and its replay drop one of those or a `Retry-After` the record does not hold, so a replay no longer gains a delay or a validator its first answer never had. (b) Every answer httpwire types itself, a refusal, a JSON or typed kept answer, the document, the API catalog and the reference page, sends `X-Content-Type-Options: nosniff` alone. (c) A `Stream` row's answer its producer writes carries `Cache-Control: no-store, no-transform`, where it was `no-store`, which forbids a compliant intermediary to transform its events; one may still buffer them. The document's transport text says so, so its `Wire-Version` moves: regenerate the document and the client. (d) A producer reading `r.Trailer` no longer finds `Cookie`, `Authorization`, `Proxy-Authorization` or a header scheme's credential there, as in `r.Header`; a client's trailers reach the producer only once a middleware in front read the body to its end. A client that read one of these fields where it went out before reads it where it goes out now.

### Testing

1. `httpwiretest.Contract` fails a `Conditional` row's 200 with more than one `ETag` value, a 200 to a case whose own `If-None-Match` matches that `ETag`, which answers 304, a 304 whose comparison 200 carries no one entity-tag, and a `Redirect` answer, a HEAD's included, whose `Location` is not one value holding more than whitespace, two values under two spellings included.

## An answer is checked as encoding/json writes it

### Wire

1. The binder reads a request member through the method that reads its type, and the answer check reads an answer member through the method that writes its type, in `encoding/json`'s order on each side: `UnmarshalJSONFrom`, `UnmarshalJSON`, then `UnmarshalText` to read; `MarshalJSONTo`, `MarshalJSON`, `AppendText`, then `MarshalText` to write. A `,string` option applies only on a side no method takes. A type with only `AppendText`, `MarshalJSONTo` or `UnmarshalJSONFrom` now crosses as that method writes or reads it.
2. The answer check no longer decodes an answer into its Go type: it holds the answer to the form `encoding/json` writes, and decodes only a member whose type also reads its own form, through that reader. A type that writes its own JSON with no JSON reader is held to the JSON grammar alone, a type that writes text with no text reader to a JSON string within its bounds and `Values`, and one that writes and reads by the same kind of method to its reader (a `time.Time` to RFC 3339 text). A float is a JSON number within its size, an integer one decimal spelling, an array exactly its length, and a byte slice base64 text. A correct answer of a type that writes or reads only one side of its form, which the check refused, now passes.
3. `Derive` and `NewCatalog` refuse an answer or error detail type that holds a type whose marshal method is on the pointer receiver alone as a member, an array item or a map value that is no pointer, and an answer of such a type by value: `encoding/json` calls that method only for an addressable value, so it writes the value two ways. Declare the method on the value receiver, or hold a pointer.
4. `Derive` refuses a union whose case gives a member a `,string` option the union type does not, which reads or writes that member in another form. Give both the same option.
5. `Derive` checks only the types `encoding/json` carries: the type of a `json:"-"` field, and the members of a type with its own form on that side, are no longer held to the row's rules.
6. A map key crosses as one plan per key type and side, `jsonshape.PlanKey`. `Derive` refuses, in a request or an answer, a key that is a pointer, an interface, a float or a bool, whatever its methods, a key whose type holds an interface in a field or an array item, and any other key that is no string or integer and has no `AppendText` or `MarshalText` on its value. In a request it also refuses a key written through a text method with no `UnmarshalText`, and an integer key read through `UnmarshalText` with no text writer on its value. Key such a map by a string, or give the key type both text methods.
7. A key is checked as a name, never as a value. A decimal key takes its type's `Range` and kind bounds whatever JSON methods the type has, and a string or text key its `Bytes` and `Values`; `Derive` refuses a `Range` on a string or text key, `Bytes` or `Values` on a decimal key, and `Count`, `Set` or `Cases` on any key. A key read through `UnmarshalText` is read through that method in a request, and in an answer check too when its type writes text. A key's failure answers its built-in code (`malformed`, `range` or `enum`), never the code the value type's `Refusal` names. Of two names a request's key reader reads as one key, the first in lexical order is kept and each later one answers `invalid_body` with `malformed` at its path. A request with a key that reader refuses, a key outside those bounds, or two names it reads alike, which the binder passed, is now refused.
8. An integer has one decimal spelling on both sides, as a `,string` integer or an integer map key: `-0` is refused as `01` and `+1` are, in a request and in an answer check. `PatternJSONInt` is now `^(?:0|-?[1-9][0-9]*)$`; regenerate what wiregen writes from it.
9. A `null` pointer item or map value is no longer held to the rules of the type it points to: a nil pointer to a list with a `Count` of at least one item passes, as `encoding/json` reads and writes it.
10. The binder sorts a set held inside an `httpwire.Null[T]`'s `V`, as it sorts every other set it reads: a handler that read such a set in the order sent reads it sorted, with repeats dropped.

## A Keyed run's log line names the client's id client_request_id

### Operations

1. The INFO line a `Keyed` request logs, "httpwire: a Keyed request runs under its own request id", names the inbound id the access log shows as `client_request_id`, in place of `inbound_request_id`. Update any log query that joins a `Keyed` write's access line to its run by that attribute.

## The binder reads every member encoding/json writes

### Wire

1. A `,string` boolean, float or `json.Number` member is read inside its JSON string, as `encoding/json` writes it (`"true"`, `"1.25"`); the binder refused it before, and refuses its bare value now. A `json.Number` member with no option is read as a JSON number, which the binder refused before.
2. A `,string` member whose type has a method that reads it is read as that type reads itself, and an answer member whose type has a method that writes it is checked as that type writes itself, since `encoding/json` ignores the option on the side a method takes. A bare value for a type with `UnmarshalText` is refused, as `encoding/json` reads that type from a JSON string alone. A `,string` string member refuses a quoted `null`, which `encoding/json` reads as the empty string or a nil pointer: send the string's own JSON string literal.
3. A tagged unexported embedded struct is one member, a struct field whose json tag has no name and the `embed` option is flattened, as the default Go 1.27 build reads it, and a struct reached twice at one depth no longer drops the members of the structs it embeds, as `encoding/json` reads both; the binder answered `unknown` for them before. A request type whose members change this way now takes the members its Go clients send.
4. An answer check takes an answer that leaves out the members a nil embedded pointer promotes, as `encoding/json` writes it. A request still sends them unless their own field is a pointer or under an omit option that applies (`omitempty` never omits a struct): promotion adds no optionality.
5. The new package `github.com/cplieger/go/httpwire/jsonshape` holds this rule for any reader of a type: `Members` answers each member's path, presence and quoting on each side (`QuotedOn`), `Select` selects the members of a struct any reader describes by its fields, `Classify` answers a type's `Codec` on each side from the methods it has, and `PlanKey` a map key's plan. `httpwire.RequestMemberOptional` says whether a request may leave a member out.

### Table

1. `Derive` refuses a request type with a tagged embedded pointer to an unexported struct, which `encoding/json` cannot allocate and panics decoding, and a request or answer type with the `embed` option and no json name on a field that is no struct, which `encoding/json` versions carry differently. Export the type or embed it by value, and drop the option. A type with its own form on that side is left to its method.

## Derive refuses Cases on a type that decodes its own JSON

### Table

1. `Derive` refuses a request type that declares `Cases` and decodes its own JSON with `UnmarshalJSON`, as it already refuses `Values`, `Range`, `Bytes` and `Count` there: the binder hands such a type to its decoder and never checks a case, so the generated client published cases the server did not hold it to. Check the cases in `UnmarshalJSON` and drop `Cases`, or drop `UnmarshalJSON` and let the binder check them.

## A guard records the refusals it did not decide

Decided by vote 13412, amended by vote 14367.

### Source

1. An app with its own guard adds `Refused(r *http.Request, row string, e *httpwire.Error)`, making it an `httpwire.RefusalAuditor`, and records each refusal there as it records its `Admit` and `Person` refusals. The binder hands it each 403 refusal the catalog writes after admission and the answer sends, that neither its `Admit` nor its `Person` returned (not a 403 a producer writes itself, nor a kept answer a resend replays), as [Refusals the guard did not decide](binder.md#refusals-the-guard-did-not-decide) lists, once, just before the answer is sent; `r` holds only the method, the socket peer's address (`RemoteAddr`) and the handler's context, with `PrincipalOf(r.Context())` the admitted principal. Record the code, the row and the principal, never the refusal's message, field paths or `Upstream` as written. An app on access/fleet's guard has nothing to wire once it takes the access release whose guard implements it.
2. Drop any security-log call an app put in a binding or predicate for the same refusal, such as an admin test, or the refusal is recorded twice.

### Testing

1. `httpwiretest.AccessMatrix` keeps the guard's `Refused`, so the binder hands it what it would in production. The matrix's stub rows refuse nothing after admission, so a guard sees a call only for a refusal an option passed to the matrix answers after admission, such as a hold's.

## A write's gate must check the table's credential names

Decided by vote 13227 (ruling 15144).

### Source

1. On a table whose `Table.CredentialNames` names a credential, a write passes only below a gate whose cross-origin check covers every name `Table.CredentialNames` answers (`httpserver.CrossOriginCovers`), not below any gate. The binder answers `internal_not_run` to a write below a gate whose check does not cover them (its `GateConfig.CredentialNames` miss a cookie of the table, or do not set `EveryWrite` where the table needs it; `EveryWrite` covers every table), as it does to one with no gate in front, and logs each case once per row, the short gate's line naming the uncovered credential: build each port's names from `table.CredentialNames()` of every table it serves, merged with your own.

### Testing

1. Mark a test's write as gated with `httpserver.WithTestAuthorityCovering(ctx, host, table.CredentialNames())`, in place of `httpserver.WithTestAuthority(ctx, host)`, which now answers `internal_not_run` on such a table. `httpwiretest.Contract` fails a write case not marked that way, and `httpwiretest.AccessMatrix` marks its requests that way itself.

## Wire-Passive marks a read the client starts on its own

Decided by vote R-1 (ruling 15305).

### Table

1. `Derive` refuses a row `Headers` field, a header scheme's `Param` and a `ClientHeader` naming `Wire-Passive` (`httpwire.HeaderPassive`): it is the wire's own header, like `Wire-Version`. Rename such a header.

### Wire

1. Every document's concepts name `Wire-Passive: ?1`, the mark a client sends on a read it starts on its own (the change feed's re-read or catch-up), so every document's `Wire-Version` moves: regenerate the document and the client. The binder neither reads nor strips the header; a guard that tracks a person's activity reads it, and counts any other value as activity.
2. TypeScript: `PASSIVE_HEADER` from `@cplieger/httpwire` names the header.

## Derive refuses a path segment the gates refuse

### Table

1. `Derive` refuses a `Prefix` or row `Path` with a literal segment that is, or percent-decodes to, `.` or `..`, or that holds a `\`, `%2F` or `%5C`: httpserver's `CanonicalPaths` answers every request that spells such a path as declared `400 non_canonical_path`. Rename the segment.
2. `Derive` refuses three spellings that served a row under `/.well-known/` past the one-suffix and `Public` checks: a `Prefix` whose first segment is `.well-known`, written or percent-encoded; a row `Path` whose first segment percent-decodes to `.well-known` without being written so (`/%2Ewell-known/a`); and, on a table with no `Prefix`, a `Path` of two or more segments whose first is a wildcard (`/{group}/info`). A row meant for the root `/.well-known/` declares its own `Path` `/.well-known/<suffix>`, outside the `Prefix`. A row meant to stay below its `Prefix` renames the segment. A table under `/.well-known/` moves its `Prefix`. A table with no `Prefix` gives such a wildcard row a literal first segment.
3. A `Derive` refusal of a `Prefix`, a row `Path` or two overlapping rows names the rows, the field and, for one segment's fault, the segment's number (`row "jobs.get": Path segment 2 is empty`), never the path's text. A segment the gates refuse is reported before any other fault of the same field. A test that matched a path in the error text matches the row name and the reason instead.

## Every row lists non_canonical_path

### Wire

1. Every row's union, and so its `x-error-codes` and a generated client's codes, gains `non_canonical_path` (400, `NoEffect`, `PreLookup`), which httpserver's `CanonicalPaths` answers in front of every route. Every document's `Wire-Version` moves: regenerate the document and the client.

## A table answers its credential names

Decided by vote 15311 (A 13/13, closed 15 Dec).

### Source

1. Build `GateConfig.CredentialNames` from `table.CredentialNames()`, the `*Table` you pass to `New`, where you called `api.CredentialNames()`: `(*API).CredentialNames` is removed. It answers the same names and is callable before `New`, so a port's gate config no longer waits for the API. An app that kept its own copy of the rule deletes it and calls the method: grelot v2 deletes its `credentialNames` copy, subflux drops its test copy, and access edits `docs/fleet.md` and `fleet/README.md` to name `table.CredentialNames()`.

## Derive writes each row's default status

### Source

1. `Derive`, `New` and `API.Table` answer every row with its `Status` set: the status the row names, else 200, 204 for a JSON row with no `Response`, or 302 for a `Redirect`. Code that reads a zero `Status` as the kind's default reads `Status` itself.

## Page fixtures record the gates' path refusals

### Testing

1. A `PageCase` in `PAGE_FIXTURES` (`@cplieger/httpwire/testing`) may carry `refused: true`: the listener's gates answer 400 `non_canonical_path` before any page matches, so the case has no `name`, `params` or `redirect`. A router test built on the fixtures expects no page and no redirect for it. The cases that moved to `refused` are a path segment holding an encoded `/` (`/library/a%2Fb`, which matched `item` with `id` `a/b`), an encoded dot segment (`/library/%2e%2e`, which matched `item` with `id` `..`), and a path ServeMux would clean (`//library`, `/library//a`, `/library/x/../a`, which redirected).

## A Keyed handler's lookup miss and own field checks are kept

### Wire

1. A `Keyed` row whose handler answers `not_found`, `invalid_body`, `bad_query` or `bad_header` now answers that code and replays it to a resend under the key, where it answered 502 `outcome_unknown`. The binder keeps each as it keeps `stale_version`, since each is `NoEffect`: the handler commits nothing for it.

## NoEffect and PreLookup on httpserver's pre-handler refusals

This change requires httpserver/v3 `v3.0.0-dev.43`, which flags `not_found`, `loopback_only` and `host_not_allowed` `NoEffect` and refuses an encoded `/` (`%2F`) in a path segment. Take httpserver's own steps first.

### Source

1. A guard may declare `host_not_allowed` and `loopback_only` in its `Codes`: the catalog now flags both `PreLookup`, since httpserver answers them before any handler runs. A handler that answers either on a row that is not `Keyed` answers `internal_error`, logged, unless the row lists the code in `Codes`, as for any `PreLookup` code.
2. `not_found` is `NoEffect` and stays outside `PreLookup`, because a handler answers it for its own lookup miss: a handler's `not_found` answers 404 as before, on every row.

### Wire

1. `host_not_allowed` and `loopback_only` carry `no_effect` and `pre_lookup`, and `not_found` carries `no_effect`, in every row's `x-error-codes` and in the envelope's `no_effect`. A client that resends on `no_effect` now resends those three. Every document's `Wire-Version` moves with them: regenerate the document and the client.

## Upgrading to v1.0.0-dev.56

This dev tag serves `Keyed` rows, which `New` refused before, lets a row ask a recent full sign-in where it asked a recent step-up of any form, cuts the idempotency store to two calls, holds one claim per row and key with no join or hold, answers a record as the store holds it, with no cross-check or permission check of its own, fingerprints a `Keyed` request's body by its bytes, drops the replay observer and the store registry, publishes only the window in `x-idempotency`, lets a `Keyed` row run without `WithHold`, refuses an in-row person action on a `Keyed` row, runs a `Keyed` request under a request id of its own, holds each reserved row verb to its shape, adds the built-in code `action_unresolved`, runs a held or streaming row only under its admission's own context, moves to sealed v2, sealing cursors and handles under its own derived key, hands a typed detail decoder an integer whose token rounds as `NaN`, refuses a guard declaring a code only the binder answers, leaves the cross-origin check to httpserver's gates, exports every built-in code as a constant, and drops `IdempotencyKey.Credential`.

### Source

1. `New` accepts a table with a `Keyed` row, and serves it as `binder.md`'s Idempotency section describes, where it refused one, naming the row.
2. `Access.RecentAuth` is a `Recency`, where it was a `bool`: write `RecentAuth: httpwire.RecentStepUp` where you wrote `RecentAuth: true`, and `httpwire.RecentFullSignIn` on a row a code step-up must not satisfy, such as rotating a key. A guard reads the form from the `Access` it is handed and answers a session past it with its recent-auth refusal: under access, call `RequireRecentFullAuth` for `RecentFullSignIn` and `RequireRecentAuth` for `RecentStepUp`. `Guard.Codes` answers the refusals of the form it is handed, and a row listing `PersonActions` now holds the guard's codes for both forms, since `PersonGuard.Person` may ask either. `Derive` refuses a `RecentAuth` past `RecentFullSignIn`. `httpwiretest.AccessMatrix` takes a `SessionStepUp` credential, a session that stepped up by a code only, and `SessionRecent` is now a session that signed in in full recently: your `Expect` gives `SessionStepUp` the code your guard refuses it with on a `RecentFullSignIn` row.
3. An `IdempotencyStore` of your own implements two calls, `Load(ctx, k)` and `Confirm(ctx, k, a, insert)`, with no time parameter: it keeps one record per `k.Sum()`, judges each record's `Expires` by its own wall clock and expires records itself. Delete its `Holder`, `Sweep`, `Mark` and `LatestExpiry` and their holder index, tombstones and mark. `k.Sum()` now hashes the row and key alone; the record's new `KeptAnswer.Credential` carries the credential's digest, which `KeepAnswer` fills. `HolderSum`, `CredentialSum` and `SlotGrace` are removed: a record ends at its `Expires`, after which the key runs as new.
4. Delete `IdempotencyOptions.MaxPerCredential`: a credential's `Keyed` requests in flight are capped at 1,000, fixed, beside 10,000 overall, and each is counted until its answer is written. `OutcomeJoined` and `IdempotencyPolicy.Concurrent` are removed.
5. `KeptAnswer.Unconfirmed` is removed: a store that holds a record it will not replay deletes it instead, and the key then runs as new.
6. `KeptAnswer.Scope` is removed: a replay checks no permission past the guard, which admits every attempt before the record is looked up, so a store has no scope to keep.
7. `IdempotencyOptions.Observer`, `IdempotencyEvent`, `IdempotencyOutcome`, `OutcomeReplayed` and `OutcomeReused` are removed: count replays and reused keys from your own logs or metrics. `New` takes any non-nil `IdempotencyOptions.Store`, where it refused a store another `New` was given, a store passed by value and a pointer to a zero-size type; you keep one store per serving process, which holds its exclusive lock.
8. Delete `Endpoint.Result` from each `Keyed` row: a client reads the write's resource through the row that serves it. `IdempotencyPolicy` keeps `WindowS` only; `Scope`, `Kept` and `Result` are removed.
9. `New` no longer requires `WithHold` for a `Keyed` row, only for a `Held` row: drop a `WithHold` you passed only because the table has a `Keyed` row.
10. `Derive` refuses `PersonActions` on a `Keyed` row that is not `PersonOnly`, since a kept answer must not depend on a `RequirePerson` decision taken inside the run: make the row `PersonOnly`, so the guard decides its actions at admission, or drop `Keyed`.
11. `Derive` holds a row whose verb, its name's last segment, is reserved to that verb's shape (app API layer guide rule 1.1): `list` a `GET` row with `List` set; `get` a JSON or Raw `GET` row that is not a list; `create` a JSON `POST` row whose one success is 201; `save` a `PUT` row with `IfMatch`; `delete` a `DELETE` row; `start` a `POST` row answering 202 whose union holds `job_running` at 409; `cancel` a `POST` row; `stream` a `GET` `Stream` row. Any other verb is a `GET` or `POST` row, and `Derive` refuses it on `PUT` or `DELETE`. A `create` row's binding answers `httpwire.Status[T]`, which `New` checks, and a 201 with no `Location` answers `internal_error`, logged. `PATCH` is no longer a row method, since no verb's shape takes it. Rename each refused row, for example a plain `GET` collection `jobs.list` to `jobs.all` or a `List` row, a `POST` `settings.save` to a `PUT` under `IfMatch` or a custom verb such as `settings.change`, and a `DELETE` `items.drop` to `items.delete`, then regenerate the document and the client, whose operation ids and function names follow the row names.
12. Answer a further press on an object whose earlier outside act is unresolved with the built-in `action_unresolved` (app API layer guide rule 4.7): list it in the row's `Codes` and return `&httpwire.Error{Code: httpwire.CodeActionUnresolved, Detail: httpwire.ActionUnresolved{ActionID: row, Since: pressed}, RetryAfter: left}`, with `RetryAfter` the time left in the act's bound or zero. Delete an `action_unresolved` entry from your own `NewCatalog` set unless it only rewords the code: `NewCatalog` refuses one with another status, flags or detail type.
13. Pass `Admitted` a context you cancel when the credential ends on every `Held` or `Stream` row (the `holds` argument is true): such a row admitted with a nil context answers `internal_not_run`, logged naming the row, and never runs, where it ran under the request's context and outlived a revoked credential. A row that does not hold still runs under the request's context when `ctx` is nil.
14. Move to `github.com/cplieger/go/sealed/v2` in the same change, following sealed's own `docs/migrating.md` from v2.0.0-dev.1: httpwire requires it, and `WithSealer` takes a v2 `*sealed.Sealer`. Keep passing the key file's `Sealer()`: httpwire seals every cursor and handle under that sealer's `Derive("httpwire/v1")`, never the sealer itself, so leave httpwire's 24-hour cursors and your handles' ttls out of the key file's `WithLongestTTL` bound.
15. Declare each bound method and `Refusal` on the wire type's value, or on a type it embeds by value: `Derive` decides from the type alone, never by calling it, so a method reached only through an embedded interface, or a pointer-receiver method reached through an embedded pointer, now counts as none. A `Refusal` reached that way is refused, naming the type, where an embedded interface's panicked inside `Derive` and an embedded pointer's pointer-receiver method was taken.
16. Drop from your guard's `Codes` `internal_error` and every code of httpwire's own but `person_required` and `accounts_unavailable`, such as `internal_not_run` or `account_mismatch`: the binder answers those itself, and `New` now refuses a guard declaring one, naming the code, where it accepted any code the catalog flags `PreLookup`. `httpwiretest.AccessMatrix` fails an `Expect` giving one of the same codes, `bad_body` included, where it failed only `internal_not_run`, `internal_error` and `account_mismatch`.
17. Take this tag in the same change that moves your product port onto httpserver's `HTTPSGate` and `HTTPGate`. `WithOrigins` is removed, and httpwire mounts no cross-origin check: build each port's `GateConfig.CredentialNames` from the credential names of every table it serves, merged with your own names (`table.CredentialNames()`; at a pin before the change "A table answers its credential names", `api.CredentialNames()`), and drop your `WithOrigins` option. A write row of a table with a cookie or mutual-TLS scheme reached with no gate in front answers `internal_not_run`, logged at Error once per row; a test of such a row marks its request gated with `httpserver.WithTestAuthority(ctx, host)` (from the change "A write's gate must check the table's credential names" on, `httpserver.WithTestAuthorityCovering(ctx, host, table.CredentialNames())`), and `httpwiretest.Contract` fails a write case of such a table whose request is not marked. `httpwiretest.AccessMatrix` marks each request it serves that way, where it sent `Sec-Fetch-Site: same-origin` with each write. httpwire requires httpserver/v3 v3.0.0-dev.33.
18. Name a built-in code by its exported `errcode.Code` constant where you wrote its string: `httpwire.CodeNotFound` for `"not_found"`, `httpwire.CodeBadQuery`, `httpwire.CodeActionUnresolved` and so on, one `Code` constant for each of httpwire's and httpserver's codes the catalog holds from its start, named after the code in Go case (`CodeHTTP11Required`, `CodeUIUnbuilt`). A misspelt name then fails the build where a misspelt string failed only `Derive`. The strings still answer the same, so this step is optional.
19. `IdempotencyKey.Credential` is removed, since the binder never read it: drop `Credential:` from any `IdempotencyKey` literal. `IdempotencyKey` holds the row and key, and `Sum` is unchanged.

### Wire

1. A request arriving while another on its row and key is looked up or run answers `idempotency_in_flight` at once, its `retry_after_ms` the first request's remaining budget, where it waited for the first run's answer. A resend after `outcome_unknown` replays the record its run committed or runs once more, where the key was held until the run's `Expires`.
2. `x-idempotency` carries `window_s` only: `concurrent`, `scope`, `kept` and `result` are gone, so every document with a `Keyed` row has a new `Wire-Version`. The TypeScript fixture's `TransportSpec.replay` holds `windowMs` only.
3. `idempotency_record_stale` and `idempotency_record_expired` are removed from the catalog, every `Keyed` row's union and `WIRE_CODES`: a record replays as the store holds it, a kept refusal whose code has left the row's union included, and the store answers no record past its `Expires`. Drop both from any client switch.
4. A `Keyed` row's handler that returns a guard's code, or any code the catalog flags `PreLookup`, keeps nothing and answers `outcome_unknown`, where the refusal was kept and replayed. A handler's `store_unavailable` answers as written with no record, where it answered `outcome_unknown`, so a resend under the same key runs once the store opens. Settlement answers the record `Confirm` finds even when its `RunID`, fingerprint or `Expires` differ from the run's, where it answered `outcome_unknown`.
5. A `Keyed` request's fingerprint hashes its JSON body's bytes as received, where it hashed a canonical form, so a resend under the same key that orders members, spaces or spells a number otherwise answers `idempotency_key_reused`. A client resends the bytes it sent first.
6. `idempotency_credential_changed`'s remediation is "This key's request was made under an earlier sign-in and was answered there. Check whether the action happened before doing it again.", and `idempotency_store_full`'s "Retry after earlier requests on this account finish."
7. A `Keyed` request runs under a fresh request id the binder mints, never its inbound `X-Request-Id` or the one a middleware put in the context: its answer's `X-Request-Id`, its refusal's `request_id` and the kept `RunID` carry the fresh id, and an INFO line names it beside the inbound one. Correlate a `Keyed` write's access line with its answer through that line.
8. The catalog and `WIRE_CODES` gain `action_unresolved` (409, `no_effect`, detail `action_id` and `since`, `retry_after_ms` when the handler sets the act's remaining bound). A `Keyed` row's handler that answers it keeps it, and a resend under the key replays it.
9. `decodeEnvelope` answers a number in `detail` whose token rounds onto an integer it does not spell (`9007199254740993`, `503.00000000000001`) as `NaN`, where it kept the rounded value, so a generated detail decoder answers `decode` for it as the client does for such a number in a body. A detail number whose token spells it, and a fraction, are kept.
10. The catalog and `WIRE_CODES` gain httpserver's `non_canonical_path` (400, `no_effect`), which its `CanonicalPaths` answers before any route: add it to any client switch over `WIRE_CODES`.

### Stored state

1. No earlier tag served a `Keyed` row, so a store holds no record to move: every record is written under this tag's `IdempotencyKey.Sum`, credential digest and body-bytes fingerprint.
2. A list cursor or a `Seal` handle sealed before the upgrade no longer opens, since httpwire now seals under its own derived key: a cursor answers `cursor_invalid`, so the client reads the list again from its first page, and a handle's `Open` answers `ErrSealed`. After a key rotation every open cursor and handle stops opening the same way, since the derived key holds no previous key.

## Upgrading to v1.0.0-dev.55

### Source

1. `httpwiretest.Expect` takes the derived row: `func(row *httpwire.Endpoint, c Credential) errcode.Code`, a copy whose `Access` and `PersonActions` the matrix owns, where it took `(a httpwire.Access, c Credential)`. Read `row.Access` where you read `a`, and `row.PersonActions` to predict a guard's per-action refusal, such as a step-up on a person-only write that lists actions without `RecentAuth`.

### Wire

1. `AccessMatrix` sends `Sec-Fetch-Site: same-origin` with every write, so a write whose credential carries a cookie scheme's cookie reaches the guard, where it answered `cross_origin_refused`.

## Upgrading to v1.0.0-dev.54

### Source

1. `httpwiretest.AccessMatrix` takes an `httpwiretest.Expect` after the credentials: `AccessMatrix(t, table, guard, creds, expect, options...)`. It answers the code your guard refuses a credential with on a row of a given `Access`, or `""` where the guard admits it. The matrix no longer carries its own copy of access's refusal codes. Take the `Expect` your guard's owner ships beside the guard. With a stand-in guard of your own, write its `Expect` beside it from the same policy. The matrix no longer checks a scope refusal's `error="insufficient_scope"` challenge, because which code is a scope refusal is the guard's policy, so check it in the guard's own tests. The matrix now also fails a guard whose `Shape` names a principal kind other than the admitted principal's.

## Upgrading to v1.0.0-dev.51

### Wire

1. `API.ServeHTTP` sets the request's `Pattern` to the row's pattern when a row answers, such as `GET /api/library/{id}`, and to `""` for any other answer (a 404, a 405 or `upgrade_required`), as `http.ServeMux` does for its own. httpserver's `WithRecordRouteMetric` then records each row's route, and a miss as `unmatched`, where it recorded the mount prefix. The access line does the same under `WithTemplatePathsUnder`, and the default access line still records the request path. Move a dashboard or alert keyed on the prefix (`route="/api/"`) to the row routes. A wrapper between the outer mux and the API that replaces the request, such as `http.StripPrefix` or `httpserver.RouteDeadline`, drops the pattern, so mount the API directly under the outer mux.

## Upgrading to v1.0.0-dev.49

This dev tag requires a one-line `Summary` on every row and a description for every row-name area, serves the human API reference and the RFC 9727 API catalog beside the document, links both description rows from every answer, and admits Unicode noncharacters in JSON bodies.

### Source

1. Give every row a `Summary` of one line of at most 200 bytes: `Derive` refuses a row with none, one holding a line break, a control or bidi rune (textsafe's single-line set) or invalid UTF-8, and one over 200 bytes.
2. Describe every row-name area in `Table.Areas`: `httpwire.Area{Name: "jobs", Description: "..."}`, one per first name segment your rows use, and none for an area no row is in. An adapter library puts its areas in `Adapter.Areas`, and an area it describes keeps the adapter's words for your own rows in it too: do not describe an adapter's area yourself, since `Derive` refuses an area described twice (by the table and an adapter, or by two adapters), naming both. `Derive` keeps an adapter's area when a mounted row of the table is in it and drops it otherwise, and refuses an area a row is in that no describer covers.
3. Serve the reference: add `httpwire.ReferenceEndpoint(name)` to the table, bind it with `httpwire.ReferenceBinding(name)`, and pass the committed `docs/api-reference.html` to `New` with `httpwire.WithReference(page)`. `New` refuses a page rendered from another document than `WithSchema`'s, so commit both from one generator run, and a page without exactly one `<style>` element; never edit the committed page by hand. Name the rows' paths through `httpwire.DocumentPath` and `httpwire.ReferencePath`.
4. Drop the `Access` argument of `DocumentEndpoint`: `httpwire.DocumentEndpoint("meta.openapi")`. The row is always `Public`, and `New` refuses a row bound with `DocumentBinding`, `ReferenceBinding` or `APICatalogBinding` whose `Access` is another class.
5. Serve the API catalog: add `httpwire.APICatalogEndpoint(name)` to the product table, bind it with `httpwire.APICatalogBinding(name)`, and route `httpwire.APICatalogPath` (`/.well-known/api-catalog`) to the API on your root mux beside its `Prefix`, on the HTTPS port only. `New` refuses the catalog row on a table with no row bound with `DocumentBinding` or `ReferenceBinding`.
6. A row's `Path` may now sit under `/.well-known/` (RFC 8615): it is served at that path, outside the `Prefix`, so route it on your root mux as in step 5. `Derive` refuses such a row that is not `Public`, a suffix that is not one literal segment, and two rows declaring one suffix, naming both. Serve a well-known resource your app or an adapter owns as such a row, never as a handler outside the table.

### Wire

1. httpwire admits Unicode noncharacters in JSON bodies, as httpserver's decoders do (vote 11975): a body holding U+FDD0 to U+FDEF or a code point ending in FFFE or FFFF, literal or escaped, in a member name or a value, binds as sent, where it answered `bad_body` with a `malformed` field. A handler's answer holding one, sent back, binds too. Invalid UTF-8, an unpaired surrogate escape, a repeated member name and an unknown member are still refused. A field whose stored text must hold no noncharacter checks that itself, for example with `unicode.Is(unicode.Noncharacter_Code_Point, r)` over its runes.
2. The document row's answer carries `X-Content-Type-Options: nosniff`.
3. Every answer of a table bound with `DocumentBinding` or `ReferenceBinding` carries `Link: </api/openapi.json>; rel="service-desc"; type="application/json", </api/reference>; rel="service-doc"; type="text/html"`, the paths from your `Prefix` and each link only for a bound row, beside any `Link` a handler wrote; drop a `Link` your middleware set for the document.

## Upgrading to v1.0.0-dev.47

This dev tag requires `github.com/cplieger/go/httpserver/v3` v3.0.0-dev.27, the two-port listener, so an app's module graph moves to it: follow httpserver's own "Upgrading to v3.0.0-dev.27" steps as well.

### Source

1. `httpwire.ErrorResponder` is removed: `Catalog.Responder()` now answers `httpserver.ErrorResponder`. A call written `httpserver.ErrorResponder(catalog.Responder())` still compiles; write `catalog.Responder()` instead, and pass it as `GateConfig.Errors` on the listener's gates. Replace any `httpwire.ErrorResponder` you name with `httpserver.ErrorResponder`.
2. `PlainSpecs` now gives a built-in code its built-in `PreLookup`, so a library's plain set may re-word any built-in code, such as httpserver's host refusal; `NewCatalog` refused such an entry for a code flagged `PreLookup`.

### Wire

1. The catalog gains httpserver's `auth_https_required` (403) and `forwarded_proto_required` (400), both `NoEffect` and `pre_lookup`, which the listener's gates answer before any route; `WIRE_CODES` gains both, so a client generated from the document regenerates.

## Upgrading to v1.0.0-dev.46

This dev tag accepts snake-case row names, answers errcode's field facts natively, maps error types and table-level owners to codes, lets a read row's handler answer a guard code its row lists and any row's handler answer `invalid_body` with field errors, refuses `null` on a request's pointer member, adds `Null[T]` for a member whose `null` means something, and folds an HTTP adapter library's one `Adapter` into each table that lists it. The app API layer guide's rule 1.3 now serves the product API under `/api`, with no version segment. It requires `github.com/cplieger/go/errcode` v1.0.0-dev.6 and `github.com/cplieger/go/httpserver/v3` v3.0.0-dev.25. httpwire now requires `github.com/cplieger/go/sse/v3` v3.0.0-dev.17 (for `sse.ValidTopic`), so an app's module graph gains it.

### Source

1. A row name may now hold `_` in each segment, such as `toasts.mark_seen`; a segment may not end in `_` or hold `__`, and a capital letter anywhere is refused where a capital after a segment's first letter was accepted: rename such a row in lowercase.
2. `OwnerCode` gains `Type` and `Answer(err, now)`: map an error type with `Type: reflect.TypeFor[*YourError]()`, build its detail, fields or retry delay in `Answer`, and list every exported error type of the owner package in `Owner.Types`, or in `Owner.Through` with a reason when it is answered through the sentinel it wraps; `httpwiretest.Sentinels` now fails a package whose error types `Types` lacks. An entry setting neither `Err` nor `Type` is refused. Register an owner every row shares once in `Table.Owners`; it answers on a row only a code that row's union holds.
3. A `GET` row that is not `Keyed` may list in `Codes` a catalog code flagged `PreLookup`, such as `auth_forbidden`; its handler then answers that code as returned, where it answered `internal_error`. A write row or a `Keyed` row listing a `PreLookup` code is still refused, and so is a listed code that is one of httpwire's own codes or a 401.
4. An HTTP adapter library now answers one `*httpwire.Adapter`; list it in each table that serves its rows as `httpwire.AdapterUse{Adapter: x.Adapter(...), Mount: [...], Skip: [...]}`, naming every row it serves, and stop wiring its rows, bindings, code set, owners, events, sources and kinds by hand: drop its rows from `Endpoints`, its bindings from `New`, its set from `NewCatalog` and its owners from your rows. Write an adapter's code from outside an API through `api.Table().Catalog`, which holds it, never the base catalog. Grant a session's stream topics from `api.SessionTopics(p)`. An adapter library declares every topic family it grants in `Adapter.Topics` (`httpwire.Topic{Name: "toasts", PerReceiver: true}` for `toasts:<account id>`) and filters each grant it makes with `Topic.Grants`; `SessionTopics` drops, and logs at Error, an answer no declared family grants. `Derive` refuses an adapter `Topics` name that `sse.ValidTopic` refuses or that holds `:`, a name an adapter declares twice, a name two adapters of one table declare, an adapter whose `SessionTopics` is set with no `Topics`, an adapter declaring `Events` on a table with several `Stream` rows and no Feed row, a mounted row named like another row of the table, the app's or another adapter's, and a table that already carries a fold (pass `Derive` the table it was given, never its result). An adapter library sets `Endpoint.Adapter` to its `Name` on each row in `Adapter.Endpoints`, which `Derive` now refuses otherwise, where `Derive` filled it in; and `Derive` and `New` refuse a table row naming an adapter, so an app mounts an adapter's rows only through its `AdapterUse`, never by copying them into `Endpoints`.
5. `Derive` now refuses a row whose class is not `Public` when it is given no guard's codes: pass the guard's `Codes`, as `New` does with `WithGuard`. `New` without `WithGuard` prints that refusal in place of its own.
6. `Derive` refuses a `ClientHeader` that a browser's fetch cannot set (the Fetch standard's forbidden request-header names, `Sec-` and `Proxy-` names among them), since a generated client never sends it.
7. `FieldError`, `FieldRange`, `RangeUnit`, `OutOfRange` and the `FieldCode*` constants are removed: put `errcode.Field{Path, Code, Range}` values in `Error.Fields`, with errcode's field codes (`errcode.FieldRequired` and the others, `errcode.FieldDuplicate` new) or a code of the row's union, a path in errcode's grammar (`items[2].key`, `custom[host.x]`) and no message, which the writer now writes; replace `OutOfRange(p, lo, hi, of)` by `errcode.Field{Path: p, Code: errcode.FieldRange, Range: &errcode.Range{Min: &lo, Max: &hi, Of: of}}` with errcode's unit; read a decoded envelope's `Fields` as `[]httpwire.EnvelopeField` (`EnvelopeRange` for its range); `httpwire.FieldCodes()` lists the eight field codes. A domain may return `errcode.FieldErrors` and map it with an `OwnerCode` whose `Type` is that type, or one wrapping it, and no `Answer`. A wire type's `Refusal` code must now be a field code or a code of each row whose `Params`, `Query` or `Request` reaches it, which `Derive` checks. In TypeScript, rename `FieldError` and `FieldRange` imports to `EnvelopeField` and `EnvelopeRange`.
8. A row may list `invalid_body` in its `Codes`, which `Derive` refused, and its handler answers it with `Fields` for a body rule its types cannot state: replace an app code such as `body_fields_conflict` with `invalid_body` and the same fields.
9. A member whose `null` means something, which a `json.RawMessage` carried and its handler parsed, can be `httpwire.Null[T]{V, Valid}`, the `database/sql.Null[T]` shape: `null` decodes as `Valid` false, a `T` as `V` with `Valid` true, and the binder holds `V` to `T`'s bounds and `Values`. As a member it is required and may be `null`; a `*Null[T]` may also be left out. Answers may carry it too.
10. Declare `Set() bool { return true }` on a list type whose order and repeats carry no meaning, such as a filter of kinds: the binder then sorts it by its members' wire text and drops repeats before `Count` and the handler, so a page cursor opens under the same set in any order, and an answer writes it sorted with its repeats dropped. A list without the method keeps its order and repeats as before.
11. Change the product table's `Prefix` from `/api/v1` to `/api` and your proxy rule, then regenerate the document and the generated client: rule 1.3 of the app API layer guide no longer puts a fixed `/v1` in the path, and the version still travels only in `Wire-Version`. The guide's section 11 now applies the same rule to a second API, such as a host-agent or admin table: its `Prefix` holds no fixed version segment such as `/v1` either, so move such a table to a prefix without one when its callers can move with it.

### Wire

1. A document records each adapter's provenance: `x-adapter` on an operation an adapter brought, `adapter` on each `x-error-codes` entry an adapter gave, and a root `x-topics` list of every declared topic family with its adapter (`toasts:{receiver}` for a per-receiver one).
2. A field's `message` is now one fixed sentence per field code, or the remediation of a row code; a map key travels as an element (`custom[key]`) where it was a member (`custom.key`), and on the map member when it cannot be one; a refusal of the whole body or query, and every header refusal, carries no field; a field whose path is not in errcode's grammar (a member such as `user-name`, a query key such as `q-key`; a member keeps its case, so `expirationTime` is a path) or is over 4096 bytes is left out; a handler's invalid field, or a field code neither fixed nor in the row's union, answers `internal_error`. `SCHEMA_FIELD_CODES` gains `duplicate`.
3. A write row of a table with no `SchemeAPIKeyCookie` scheme no longer lists `cross_origin_refused`, since the binder mounts no cross-origin check there and never answered it; a client generated from such a table drops the code.
4. Every refusal httpwire writes or replays now puts its code on the request's `httpserver.Logging` access line as `code`, never its message, fields or detail; no code changes.
5. `invalid_body`'s remediation is now "Fix the fields the error names, then send the request again.", since unkeyed rows answer it too, and `bad_header`'s is "Fix the request headers, then send the request again.", since a header refusal carries no field; a client reading the remediation from the document regenerates.
6. A request's pointer member is omit-only: a `null` on one answers 400 `invalid_body` with a `malformed` field on the member, where the binder read it as absent. Leave the member out instead; clear a value through the row's own rule (a `clear` list). A member whose type decodes itself (`json.RawMessage`, a `json.Unmarshaler`) is still handed its `null`, a non-pointer one included, which answered `required`. Answers do not change.
7. The typed stage now checks a JSON body by reading its tokens against the row's types, where it decoded a second, boxed copy of the body, so a large body's decode allocates a small multiple of its size where it allocated about 90 times it; a member whose type decodes itself is skipped by the check. No refusal changes.
8. A list type declaring `Set()` publishes `uniqueItems: true`, httpwire writes it in an answer sorted with its repeats dropped, and its generated decoder refuses an answer that repeats an item.
9. `held_limit`'s remediation is now "Wait for an open request or stream to end, then retry.", since a guard refuses with it past its cap on open streams as a hold does past its cap on held requests. The document changes, so `Wire-Version` moves and an open client reloads; regenerate the document and the generated client.

### Stored state

None.

## Upgrading to v1.0.0-dev.34

v1.0.0-dev.32 and v1.0.0-dev.33 require an httpserver that cannot build them; take v1.0.0-dev.34 or later. This dev tag checks a cookie-carrying write's origin exactly.

### Source

1. Pass `WithOrigins` to `New` with a function that returns the origins your app is reached at, each `scheme://host[:port]`, such as `https://app.example.com`, if any client writes with a cookie scheme's cookie and sends `Origin` without `Sec-Fetch-Site`. It runs from concurrent requests, so read the live setting under a lock or from an atomic value. Without it, only `Sec-Fetch-Site: same-origin` admits such a write. Move to the httpserver/v3 release whose `CrossOrigin` takes a `CrossOriginConfig` with this tag.
2. Read `RangeUnit`'s units from `RangeUnit.Values()`, a wire enum's usual list (v1.0.0-dev.31).
3. `Derive` accepts a union member held as `*json.RawMessage` that takes its case's type, as it accepted `json.RawMessage` (v1.0.0-dev.33).

### Wire

1. A write that carries a `SchemeAPIKeyCookie` scheme's cookie, matched by name case-insensitively on every `Cookie` line, now needs `Sec-Fetch-Site: same-origin` or an `Origin` equal by scheme, host and port to a `WithOrigins` entry, and answers `cross_origin_refused` otherwise, a write with neither header included. A write with none of those cookies passes whatever its fetch headers say, and a table with no cookie scheme runs no cross-origin check, so a key or bearer client writes with no fetch header.
2. A JSON body's `,string` unsigned member reads as its number again, and a value past its kind or below zero answers field code `range` (v1.0.0-dev.30).

### Stored state

None.

## Upgrading to v1.0.0-dev.29

This dev tag lets each row name its own person-only actions, with httpwire's six action constants removed, lets any write answer `outcome_unknown`, builds the catalog in one `NewCatalog` call from each library's code set and the app's, with each retryable code's delay in its entry, holds a row's declared headers to what a browser can send, removes the outage gate, the per-row `HTTPS` flag, `Quiesce` and the `maintenance` code, answers `internal_error` for any handler that ran and answered a code saying nothing ran, makes every bound method state both ends, hashes the document's bytes as they are into `Wire-Version`, takes a row's tag as the store's opaque text, refuses a path, query or header integer a JavaScript number cannot hold exactly, adds `Table.Derived`, which tells a generator a table came from `Derive`, replaces the eight-method guard with a two-method one that returns its decision, the binder writing every answer, gives the hold the same shape: a value it returns, never a wrapper, and answers every row through one writer that holds a producer's answer until it succeeds and refuses HTTP/1.0 on a `Raw` row, hands every handler a request with no credential, a `SetsCredential` producer's hint report counting only during its run, lets a JSON row answer a bodiless 202, declares its own types for `Catalog.Responder` and `WithKeyRate`, so no exported name takes or answers an httpserver responder or limiter, and keys every wire code by `errcode.Code` on httpserver/v3.

### Source

1. Write each person-only action's name as a string where you wrote one of httpwire's constants, which are removed: `PersonSignInMethods` is `"sign_in_methods"`, `PersonTrustedProxies` `"trusted_proxies"`, `PersonKeyRotate` `"key_rotate"`, `PersonAdminAccount` `"admin_account"`, `PersonSecretRetarget` `"secret_retarget"` and `PersonAccountsArchive` `"accounts_archive"`. `Derive` now accepts any name in the code grammar of at most 64 bytes, listed once per row. On a `PersonOnly` row every listed name is the whole row's; on any other row each is decided inside the row through `RequirePerson`, which answers `internal_error` for a name its row does not list. A row that lists any name now publishes its guard's recent-auth codes, whichever names it lists.
2. Let an unkeyed write answer `outcome_unknown` where its store cannot tell whether a commit landed: list the store's owner with that mapping in the row's `Owners`, and drop any `outcome_unknown` you listed in `Codes` only to pass `httpwiretest.Contract`, which no longer fails an unkeyed write whose union holds it. A row's union holds the code only when the row is `Keyed` or one of its owners maps an error to it. Regenerate the document and the generated client.
3. Build the catalog in one call: `NewCatalog(sets ...map[errcode.Code]httpwire.Spec) (*Catalog, error)`. `Add`, `AddOwned`, `SetRemediation`, `SetPreLookup` and `SetDetail` are removed, and a catalog never changes after `NewCatalog`. Put each code you added in your own set as an `httpwire.Spec` with its `Status`, `Remediation` and `NoEffect`. Set `PreLookup: true` where you called `SetPreLookup`, and `Detail: reflect.TypeFor[YourDetail]()` where you called `SetDetail[YourDetail]`. For a code httpwire or httpserver defines, where you called `SetRemediation` or `SetDetail`, give an entry with the built-in status, `NoEffect` and `PreLookup`, your words, and your detail type if you called `SetDetail`. Every entry carries a remediation, so an entry that only attaches a detail type restates the built-in's words. `NewCatalog` refuses any other status or flag. Pass each library's set of `httpwire.Spec`, such as the route codes you passed to `AddOwned`, as its own argument beside your set: `httpwire.NewCatalog(libraryCodes, appCodes)`. callwire's `CodeSpecs()` still answers `httpserver.CodeSpec` values, which `NewCatalog` does not take: take callwire's release that follows this tag, whose `CodeSpecs()` answers a set of `httpwire.Spec`, together with this one, and pass `callwire.CodeSpecs()` as its own argument. Lift a library set of plain `errcode.Spec` values, such as toolbelt's `httpapi.CodeSpecs()`, with `PlainSpecs`, which keeps each entry's `Status`, `Remediation` and `NoEffect`: `httpwire.NewCatalog(httpwire.PlainSpecs(httpapi.CodeSpecs()), appCodes)`. Take toolbelt's release whose `httpapi.CodeSpecs()` answers `map[errcode.Code]errcode.Spec` together with this tag. `NewCatalog` refuses a code that two sets both give, even with equal entries, naming the code and both argument positions; a set may still give a built-in code its own words or detail type. For example, a code you gave with `Add` and then `SetRemediation` becomes one entry in your set, `"job_running": {Status: http.StatusConflict, Remediation: "Wait for the running job to end."}`, and an `AddOwned` code set becomes its own argument. `NewCatalog` answers every refusal in one error, where each setter answered its own; a catalog built from program data can panic on it at start, as the setters' callers did.

4. Rename a row `Headers` field naming a header a browser's Fetch forbids a script to set: the Fetch standard's forbidden request-header names (`Accept-Charset`, `Accept-Encoding`, `Access-Control-Request-Headers`, `Access-Control-Request-Method`, `Cookie2`, `Date`, `DNT`, `Expect`, `Origin`, `Referer`, `Set-Cookie`, `Via`) and any `Proxy-` or `Sec-` name. `Derive` and `CheckHeaders` now refuse each.
5. Give your own retryable 503 its delay in its `Spec`: `RetryAfter: 60 * time.Second` on a `NoEffect` 503 makes every answer of the code carry it, from a handler, a guard or `Catalog.WriteError`, in place of the `Error`'s own `RetryAfter`. `NewCatalog` refuses a `RetryAfter` under a second and one on a code that is not a `NoEffect` 503. httpwire's and httpserver's own codes keep their fixed delays: an entry restating one leaves `RetryAfter` zero or gives that same delay, and any other is refused. A 503 without one keeps the delay its writer gives the `Error`, if any.
6. A row whose owner maps an error to `store_unavailable` now passes `Derive`: the code is `NoEffect` without `PreLookup`. Map to it only your store's could-not-begin error (bolttable's `ErrClosed`), which the handler meets before anything commits.
7. Replace `WithOutage` with a store owner in each row that reads the store: list in the row's `Owners` an `Owner` whose `Codes` map the store's could-not-begin error (bolttable's `ErrClosed`) to `store_unavailable`, and let the handler return that error. Drop `DuringOutage` from every row. `WithOutage` and `DuringOutage` are removed, and no row answers a store code before its guard any more. `store_unavailable` is now in a row's union only through such an owner or, on a `Keyed` row, its replay store, and `accounts_unavailable` only through the guard's `Codes`; list it there if your guard answers it. On an earlier tag, keep `WithOutage`: `store_unavailable` reaches a handler's answer only from this tag on.
8. A `createFakeServer` `answer` for a bytes row takes the `Blob` your generated decoder returns, and the fake answers its bytes and media type, where it answered the Blob as `{}`.
9. Drop `HTTPS: true` from every row's `Access`: the field is removed. access v1.0.0-dev.24 refuses a credential sent over plain HTTP on every row itself; httpwire enforced nothing on the flag. Regenerate the document and the generated client, whose access member loses `https`.
10. Remove every `API.Quiesce` call and every `Quiescer` implementation: `Quiesce`, `Quiet`, `QuietWrites`, `QuietAll` and `Quiescer` are removed. Restore a database file with the app stopped, as an offline command, so no file is replaced under a running server. A job runner's `QuietAll` step goes with it; `jobstore.OnOpen` still ends every record left queued or running when the store opens.
11. A handler must not return or write a code only the binder answers before a handler: `internal_not_run` or any `PreLookup` code (`bad_body`, `held_limit`, `rate_limited`, `account_mismatch`, a guard's codes and the like). On every row the binder does not key, a read's and a `Stream` row's included, such an answer now becomes `internal_error`, logged, as it already did on a write. Answer the row's own code instead, or let the binder's check answer it.
12. Give every bound method both ends: replace `MaxBytes() int { return n }` with `Bytes() (lo, hi int) { return 0, n }` (or the shortest length you accept as `lo`), and a query list's `MaxItems() int { return n }` with `Count() (lo, hi int) { return 1, n }` (or your own lower end; an optional list left out is never counted). `MaxBytes` and `MaxItems` are no longer read. `Derive` refuses a type keeping only them where a bound is required at registration, such as a query list or a path, query or header value; a JSON body string keeping only `MaxBytes` starts unbounded, so search your JSON types for both method names. `Derive` also refuses a `Bytes` or `Count` whose ends cross, start below zero or end below one, and one on a type it does not bound. `httpwire.Cursor` answers `Bytes` in place of `MaxBytes`. Regenerate the document and the generated client.
13. Give each enum type `Values() []string`, its members in the order the document lists them, and each tagged-union struct `Cases() (tag string, cases map[string]reflect.Type)`, naming its tag member and, for each tag value, the struct whose JSON members that case takes besides the tag. The Go type and its methods are now the only request check: `ParseSchema`, `Schema`, `CheckBody` and `CheckParam` are removed, and `New` no longer compares the document with the table, so a document drifting from the table is caught by CI's regenerate-and-diff, not at start. A type without `Values` or `Cases` takes any value of its kind, whatever the document says. `Derive` refuses a `Values` that is empty, repeats a value or lists one its type refuses, and a `Cases` whose tag is no string member, that lists no case, or whose case takes a member the union type does not decode as that type. Regenerate the document and the generated client.
14. Make your store's tag a string: `Tag` and `OpenToken` are removed, and `Call.IfMatch` is the text inside the request's `If-Match` quotes, the empty string on a row without `IfMatch`. Compare it with the store's current tag byte for byte and answer `stale_version` when they differ. Answer the same text in a read's `tag` field. A tag is visible ASCII other than `"`. Your store now owes what httpwire's tag did: a tag read before a restore or a restart never matches after it, so either its revisions increase strictly across both, or the tag carries an epoch the store draws at each open. bolttable's settingstore already puts `db.Epoch()` in its tag, so a bolttable consumer changes nothing. Regenerate the document and the generated client.
15. Declare a path, query or header integer as a signed integer type whose `Range` stays within -(2^53 - 1) to 2^53 - 1, or as a string type: `Derive` refuses a wider `Range` and a `uint64`, naming the row and field, because a JavaScript number holds no integer past 2^53 - 1 exactly. A JSON member is unaffected.
16. Rewrite your guard as two methods: `Admit(r *http.Request, row string, a Access, holds bool) Admission` and `Codes(a Access) []errcode.Code`. `Wrap`, `AccountHint`, `Scheme`, `Shape`, `Shapes`, `Admits` and `Person` leave `Guard`. Return `Admitted(ctx, principal, scheme)` to admit, with the principal built by `Anonymous()`, `SessionPrincipal(credential, hint, ext)` or `KeyPrincipal(credential, ext)`; return `Refuse(principal, err, challenge)` in place of writing a refusal through the catalog, passing the `WWW-Authenticate` value as `challenge`, and `Unknown()` while your account store cannot answer, in place of `accounts_unavailable`. Answer `Anonymous()` on every `Public` row and read no credential there. Run a held or streaming row under a context you cancel when its credential ends, passed as `Admitted`'s `ctx`, since the row runs under it. Move `Shape`, `Shapes` and `Admits` to `ShapeGuard`, with `Shape` taking the admitted `Principal`, where you run `httpwiretest.WithSameShape` or `AccessMatrix`, and `Person` to `PersonGuard` as `Person(ctx, action string) error` where any row lists an action. The binder asks `Person` for each action a `PersonOnly` row lists before its handler runs, so its step-up refusal (a full sign-in for `key_rotate`) runs nothing, and that row's union now holds the guard's recent-auth codes too.
17. Drop `WithCredential` and `WithKeyRate`'s key function: the binder reads the admitted principal's credential for sealed handles, the replay record and the key rate, so `WithKeyRate(l)` takes the limiter alone. `WithCursorOwner` takes the admitted `Principal`: `WithCursorOwner(func(p httpwire.Principal) string { ... })`. Replace `CredentialOf(ctx)` with `PrincipalOf(ctx).Credential()` and `CursorOwnerOf(ctx)` with `PrincipalOf(ctx).Owner()`.
18. Rewrite your `WithHold` from a wrapper into a function returning a value: `WithHold(func(r *http.Request) (release func(), refusal *httpwire.Error))`. Return a non-nil refusal to refuse, such as `held_limit` past your own cap, which you count per credential from `PrincipalOf(r.Context()).Credential()`; the binder writes it, and answers `internal_not_run` for a code outside the row's union, one the catalog does not flag `PreLookup`, or one of httpwire's own codes other than `held_limit`. Otherwise return a `release` func, which the binder calls once when the request ends, or nil. httpwire counts no held requests.
19. Bind no recoverer inside a producer and write a declared `Content-Length` exactly: a producer's answer is held until it returns nil, and one that returns short of its length, writes past it (`0` included), or whose write beneath failed is answered `internal_error` while nothing went out and aborted after. Set every header before the first `WriteHeader`, `Write` or `Flush`: later edits are not sent. Keep a `Redirect` row's and a `SetsCredential` row's answer, and any 3xx, under 1 MiB: they are held whole and answer `internal_error` past it. An empty write writes nothing, so an empty file with `Content-Length: 0` is a whole answer. `Catalog.WriteError` drops a `Content-Length` you set for the file, so a refusal before the first byte is a whole answer; reached through a writer of your own with no `Unwrap`, pass it the row's request, and it then aborts a started answer too. A 204 carries no `Content-Length`.
20. A producer must not write `invalid_body` or `invalid_path`, nor `bad_query` or `bad_header` unless its row lists the code among its `Codes` or its owners' codes, through `Catalog.WriteError`: each answers `internal_error`, as a `PreLookup` code does.
21. Read who is signed in only through `PrincipalOf(ctx)`, and read no cookie in a handler: every row's handler, a `Public` row's and the admitting scheme's included, now gets the request with no `Cookie`, no `Authorization`, no `Proxy-Authorization` and no table scheme's header, where a row that was not `Public` kept the admitting credential and a `Public` row behind a guard kept every one. Apps on one host share cookies across ports (RFC 6265 section 8.5), so another app's session cookie would otherwise reach your handler. A form or a replayable body a middleware parsed before the API is gone too, so parse a form inside the producer. The peer certificates are no longer removed. `Derive` refuses a header scheme whose `Param` is a header httpwire owns, the table's `ClientHeader` or a row's `Headers` field.
22. Call `SetAccountHint` only from a `SetsCredential` row's producer, on the context it was handed, before it returns. A call from a guard, a hold, a goroutine the producer left running or any other row changes nothing and logs at ERROR. A success that reports no hint now leaves with the admitted principal's hint, where it answered `internal_error`, so a sign-in failure written as a 2xx or 3xx must report `""` or the admitted hint itself, and a report beside a status of 400 or above changes no hint.
23. Refuse to write a credential cookie unless `httpwire.SetsCredential(ctx)` reports true: it is true only on a `SetsCredential` row's producer context during its run. access's cookie writer reads it.
24. A `createFakeServer` `answer` on a `setsCredential` row may leave out `accountHint`: the answer keeps the fake's session, as the binder keeps the admitted hint, where the fake threw.
25. Send a JSON answer's `Location` and `ETag` through `Status[T]`'s new fields: a row that declares `Successes` binds `Status[T]` already, and a row with only its `Status` may bind `Status[T]` of its `Response` in place of the plain type. A `Location` that is not a path on this origin, or an `ETag` that is not an entity-tag, answers `internal_error`. A type embedding `Status[T]` as a plain body now also encodes `Location` and `ETag` members.
26. Answer a write that starts work and returns before it ends, such as an export with no executor, as a bodiless 202: `Status: http.StatusAccepted` with no `Response`, or a `Success{Status: http.StatusAccepted}` with none. `Derive` refused a JSON 202 with no `Response`; a 204 says the work is done (RFC 9110 section 15.3.3). Regenerate the document and the generated client with the wiregen release that pins this tag.
27. Convert `Catalog.Responder()` where you hand it to httpserver: it now answers `httpwire.ErrorResponder`, of the same shape, so write `httpserver.ErrorResponder(catalog.Responder())`. `WithKeyRate` now takes any `httpwire.KeyLimiter`, a value with `Take(key string) (time.Duration, bool)`; an `*httpserver.KeyedRateLimiter` still is one, and `New` refuses a nil one, typed or not.
28. Check a type's own rules in its `UnmarshalJSON` and drop its `Values`, `Range`, `Bytes` or `Count`: `Derive` now refuses a request type that decodes its own JSON and declares one, since the binder hands such a type to its decoder and checks nothing more. A header enum's `Values` now reach `HeaderFields`' schema as `enum`.
29. Pass `createFakeServer`'s `publicRows` naming every `Public` row of your table (each row whose generated `security` is empty): the fake then checks no `Account-Expect` there and names no `Account-Hint`, as the binder serves them, where a fake with none answers a signed-in client's stale `Account-Expect` on such a row with 409. The fake's `refuse` now writes httpwire's fixed waits for `store_unavailable`, `accounts_unavailable`, `sealing_key_unavailable` (5 seconds) and `idempotency_store_full` (one minute), over a `retryAfterMs` you pass.
30. Move to `github.com/cplieger/go/httpserver/v3` v3.0.0-dev.2 and `github.com/cplieger/go/errcode` v1.0.0-dev.2 with this tag, since httpwire now requires both. Write `errcode.Code` where you wrote `httpserver.ErrorCode` in a slot httpwire reads, such as `Error.Code`, `Endpoint.Codes`, a `Guard`'s `Codes` and the keys of each set you pass to `NewCatalog`, and `errcode.Spec` where you read the `httpserver.CodeSpec` that `Catalog.Lookup` answered.

### Wire

1. A declared header value holding a byte outside visible ASCII and spaces (`%x20-7E`: a tab, a control byte, any UTF-8 beyond ASCII, invalid UTF-8) answers `bad_header` with field code `pattern`. Invalid UTF-8 in a header answered field code `malformed` before. Each text header parameter in the document carries `"pattern": PatternHeader`; regenerate the document and the generated client.
2. `store_unavailable`, `accounts_unavailable` and `sealing_key_unavailable` always carry `Retry-After: 5` and `retry_after_ms` 5000, and `idempotency_store_full` 60 and 60000, whoever writes them; a guard's or handler's own delay on them is replaced. `store_unavailable` publishes `pre_lookup` false (it stays `no_effect` true), so a client still resends it under the same key. Regenerate the document and the generated client.
3. `outcome_unknown`'s remediation is "The request may have run. Read its result before you send it again." in place of the advice to resend with the same `Idempotency-Key`. A client that shows the remediation shows the new words; one that pins the text in a test updates it.
4. A row with no store owner no longer publishes `store_unavailable`, and a row whose guard's `Codes` omit `accounts_unavailable` no longer publishes that; a generated client's union for such a row loses them. Regenerate the document and the generated client.
5. No row publishes `maintenance` any more, and the code is gone from the catalog and from `WIRE_CODES`; a generated client's unions lose it. Regenerate the document and the generated client.
6. A `Stream` row no longer publishes `held_limit`; only a `Held` row does. `held_limit`'s remediation is "Wait for an open request to end, then retry.". Regenerate the document and the generated client.
7. A string value shorter than its type's `Bytes` lower end answers its part's refusal code with field code `range` and a `range` of `of: "bytes"` naming both ends; a too-long one names both ends too, where its `min` was 0. A query list with fewer values than its `Count` lower end answers `bad_query` with one `range` entry for the list, `of: "items"`; its document parameter now states `minItems`. A string's schema states `x-min-bytes` when its lower end is above zero. Regenerate the document and the generated client.
8. A `,string` integer member whose text is not one decimal spelling, and an integer map key that is not one, answer field code `malformed`, where they answered `pattern`. A body value or member the document allows but the row's Go type refuses now answers `invalid_body`, and one the document refused but the Go type takes reaches the handler; every other refusal keeps its code.
9. `Wire-Version` is the first 16 hex characters of the SHA-256 of the committed document's bytes, with no normal form: a release that changes only a description, the `info` object, a remediation or the layout now changes it, and an open client reloads once on `wire_mismatch`. A Go caller sending a `Wire-Version` it computed from a document rebuilds against the new one.
10. `If-Match` on an `IfMatch` row takes any one strong entity-tag of visible ASCII, where it took only `"<16 lowercase hex>.<decimal>"`: `"*"`, a weak tag, a list, two lines or a byte outside visible ASCII still answer `if_match_invalid`, and a tag the store did not answer is the handler's `stale_version`. `ifMatchHeader` quotes any such tag, where it answered `undefined` for one outside the old grammar.
11. A `Public` row reads no account: it answers a signed-in client's `Account-Expect` without comparing it and carries no `Account-Hint`, except a `SetsCredential` success, which carries the hint its handler sets (`""` for a sign-out), and no `Public` row publishes `account_mismatch`. A client keeps the hint it last read when an answer carries none. Regenerate the document and the generated client.
12. A `Keyed` row that is not `Held` no longer publishes `held_limit`: a resend under a key in flight waits outside any hold. Regenerate the document and the generated client.
13. Every `Raw` row publishes `http11_required` (426, `NoEffect` and `PreLookup`), and `WIRE_CODES` lists it: an HTTP/1.0 request to a `Raw` row answers it with `Upgrade: HTTP/1.1` and `Connection: Upgrade, close` before the producer runs. Regenerate the document and the generated client with the wiregen release that pins this tag.
14. A `Redirect` row's answer, a `SetsCredential` row's and any 3xx leave whole with their `Content-Length`, never flushed before the producer returns.
15. A `SetsCredential` success whose producer reported no hint answers as written with the admitted principal's `Account-Hint`, where it answered `internal_error`; one at 400 or above carries the admitted hint whatever the producer reported.
16. A JSON success carries `Location` and `ETag` when its handler sets them. The wiregen release that pins this tag declares both as optional headers on each of a JSON row's successes; regenerate the document and the generated client with it.
17. A JSON row may answer a declared 202 with no body and no `Content-Type`, which its document states as a 202 with no content.
18. `internal_error`'s remediation is "The request may have run: check its result before sending it again; if it fails again, report its request id.", in place of httpserver's "Retry the request" words, since inside an API it can follow a handler that acted. Show it as written.
19. A JSON body's `null` where Go keeps a zero value (an object, a number, a string or a boolean, at the root, as a member, an item or a map value) answers `invalid_body` with `required`, and a value of another JSON kind than its type reads, such as a string where a union case's member takes an object, answers `malformed`. A map key of an integer type with a `Range` outside it answers `range`, and of a string type with `Values` outside them `enum`. A `,string` string member takes the JSON string `encoding/json` writes for it, and a `,string` pointer member takes `null`.

### Stored state

None.

## Upgrading to v1.0.0-dev.20

This dev tag removes the client pieces the TypeScript package carried for one consumer each, gives the transport fixture one hand-written source and one account rule, and answers a list read under a sealer that holds no key with a retryable code:

- `formErrors`, `checkListAnswer`, `pages`, `newIdempotencyKey`, `idempotencyKeyHeader` and the open check types (`Checked`, `SourceCheck` and their answers) are removed from both halves where they existed.
- The TypeScript `decodeEnvelope` reads the body's bytes.
- The transport fixture has no credential realm: a call names the account it expects, and the server's answer decides.

Make the source edits first, then regenerate the document and the generated client with the wiregen release that pins this tag.

### Source

1. `New` takes a `WithSealer` sealer that holds no key, a nil one included, where it refused one. An app whose key file is not yet created can pass its `Sealer` and start serving.
2. Pass `decodeEnvelope` the refusal's bytes (`await res.arrayBuffer()`, or a view over them) in place of a parsed value. It now also refuses a body naming one member twice in any object, a body starting with a byte order mark, and an integer member whose token rounds (`retry_after_ms`, `upstream.status`, a range's `min` and `max`), as the Go `DecodeEnvelope` does. Regenerate a generated client.
3. Replace `formErrors` and its types `FormErrors`, `FormFieldError` and `FormWideError` with your form's own reading of the envelope's `fields`: each entry names its `path`, `code`, `message` and, on code `range`, the bound it broke.
4. Replace `checkListAnswer`, `pages` and `ListAnswer` by calling the row's read again with each `next_cursor` the server answers; the server already refuses a page that breaks the page rules before it writes it.
5. Mint a Keyed write's key in your own client, in place of `newIdempotencyKey`, as 22 to 255 base64url characters, and send it quoted as an RFC 9651 String, in place of `idempotencyKeyHeader`. The corpus `web/testdata/idempotency-keys.json` is removed.
6. Declare the open check's answer type in your own table and check it in your own code. Go's `Checked`, `SourceCheck`, `CheckAnswer` (`CheckSame`, `CheckUpdated`, `CheckGone`, `CheckError`) and `NotStored` (`NotStoredSuperseded`, `NotStoredUnwritable`) are removed, and so are TypeScript's `checkChecked`, `Checked`, `SourceCheck`, `CheckAnswer`, `NotStored`, `CHECK_ANSWERS` and `NOT_STORED`.
7. Give each `createFakeServer` `errorCodes` entry its `noEffect` and `preLookup` flags, both required, as the document's `x-error-codes` publishes them. Regenerate a generated code table. `refuse` also takes `upstream` and `detail`, and writes a wait as `Retry-After` in whole seconds rounded up.
8. Run your transport against the new `TRANSPORT_FIXTURE`. `TransportNone`, `TransportCredential`, `TransportSession`, the `superseded` result and the `onAccountChanged` hook are removed. A case's `opts.account` is `{ expect }`, sent as `Account-Expect`, and its `hint` is the `Account-Hint` the answer names; a write expecting an account the server does not hold reads an `http` result with code `account_mismatch`. Every request is sent with `credentials: "same-origin"`. `TransportSpec.declared` is removed. A parameterized case is named `<case> (<entry>)`, so the Wire-Version matrix and the protected-header cases have new names.
9. Read a write's `wire_mismatch` under a new version as refused. `TRANSPORT_FIXTURE`'s case "a write's wire_mismatch under another version is http with noEffect and preLookup" wants `http` with status 409, code `wire_mismatch`, `noEffect` and `preLookup` true and `onWireChanged` called once, where it wanted `unexpected`. The binder answers that code before any handler under every version, so the write ran nothing and a deploy no longer leaves every pending write "may have run". Any other answer to a write under another version stays `unexpected`: new cases pin another code (`bad_body`, and a JSON 409 naming a code outside the row's union), a 409 that is no envelope and a malformed JSON 409. Read the 409's body once: a cut read is `truncated` and an aborted one `cancelled`, as for any other body.
10. Read an error body to at most `MAX_ENVELOPE_BYTES` (TypeScript) or `MaxEnvelopeBytes` (Go) bytes, 65,536 on both sides, and treat a longer one as a read that failed (`truncated`). `decodeEnvelope` and `DecodeEnvelope` refuse a longer body before parsing it, and `decodeEnvelope` parses without the runtime's `JSON.parse` reviver, nested at most 10,000 deep as Go reads, judging an integer member by its token's digits on every runtime. This budget is apart from any download limit.
11. Give `createFakeServer` only the hints the binder writes: `account`, `accountHint` and the `account` setter take `""` or 128 bits of unpadded base64url, and an `answer` on a `setsCredential` row must name its `accountHint`. A HEAD answer carries no body, a refusal's included. `refuse` writes `internal_error` with its fixed message and no other member, cleans `upstream.message` to one line of at most 512 bytes as the Go writer does, and copies what it is given when it is called.

### Logs

1. The binder's log lines name an error by its Go type in an `error_type` attribute and no longer carry its text in `error`. A panic is logged by its Go type in `panic_type`, never its value, and its stack lists frames without argument words. A failed row's line names the code answered (`code`), or `aborted` when its answer had started.
2. A value a handler passed that breaks a wire rule is logged by its size or position, never as written: an unknown code or a code outside the row's union as `code_bytes` unless the catalog holds it, a bad reason as `reason_bytes`, a bad upstream service as `service_bytes`, a bad field range by its index in `field`, and a detail that breaks its bounds by a fixed `problem` naming the bound and the error's Go type.
3. Keep your own logs to the same rule: log an identifier, a count, a position or a type you trust, never an error's text, a panic's value or a value from another system, which can carry a credential.

### Wire

1. Regenerate the committed document with the wiregen release that pins this tag: every `List` row's union gains `sealing_key_unavailable`, `Public` ones included.
2. Handle `sealing_key_unavailable` (503, `NoEffect` and `PreLookup`, with `Retry-After`) on list reads: every `List` row answers it before the handler runs while the server's sealing key is not loaded, so wait and retry. A list read under such a sealer answered `internal_error` or `internal_not_run` (500) before.
3. An envelope is at most 65,536 bytes: the binder cuts a refusal's `fields` to fit, and answers `internal_error` when it cannot.
4. A row whose handler wrote a refusal after its answer started is aborted, so no envelope is appended to a stream or a download.

### Stored state

None.

## Strict request reading and per-row security schemes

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
