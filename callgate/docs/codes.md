# Refusal codes on the wire

This page lists the codes a gate's refusals carry and how the `callwire` package answers them through httpwire, for anyone serving an API whose handlers call an upstream.

## The codes

Every refusal is a `*callgate.RefusedError` with a `Code`, the `Service` it names and, where its cause ends, `Until`. Nothing was sent, so every code is `NoEffect`: a client may send the same request again once the wait has passed.

| Code | Status | When |
| --- | --- | --- |
| `upstream_held` | 503 | The upstream asked for a pause: a hold of the service, of the attempt's pool or of the gate's group |
| `upstream_cooling` | 503 | A `Background` call while the service cools down after transient failures |
| `upstream_credential_wait` | 503 | The credential was refused and waits before the next try, or its disable records cannot be read |
| `upstream_credential_disabled` | 503 | The credential is disabled until a passing connection test or a new credential |
| `upstream_reserve` | 429 | The app's own client held the call at its budget reserve |
| `upstream_paced` | 429 | A `Background` call or attempt at the response-time cap |
| `write_cap_reached` | 429 | A reservation the write cap has no room for |
| `cooldown_active` | 429 | An action on an item inside its cooldown |

Each code but `upstream_credential_disabled` carries `retry_after_ms` and a `Retry-After` header when its `Until` is known. 503 with `Retry-After` is the status for a service the server cannot reach for now (RFC 9110 section 15.6.4), and 429 is for the app's own rate (RFC 6585 section 4).

Three more codes never come from `callwire.CodeSpecs`:

- `store_unavailable` answers a write-cap store that failed. It is the server's own code, already in every app's catalog, so callgate names it and never declares it again.
- `write_unreserved` is a write sent under no live reservation. It is a fault in the app's code and never reaches the wire.
- `write_unclassified` is an attempt inside `Act` whose method is not safe and whose write fact `Config.WriteOf` does not know. It wraps `ErrWriteUnclassified`, is a fault in the app's code and never reaches the wire.

## Answering a refusal

- `callwire.Refusal(re, now)` builds the refusal's `*httpwire.Error`. Its `RetryAfter` is `Until` minus `now`, rounded up to the whole millisecond so a client never retries early, and never below zero. Its `Upstream` names the `Service`, and is nil when the service is empty. `now` is the caller's clock, so `Refusal` reads no time itself.
- `callwire.CodeSpecs()` returns the eight codes above with their statuses and default remediations, for `Catalog.AddOwned`. The map is the caller's own copy, and the app may replace each remediation's words with its own.

The root package imports neither httpwire nor httpserver, so a program that calls an upstream and serves no API links neither. Only `callwire` does.

## State codes

`State().Code` names why a service is not ok, for a condition on its row, and an app uses them as its condition codes:

- `held` is a pool or the group held.
- `slowed` is the whole service held.
- `unreachable` is cooling after transient failures.
- `credential_wait` and `credential_disabled` are the refused credential's wait and disable.
- `paced` is `Background` calls stopped at the response-time cap.
