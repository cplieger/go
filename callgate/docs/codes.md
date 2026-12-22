# Refusal codes

This page lists the codes a gate's refusals carry, for anyone serving an API whose handlers call an upstream. The [callwire](https://pkg.go.dev/github.com/cplieger/go/callgate/callwire) package answers them through httpwire.

## The codes

Every refusal is a `*callgate.RefusedError` with a `Code`, the `Service` it names and, where its cause ends, `Until`. The refused attempt sent nothing, so every code but `write_redirect` is `NoEffect`: a client may send that request again once the wait has passed. A `write_redirect` follows a write that may have run, so it is not `NoEffect`. An earlier attempt of the same call may have been sent, so before repeating an action read `Act`'s `Result.Outcome`, and `Settle` an unknown one.

Each code has its own sentinel, which a refusal unwraps to beside its cause: `errors.Is(err, callgate.ErrHeld)` holds for an `upstream_held` refusal, and `gate_removed` matches the `ErrRemoved` or `ErrClosed` it wraps. A refusal matches its own code alone: where its cause, the client's error inside an `upstream_reserve` or the store's inside a `store_unavailable`, holds another callgate refusal or sentinel, `errors.Is` does not reach that one. The cause's text and every branch of it that holds none stay reachable, and the errors on the way down to that refusal or sentinel go with it.

| Code | Status | When |
| --- | --- | --- |
| `upstream_held` | 503 | The upstream asked for a pause: a hold of the service, of the attempt's pool or of the gate's group |
| `upstream_cooling` | 503 | A `Background` call while the service cools down after transient failures |
| `upstream_credential_wait` | 503 | The credential was refused and waits before the next try, or its disable records cannot be read |
| `upstream_credential_disabled` | 503 | The credential is disabled until a passing connection test or a new credential |
| `upstream_reserve` | 429 | The app's own client held the call at its budget reserve |
| `upstream_paced` | 429 | A `Background` call or attempt at the response-time cap |
| `write_cap_reached` | 429 | A write the write cap has no room for |
| `cooldown_active` | 429 | An action on an item inside its cooldown |
| `destination_refused` | 502 | An attempt inside no `Config.Destinations` entry, by scheme, host, port or path, a first send or a redirect, which `Wrap` does not send, since it would carry the request's headers, a key among them, there |
| `write_redirect` | 502 | The upstream redirected a write, or an attempt `Config.WriteOf` does not know, with a method change, a 301, 302 or 303 net/http would follow as a `GET`, which `Wrap` does not follow; the write may have run |

Each code but `upstream_credential_disabled` carries `retry_after_ms` and a `Retry-After` header when its `Until` is known. A 429 code whose refusal has no `Until` ahead carries one second, its default. 503 with `Retry-After` is the status for a service the server cannot reach for now (RFC 9110 section 15.6.4), and 429 is for the app's own rate (RFC 6585 section 4).

Four more codes are not among the callwire Adapter's `Specs`:

- `store_unavailable` answers a write-cap store that failed. It is the server's own code, already in every app's catalog, so callgate names it and never declares it again.
- `write_unclassified` is an attempt inside `Act` whose method is not safe and whose write fact `Config.WriteOf` does not know, or an `Attempt` `Admit` is given there with `Known` false. It wraps `ErrWriteUnclassified`, is a fault in the app's code and never reaches the wire.
- `binding_released` and `gate_removed` are a call or attempt on a binding after `Release`, or on a gate after `Remove` or `Close`. They wrap `ErrReleased`, `ErrRemoved` or `ErrClosed`, are faults in the app's code and never reach the wire.

## Answering a refusal

The callwire package answers a refusal through httpwire. List its `Adapter` on each table whose rows call an upstream, which declares the ten codes above in the table's catalog, and add its `Owner` to the `Owners` of each such row, which then lists no refusal code and no `outcome_unknown` in its `Codes`:

```go
table.Adapters = append(table.Adapters, httpwire.AdapterUse{Adapter: callwire.Adapter()})
table.Endpoints = append(table.Endpoints, httpwire.Endpoint{
    Name: "items.merge", Method: http.MethodPost, Path: "/items/merge",
    Owners: []*httpwire.Owner{callwire.Owner()}, // Summary, Access and the rest as usual
})
```

The row's area, `items`, needs an `httpwire.Area` in `table.Areas` unless the table or one of its adapters already describes it.

A read returns `Binding.Call`'s error as it is. A write returns its settled result's error:

```go
res := b.Act(ctx, callgate.Person, merge)
return callgate.Settle(ctx, res, readBack).Error()
```

`Result.Error` wraps the error of a write that may have run, `OutcomeUnknown`, with `ErrOutcomeUnknown`, which the Owner answers first as httpwire's `outcome_unknown` (502, not `NoEffect`), even when the error is a refusal of the read that followed the write, so a client reads the result before it sends the write again. A `write_redirect`, a refusal or its sentinel alone, keeps its own code, even when `Settle` joined a refused re-read to it: `Result.Error` returns that refusal alone, with `ErrWriteRedirect` as its cause and none of the error that held it. Any other refusal answers its code with a `Retry-After` and `retry_after_ms` counting down to its `Until`, or a 429 code's default when none is ahead, at most the maximum `Duration` (about 292 years), which httpwire's writer rounds up, and an `upstream` naming its `Service`. It carries no message, since a wrapped client or store error may name paths. `store_unavailable` answers the app's catalog code. `binding_released`, `gate_removed`, `write_unclassified` and `ErrActionClass` have no entry: httpwire logs the error at ERROR and answers `internal_error`, even where the app's catalog owns one of those names. callgate's own package imports neither httpwire nor httpserver, so a program that calls an upstream and serves no API never links them.

## State codes

`State().Code` names why a service is not ok, for a condition on its row, and an app uses them as its condition codes. A row of `State().Pools` carries `held`, `slowed` or `paced` for its own pool, or no code when nothing holds it:

- `held` is a pool or the group held.
- `slowed` is the whole service held.
- `unreachable` is cooling after transient failures.
- `credential_wait` and `credential_disabled` are the refused credential's wait and disable.
- `paced` is `Background` calls stopped at the response-time cap, or on a pool's row its `PoolCap`.
