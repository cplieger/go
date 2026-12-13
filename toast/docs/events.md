# Log events

This page lists every log line toast writes, for an operator who reads the logs or writes a query or an alert rule over them. The event names, levels and fields are part of toast's API, so a change to one is a breaking change.

## How the lines are shaped

Each line's message is the event name, `toast.<object>.<event>`. Its fields are `code` for a machine reason and `<thing>_id` for the row it is about. toast writes through the `*slog.Logger` in `Config.Logger`, or `slog.Default()` when that is nil. webpush's outbound transport logs a refused dial or a proxy failure to `slog.Default()` whatever `Config.Logger` is, for example `ssrf proxy failed reason=auth_required`.

A standing state, such as a store outage or a push host that refuses, is logged once when it starts and once when it ends. The end line carries `duration_seconds`. A line marked "once" is written the first time in the process for its key, so a restart can write it again.

No line holds a toast's facts, a push endpoint or part of one, a push service's response text or an installation proof.

## Every event

| Event | Level | Fields | When |
| --- | --- | --- | --- |
| `toast.kind.dropped` | error | `kind`, `code` | A raise was dropped, or a fold, digest or cap toast that toast writes itself, once per kind and code. [Codes](#drop-codes) |
| `toast.call.refused` | error | `call`, `code` | A call could not do all it was asked, once per call and code. [Codes](#refused-calls) |
| `toast.filter.malformed` | error | `filter`, `code` | `Config.FilterValues` answered a value whose id is off the id pattern, once per filter. The code is `malformed` |
| `toast.key.unavailable` | error | `code` | The VAPID key pair could not be opened, made or used, at the first failure. The codes are `store`, `seal` and `sender`. `sender` is the guard for a `webpush.New` refusal the check in `New` did not already answer, which the pinned webpush never produces |
| `toast.key.ready` | info | `key_id` | The key pair opened after a failure |
| `toast.key.replaced` | warn | `key_id`, `subscriptions` | The stored key pair no longer opened, so toast made a new one and deleted this many subscriptions |
| `toast.subscription.unopenable` | warn | `count` | At a key open, the store deleted subscriptions whose sealed fields no longer opened, as after the key file was replaced |
| `toast.subscription.pruned` | info | `subscription_id`, `push_host`, `code` | A subscription was deleted. [Codes](#prune-codes) |
| `toast.host.refusing` | warn | `push_host`, `code` | A push host started refusing sends. The code is the status class, such as `4xx`, or `proxy` for a proxy that refused the connection |
| `toast.host.accepting` | info | `push_host`, `duration_seconds` | The same host accepted a send again |
| `toast.store.unavailable` | warn | `code` | The delivery loop's store read or write started failing. The code is `store` |
| `toast.store.available` | info | `duration_seconds` | It works again |
| `toast.calendar.failing` | warn | `code` | The calendar pass, which settles fold windows, the cap's hourly fold and digests once a minute, started failing. The code is `store` |
| `toast.calendar.working` | info | `duration_seconds` | A calendar pass succeeded again |
| `toast.store.missing` | error | `toast_id` | The store answered that a toast row the loop had just read does not exist, which is a bug in the store, once |
| `toast.payload.oversize` | error | `kind` | A push payload stayed over the push library's limit after every cut, or the push service answered `413`, once per kind. Nothing is sent |
| `toast.send.refused` | error | `code` | The push library refused a message toast built, which is a bug in toast, once per code. The codes are `ttl_invalid`, `topic_invalid` and `urgency_invalid` |
| `toast.row.undecodable` | error | `kind` | A stored toast row names a kind the table does not declare, once per kind. toast closes the row as expired |
| `toast.endpoint.conflict` | info | `account_id` | A subscribe named an endpoint another account holds, or sent new keys for an endpoint another installation holds, at most once an hour per account |
| `toast.grants.discontinued` | warn | `head`, `grants` | `Discontinue` ended every grant. `grants` is how many it ended |
| `toast.people.reset` | warn | `head` | `Reset` deleted the person data for a new accounts epoch |
| `toast.delivery.budget_spent` | warn | `kind`, `push_host` | An unlocked delivery failed for want of an answer within its budget of 3 attempts in 60 seconds |
| `toast.delivery.attempt` | debug | `toast_id`, `subscription_id`, then `push_host` with `status`, or `code` | One send attempt. [Fields](#send-attempts) |

## Drop codes

`toast.kind.dropped` and `toast_dropped_total` use the same codes.

| Code | The raise was dropped because |
| --- | --- |
| `unknown_kind` | the table has no such kind, or the call does not take it, such as a fold kind passed to `Raise` |
| `subject` | the subject is empty, over 128 bytes, or held by an open fold or digest toast |
| `fact_missing` | a fact the kind declares is missing or of the wrong type |
| `filter_value` | the filter fact is not a string or an integer on the id pattern |
| `route` | the route, given or rendered from the kind's template, is not root-relative |
| `receiver_rule` | the receivers do not match the kind's receiver rule |
| `bound` | the receiver holds as many toasts as the store allows |

## Refused calls

| `call` | `code` | The call |
| --- | --- | --- |
| `close`, `close_prefix` | `locked` | met an open `LockedBoth` toast, which stays open |
| `close_prefix` | `prefix` | had an empty prefix, or one over 128 bytes, and closed nothing |
| `drop_filter_value` | `filter` | named a filter the table does not declare, and wrote nothing |

## Prune codes

| Code | The subscription was deleted because |
| --- | --- |
| `gone` | the push service answered that it no longer exists |
| `host_removed` | the push library no longer allows its push host |
| `refused` | the push library refuses its stored endpoint or keys |
| `key_mismatch` | it was made under another key pair |
| `expired` | the expiration time its browser gave has passed |

## Send attempts

A `toast.delivery.attempt` line that reached the push service carries `push_host` and the answer's `status`. One the push library refused carries `push_host`, the error's reason as `code` and its cause as `cause`. Two lines carry no host:

- `code` `held` is an attempt `Config.Active` or `Config.Muted` could not answer. It retries within its budget.
- `code` `unrecorded` is an attempt whose result the store did not record. The delivery loop hands it off again after a backoff that starts at 1 s and doubles to 30 s, and holds every other hand-off until then.

`toast.delivery.budget_spent` also fires when a `Retry-After` or a held host would put an unlocked delivery's next attempt past its budget.

## Lines written inside a transaction

`toast.grants.discontinued` and `toast.people.reset` are written by the call, inside the app's transaction, so a transaction that rolls back after the call still leaves its line.
