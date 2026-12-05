# Writes and their outcome

This page describes how an app sends a write through the gate, decides whether a failed write may have run, settles it with a re-read and keeps a cooldown per item, for anyone wiring an action such as a grab, a merge or a rescan.

## Act sends a write once

`Binding.Act(ctx, class, fn)` runs `fn`, one write, as a call of that class, and answers a `Result` with its `Outcome`. Admission, the slots and learning are those of `Call`. The class is the caller's: `Person` for a person's press, `Background` for a write the app's own loop sends, which is spaced, stopped at the time cap and refused while the service cools down. `Held` is no action class: `Act` answers `OutcomeRefused` with `ErrActionClass` and runs nothing.

Admission and the waits before the send (a trial read, the spacing, a slot) follow the caller's context, so a write queued from a tab the person closed is never sent: `Act` answers `OutcomeRefused` with the context's error. Once the send starts, `fn` runs on the caller's context values without its cancellation, so a person who closes the tab then never turns a sent write into an unknown one. When the caller's context has a deadline, `fn` still ends at it, and a write cut there is `OutcomeUnknown`.

`fn` must send at most one write, because the gate cannot tell a retry of it from a second write. Reads may come before and after it.

`Act` sees only the attempts that pass this gate's `Wrap`, so every attempt `fn` sends must go through it: a write sent on another client is one `Act` never saw. callgate adds no `Idempotency-Key` header to a write, so the retrying transport of [httpclient](https://github.com/cplieger/go/tree/main/httpclient), which retries a `POST` or another unsafe method only when it carries that header or the client sets `RetryNonIdempotent`, sends the write once. An action's client never sets `RetryNonIdempotent`.

callgate adds no retry loop of its own: outbound retries belong to httpclient, and a second send of a write the upstream cannot recognise as a repeat is a duplicate nothing undoes. A retry of a write that `Wrap` counts toward the write cap is counted again, as [The write cap and the time cap](write-cap.md) describes.

### How Act decides what is a write

`Config.WriteOf` tells, for each attempt, whether it may change the upstream, because only the app knows its operations. It answers `(write, known)`, with `known` false when it cannot tell. The app fills it from its client's operation table, by method and path pattern, or from a value of its own that the call site puts on the request's context. Each attempt is asked on its own, retries included, so the requests a client sends on the write's context that are not the write are told apart from it: the token mints an SDK sends when its token has expired, a GitHub GraphQL query sent as a `POST`, or the detection reads an arr client sends before its command.

```go
WriteOf: func(r *http.Request) (write, known bool) {
    switch {
    case r.URL.Path == "/graphql":
        w, ok := r.Context().Value(gqlWrite{}).(bool)
        return w, ok // the call site knows a query from a mutation
    case strings.HasSuffix(r.URL.Path, "/access_tokens"):
        return false, true // a token mint
    case strings.HasPrefix(r.URL.Path, "/api/v3/command"):
        return true, true
    }
    return false, false
},
```

A GraphQL endpoint takes queries and mutations on one path, so its fact comes from the call site, never from the path.

An attempt with a safe method (`GET`, `HEAD`, `OPTIONS` or `TRACE`, RFC 9110 section 9.2.1) is a read whatever `WriteOf` would answer, and `WriteOf` is not asked. Inside `Act`, an attempt with any other method whose fact `WriteOf` does not know, or any such attempt when `WriteOf` is nil, is refused by `Wrap` before it is admitted or sent, with a `*RefusedError` of code `write_unclassified` wrapping `ErrWriteUnclassified`, and logged at ERROR. That refusal is a fault in the app's code, nothing reaches the upstream, and the outcome is `OutcomeRefused`. The method alone never makes an attempt the write. Outside `Act`, `Call` refuses no attempt for an unknown fact. A write `WriteOf` names that net/http follows after a 307 or 308 is refused `write_redirect` before it is sent, inside `Act` or not; the 307 or 308 it follows shows the write did not run. The write cap counts by the same fact unless `WriteCap.Mutates` is set, as [The write cap and the time cap](write-cap.md) describes.

Each attempt teaches from its own answer, never from a later refusal. When `Wrap` refuses an attempt, `fn`'s error is that refusal and the classifier never sees the attempt sent before it, so the call learns that attempt from what it met: no answer (a cut connection, a timeout) is a `Transient` answer, because it may have run; a 429 is a limit held for its own `Retry-After` on the attempt's own pool; a status httpclient retries is an unattributed `Transient` answer; any other status teaches nothing. The refusal itself teaches nothing.

When another attempt reaches `Wrap` after a write, refused or sent, the write's own answer decides it: a 2xx ran, a status httpclient retries other than 429 may have run, any other status did not, and no answer is decided by its cause as rule 6 below decides it. The last write, when nothing followed it, is decided by `fn`'s error through `OutcomeOf`, except that a 2xx it got still shows it ran and no answer still shows it may have. When `fn` fails, across the action's write attempts, such as a write and its retry, the least sure decides: one that may have run makes the outcome `OutcomeUnknown`, else one that ran makes it `OutcomeOK`, else it is `OutcomeRefused`, so an answered read-back never hides a write that may have run. Rule 3 below holds after a write too: an `Unsure` answer for `fn`'s own error is `OutcomeUnknown`. When `fn` fails and `Wrap` sent only reads, by `WriteOf`'s answer or by their safe method, nothing was written, and `Act` answers `OutcomeRefused`.

`OutcomeOK` means the write's own answer was a 2xx, not that the write was applied exactly once. The transport `Wrap` wraps must not carry an idempotency header on a write unless the upstream deduplicates on it.

## The outcome

`OutcomeOf(err, answer)` decides, in this order:

1. A nil error is `OutcomeOK`.
2. A `*RefusedError` from the gate anywhere in the error is `OutcomeRefused`, because admission refuses before anything is sent.
3. An `Unsure` answer is `OutcomeUnknown`. The app's classifier sets `Unsure` when its client says the call may have run whatever its status, such as a merge the upstream accepted with no verdict yet.
4. `Refused`, `Limited`, `Deferred`, or `OK` with an error, is `OutcomeRefused`: the upstream answered and refused, or the client held the call and sent nothing.
5. `Transient` with a status is `OutcomeRefused` when the answer is `Attributed` to the upstream itself, else `OutcomeUnknown`. A reverse proxy's 502 or 504 after it forwarded the request looks the same as the upstream's own, so only an attributed status shows the write did not run. When another attempt followed the write, a 503 the upstream itself sent reads `OutcomeUnknown` instead, on purpose: a retryable status means the request may have reached the handler.
6. `Transient` with no status is `OutcomeRefused` for `httpclient.CauseDNS`, `CauseRefused` and `CauseTLS`, each of which fails before a request byte is written, and `OutcomeUnknown` for every other cause. A dial timeout is therefore `OutcomeUnknown`, which may cost a cooldown for a write that was not sent and never offers a second send of one that may have been.

An answer of no `Kind` is `OutcomeUnknown`. `OutcomeOf` needs no `Binding`, so a write that crosses no gate, such as a container start over a host channel, builds its own `Answer`, for example `{Kind: Transient, Unsure: true}` when no reply came.

## The re-read decides

`Settle(ctx, result, reread)` runs `reread` only when the outcome is `OutcomeUnknown`:

- `done` true answers `OutcomeOK`.
- `done` false keeps `OutcomeUnknown`, because an accepted write can still land later.
- An error keeps `OutcomeUnknown`, with the re-read's error joined to the action's.

`Settle` never answers `OutcomeRefused`: only an answer can show a write did not run. An upstream re-read runs through the same binding at the action's class, and a local re-read, such as reading a file back, passes no gate. `Settle` needs no `Binding` either.

The app may map one of its own refusals to `OutcomeUnknown` before `Settle` when the refusal can be the action's own earlier effect. A resent file write that answers `stale_version` may have found the file changed by its own first attempt, so the re-read compares the file with what the write meant to leave.

An action with no re-read, such as a rescan an upstream runs on its own queue, passes a nil `reread`, and `Settle` keeps its result as it is, `OutcomeUnknown` included. The app answers an unknown outcome with httpwire's `outcome_unknown` code, which a keyed row's replay store keeps, so a resend with the same `Idempotency-Key` from the page never sends a second write.

## The cooldown per action and item

`NewCooldowns(map[string]time.Duration{"rescan": 2 * time.Minute, "search": 10 * time.Minute})` builds one map of deadlines under one lock. A key is an (action, item) pair, so a rescan never delays a search of the same item. An action the map does not name, or names with no duration above 0, has no cooldown.

- `Check(action, item)` answers nil, or a `*RefusedError` with `CodeCooldownActive` and `Until` the key's deadline, with no upstream call. An entry is deleted by the first `Check` after its deadline.
- `Start(action, item, outcome)` starts the key's cooldown on `OutcomeOK` and `OutcomeUnknown`, never on `OutcomeRefused`, so a refused write can be fixed and sent again at once.

The app calls `Check` and `Start` under the item's lock, the same lock it takes to act on the item, so a second request cannot pass `Check` before the first sets its deadline. The cooldowns live in memory and a restart forgets them, which is safe while the app's replay store and its check against the stored item still stand.

## Bounds

- One write per action.
- The action within the caller's deadline.
- One cooldown entry per live (action, item) key, removed after its deadline.
