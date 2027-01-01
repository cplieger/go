# Log lines

This page lists every line httpwire writes, for whoever reads an app's log or builds an alert on it. The lines go to the logger you pass with `WithLogger`, and to `slog.Default()` without one.

The message of a line is a name that never changes with the case. The field `detail` says what happened and, where one advice fits every case, what you can do. It is left out where the name says it by itself. No line holds the text of an error or a value that came with a request, but for the request id in `client_request_id`.

These fields mean the same on each line that has them:

- `row` is the name of the row in your table. A line about something outside of a row has none.
- `code` is the code of the refusal the line is about, or `internal_error` where that took the place of the answer. Where the handler of a `Keyed` row had run, the caller gets `outcome_unknown` in place of `internal_error`. Where no handler had run yet, the caller can get `internal_not_run`. A code that is not known is never written, and `code_bytes` is its length.
- `aborted` is true where some of the answer had left, so it was cut off and the caller cannot take the part for the whole. A line can have neither `code` nor `aborted`, when another answer had taken the place of this one or the run of a `Keyed` row decides it.
- `error_type` and `panic_type` are the Go type of an error or of the value of a panic, and `stack` is the place of a panic.

A line at Error is a fault in the app, its guard or its store, and most name what to change. The three lines marked "Error or Debug" are at Debug when the caller had gone before the answer.

| Line | Level | When | Fields |
| --- | --- | --- | --- |
| `httpwire.gate.missing` | Error | A write or a WebSocket reached the API with no `HTTPSGate` or `HTTPGate` in front, once for each row | `row`, `code`, `detail` |
| `httpwire.gate.credential_uncovered` | Error | The gate in front does not cover each credential the table names, once for each row | `row`, `code`, `credential`, `detail` |
| `httpwire.guard.code_undeclared` | Error | The guard refused with a code that its `Codes` does not list for the row's `Access` | `row`, `code` or `code_bytes`, `detail` |
| `httpwire.guard.challenge_missing` | Error | The guard refused with a 401 and gave no challenge, or a blank one | `row`, `detail` |
| `httpwire.guard.principal_ineligible` | Error | The guard admitted a principal of a kind or by a scheme that the row does not take | `row`, `kind`, `scheme` or `scheme_bytes`, `detail` |
| `httpwire.guard.context_missing` | Error | The guard admitted a `Held`, `Stream` or `Socket` row, or the check of a `Socket` row, with no context | `row`, `detail` |
| `httpwire.cursor.owner_missing` | Error | `WithCursorOwner` named no owner for an admitted principal | `row`, `detail` |
| `httpwire.hold.code_undeclared` | Error | The function given to `WithHold` refused with a code that a hold may not answer on the row | `row`, `code` or `code_bytes`, `detail` |
| `httpwire.release.panicked` | Error | The function a guard gave to `OnEnd`, or the release of a hold, panicked | `panic_type`, `stack`, `detail` |
| `httpwire.auditor.panicked` | Error | The guard's `RefusalAuditor` panicked | `row`, `panic_type`, `stack`, `detail` |
| `httpwire.person.scope_missing` | Error | `RequirePerson` was called with a context that belongs to no row | `action_bytes`, `detail` |
| `httpwire.person.action_undeclared` | Error | `RequirePerson` was called with an action outside the row's `PersonActions` | `row`, `action_bytes`, `detail` |
| `httpwire.person.error_unmatched` | Error | The guard's `PersonGuard` answered an error that holds no `*Error`, or a nil one | `row`, `error_type`, `detail` |
| `httpwire.person.code_undeclared` | Error | The guard's `PersonGuard` refused with a code outside the row's codes | `row`, `code` or `code_bytes`, `detail` |
| `httpwire.person.code_reserved` | Error | The guard's `PersonGuard` refused with a code that only httpwire answers | `row`, `code`, `detail` |
| `httpwire.body.decode_failed` | Debug | A request's body does not match the row's type. The answer is `invalid_body`, or on the check of a save the list of what is wrong | `row`, `error_type` |
| `httpwire.sealer.key_missing` | Error | A `List` row was called while the sealer held no key | `row`, `detail` |
| `httpwire.cursor.unopened` | Error | A `List` row's handler answered a success and never opened the cursor it was sent | `row`, `detail` |
| `httpwire.handler.panicked` | Error | The code that serves a row panicked, such as a handler, a producer or a type that reads the request | `row`, `code` or `aborted`, `panic_type`, `stack`, `detail` |
| `httpwire.handler.panicked_over_cap` | Error | A handler panicked after it had read past the row's upload limit | `row`, `code`, `panic_type`, `stack`, `detail` |
| `httpwire.handler.error_nil` | Error or Debug | A handler returned a nil `*Error` in an `error` | `row`, `detail` |
| `httpwire.handler.code_undeclared` | Error or Debug | A handler refused with a code outside the row's codes | `row`, `code` or `code_bytes`, `detail` |
| `httpwire.handler.error_unmatched` | Error or Debug | A handler returned an error that no `Owner` maps to a code of the row | `row`, `code`, `error_type`, `table_code` if an `Owner` of the table matched, `detail` |
| `httpwire.handler.code_reserved` | Error | A handler refused with a code that is answered only before a handler runs, and that the row's `Codes` and `Owners` do not name | `code`, `detail` |
| `httpwire.handler.switch_dropped` | Error | A handler tried to write the status 101 to the answer | `detail` |
| `httpwire.owner.answer_nil` | Error | The `Answer` of an `Owner` returned nil | `row`, `owner`, `code`, `detail` |
| `httpwire.owner.code_changed` | Error | The `Answer` of an `Owner` returned another code than its entry has | `row`, `owner`, `code`, `returned` or `returned_bytes`, `detail` |
| `httpwire.owner.server_fault` | Warn | An `Owner` mapped an error of a handler or of an offer's rule to a code with a status of 500 or more | `row`, `code`, `detail` |
| `httpwire.answer.status_undeclared` | Error | A JSON handler answered a status that the row does not declare | `row`, `status`, `detail` |
| `httpwire.answer.location_missing` | Error | A `create` row answered without a `Location` | `row`, `detail` |
| `httpwire.answer.header_invalid` | Error | A handler answered a `Location` or an `ETag` that breaks its rule | `row`, `problem`, `detail` |
| `httpwire.answer.offers_unfilled` | Error | An answer has offers that `OffersOf` never filled | `row`, `type`, `detail` |
| `httpwire.answer.encode_failed` | Error | A handler's answer cannot be written as JSON | `row`, `code`, `error_type`, `detail` |
| `httpwire.answer.condition_broken` | Error | A producer chose a 304 it may not answer, or on a `Conditional` row a 200 with no `ETag` | `row`, `status`, `problem`, `detail` |
| `httpwire.condition.code_unlisted` | Error | `status.get` answered a condition with a code that the app's type for codes does not list, once for each code. It was sent as it is | `row`, `condition`, `detail` |
| `httpwire.page.inconsistent` | Error | A `List` row answered a page whose parts do not fit together | `row`, `problem`, `detail` |
| `httpwire.producer.retry_after_missing` | Error | A producer wrote the status 429 without a `Retry-After`, and it was sent as it is | `row`, `detail` |
| `httpwire.producer.status_undeclared` | Error | A producer chose a success status that the row does not declare | `row`, `status`, `detail` |
| `httpwire.producer.failed` | Error | A `Stream` row's producer returned an error, or that of another row did after it had begun its answer. `code` or `aborted` says what became of the answer | `row`, `code` or `aborted`, `error_type`, `detail` |
| `httpwire.producer.upload_over_cap` | Error | A producer read past the row's upload limit after its answer had begun | `row`, `aborted`, `detail` |
| `httpwire.producer.answer_incomplete` | Error | A producer wrote less than its `Content-Length`, or tried to write more than that or more than httpwire holds back | `row`, `code` or `aborted`, `detail` |
| `httpwire.socket.panicked` | Error | A `Socket` row's function panicked after it had taken the connection or tried to write an answer | `row`, `panic_type`, `stack`, `detail` |
| `httpwire.socket.not_taken` | Error | A `Socket` row's function returned and had neither taken the connection nor tried to write an answer | `row`, `code`, `detail` |
| `httpwire.lists.guard_failed` | Error | The guard's `MayRead` failed, or the guard is no `ListGuard` | `error_type`, `detail` |
| `httpwire.hint.invalid` | Error | `SetAccountHint` got a hint of a wrong form | `detail` |
| `httpwire.hint.misplaced` | Error | `SetAccountHint` was called outside a `SetsCredential` row's producer | `detail` |
| `httpwire.adapter.topic_ungranted` | Error | An adapter's `SessionTopics` named a topic that its `Topics` do not grant | `adapter`, `family` if the adapter declares it, `detail` |
| `httpwire.refusal.nil` | Error | A nil `*Error` was given as a refusal | `detail` |
| `httpwire.refusal.code_unknown` | Error | A refusal has a code that the catalog does not hold | `code_bytes`, `detail` |
| `httpwire.refusal.detail_invalid` | Error | A refusal's `Detail` cannot be written, is of another type than its code declares, or breaks a limit | `code`, `problem`, `detail` |
| `httpwire.refusal.field_invalid` | Error | A field of a refusal breaks the rules of `errcode.Field` | `code`, `field`, `row`, `problem`, `detail` |
| `httpwire.refusal.field_path_too_long` | Error | The path of a refusal's field is over 4096 bytes | `code`, `field`, `row`, `problem`, `detail` |
| `httpwire.refusal.field_code_undeclared` | Error | A field of a refusal has a code that is no field code of errcode and no code of the row | `code`, `field`, `row`, `field_code` or `field_code_bytes`, `detail` |
| `httpwire.refusal.reason_dropped` | Error | A refusal's `Reason` is of a wrong form or over 64 bytes, and was left out | `code`, `reason_bytes`, `detail` |
| `httpwire.refusal.upstream_dropped` | Error | The service in a refusal's `Upstream` is of a wrong form or over 4096 bytes, and was left out | `code`, `service_bytes`, `detail` |
| `httpwire.refusal.wait_negative` | Error | A refusal's `RetryAfter` is negative | `code`, `detail` |
| `httpwire.refusal.unauthorized_late` | Error | A 401 was answered after the caller had been admitted | `code`, `detail` |
| `httpwire.refusal.code_unflagged` | Error | A refusal before the handler has a code that the catalog does not flag `PreLookup` | `code`, `detail` |
| `httpwire.refusal.late` | Error | A handler tried to write a refusal into an answer that had begun, that has another status or that holds a second refusal | `row`, `code` or `aborted`, `detail` |
| `httpwire.envelope.fields_cut` | Error | A refusal is over `MaxEnvelopeBytes`, and fields were left out | `code`, `fields`, `kept`, `detail` |
| `httpwire.envelope.too_large` | Error | A refusal is over `MaxEnvelopeBytes` also without its fields | `code`, `fields`, `detail` |
| `httpwire.idempotency.request_id_minted` | Info | A `Keyed` request arrived and got a request id of its own, also when its answer is a replay. The line joins it to the id the request had until then | `row`, `request_id`, `client_request_id`, `detail` |
| `httpwire.idempotency.load_failed` | Error | The store's `Load` failed or took over 10 seconds | `row`, `error_type`, `detail` |
| `httpwire.idempotency.load_panicked` | Error | The store's `Load` panicked | `row`, `panic_type`, `stack`, `detail` |
| `httpwire.idempotency.confirm_failed` | Error | The store's `Confirm` failed or panicked | `row`, `error_type`, `detail` |
| `httpwire.idempotency.answer_too_large` | Error | A `Keyed` row's handler tried to keep an answer larger than `MaxAnswer`, and the store has no record | `row`, `detail` |
| `httpwire.idempotency.record_foreign` | Error | The record that `Confirm` found is of another credential or request | `row`, `detail` |
| `httpwire.idempotency.record_differs` | Error | The saved record differs from the handler's answer | `row`, `detail` |
| `httpwire.idempotency.success_unrecorded` | Error | A `Keyed` row's handler answered a success, and the store has no record of it | `row`, `detail` |
| `httpwire.idempotency.refusal_unrecorded` | Error | A `Keyed` row's handler answered a refusal that is not `NoEffect`, and the store has no record of it | `row`, `detail` |
| `httpwire.offer.end_invalid` | Error | An offer's `OfferEnds` has only one of `At` and `Code`, or a code that cannot block an offer of the call | `row`, `detail` |
| `httpwire.offer.unset` | Error | No `OfferOf` made an offer | `row`, `detail` |
| `httpwire.offer.code_undeclared` | Error | An offer's rule refused with a code outside the row's codes | `row`, `code` or `code_bytes`, `detail` |
| `httpwire.offer.code_reserved` | Error | An offer's rule refused with a code that cannot block an offer | `row`, `code`, `detail` |
| `httpwire.offer.refusal_invalid` | Error | An offer's rule gave a refusal that cannot be written. Another line of the same request says why | `row`, `code`, `detail` |
| `httpwire.rule.value_unwritable` | Error | A value a rule is to judge cannot be written as JSON | `error_type`, `row`, `detail` |
| `httpwire.rule.code_undeclared` | Error | A rule refuses with a code that is no field code and that the row's `Codes` and `Owners` do not name | `code_bytes`, `row`, `detail` |
| `httpwire.rule.field_unknown` | Error | A rule names a field that the body does not have | `code` or `code_bytes`, `below`, `row`, `detail` |
| `httpwire.rule.limit_invalid` | Error | A rule gave `RefuseRange` a limit that is not valid | `field`, `row`, `detail` |
| `httpwire.rule.closed_unwritable` | Error | A rule gave `Close` a value that cannot be written as JSON | `field`, `error_type`, `row`, `detail` |
| `httpwire.rule.closed_unnameable` | Error | A rule used `Close` in a place that no answer can name | `field`, `row`, `detail` |
| `httpwire.rule.closed_impossible` | Error | A rule gave `Close` a value that the field cannot have | `field`, `row`, `detail` |
| `httpwire.rule.warning_undeclared` | Error | A rule warns with a code outside the row's `Warns` | `code_bytes`, `row`, `detail` |
