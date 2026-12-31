# Writes and their outcome

This page describes how an app sends a write through the gate, decides whether a failed write may have run, settles it with a re-read and keeps a cooldown per item, for anyone wiring an action such as a grab, a merge or a rescan.

## Act sends a write once

`Binding.Act(ctx, class, fn)` runs `fn`, one write, as a call of that class, and answers a `Result` with its `Outcome`. Admission, the slots and learning are those of `Call`. The class is the caller's: `Person` for a person's press, `Background` for a write the app's own loop sends, which is spaced, stopped at the time cap and refused while the service cools down. `Held` is no action class: `Act` answers `OutcomeRefused` with `ErrActionClass` and runs nothing.

Admission and its waits before `fn` is called (a trial read, the spacing, a slot) follow the caller's context. A write queued from a tab the person closed is never sent: `Act` answers `OutcomeRefused` with the context's error. From the moment `fn` is called, it runs on the caller's context values without its cancellation, so a person who closes the tab then never turns a sent write into an unknown one. `fn`'s context keeps the caller's deadline, and a write cut there is `OutcomeUnknown`, unless its connection was still being opened, as [the outcome](#the-outcome) gives. When `fn` returned an error and the gate sees the deadline ended before it gives its verdict, `Act` answers the deadline's error and decides the outcome from `fn`'s error and the action's attempts, as it would with time left, so a write the upstream refused stays `OutcomeRefused`. A refusal or `Transient` lesson the gate already applied keeps `fn`'s error, and a limit applies either way.

`fn` must send at most one write, because the gate cannot tell a retry of it from a second write. Reads may come before and after it. An attempt that a goroutine of `fn` makes after `fn` returned is refused with an error that wraps `context.Canceled`, since `Act` has told by then whether the write ran.

`Act` sees only the attempts that pass this gate's `Wrap` or `Admit`, so every attempt `fn` sends must go through one of them: a write sent on another client is one `Act` never saw. `fn` must not call its own gate, under `Act` or `Call`: a nested call takes a second slot, and its attempts are not the outer call's.

No retry runs below a gate. A read is tried again above it, as [rule 7](app-upstreams.md#7-no-retry-below-a-gate-three-tries-of-a-read-above-it) of the guide shows, and a write is not. A client under a gate runs with the retry of [httpclient](https://github.com/cplieger/go/tree/main/httpclient) off, for reads and writes alike, and `fn` stops at its first error, so the call learns a refusal before any further attempt, and a limit holds from the attempt that meets it. The gate's hold is the retry policy, and callgate adds no retry loop of its own: a second send of a write the upstream cannot recognise as a repeat is a duplicate nothing undoes. Go's `http.Transport` also resends on its own, inside the one attempt the gate admitted: an idempotent HTTP/1 request when a reused connection fails, and an HTTP/2 request on a refused or lost stream. A budget of physical sends therefore needs a transport verified to send once. Where none is at hand, an HTTP/1-only transport with `DisableKeepAlives` set closes the reused-connection case.

### How Act decides what is a write

`Config.WriteOf` tells, for each attempt, whether it may change the upstream, because only the app knows its operations. It answers `(write, known)`, with `known` false when it cannot tell. The app fills it from its client's operation table, by method and path pattern, or from a value of its own that the call site puts on the request's context. Each attempt is asked on its own, so the requests a client sends on the write's context that are not the write are told apart from it: the token mints an SDK sends when its token has expired, a GitHub GraphQL query sent as a `POST`, or the detection reads an arr client sends before its command.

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

An attempt with a safe method (`GET`, `HEAD`, `OPTIONS` or `TRACE`, RFC 9110 section 9.2.1) is a read whatever `WriteOf` would answer, and `WriteOf` is not asked. Inside `Act`, an attempt with any other method whose fact `WriteOf` does not know, or any such attempt when `WriteOf` is nil, is refused by `Wrap` before it is admitted or sent, as is an `Attempt` with `Known` false that `Admit` is given inside `Act`, with a `*RefusedError` of code `write_unclassified` wrapping `ErrWriteUnclassified`, and logged at ERROR. That refusal is a fault in the app's code and nothing of that attempt reaches the upstream; with no write recorded before it, the outcome is `OutcomeRefused`. The method alone never makes an attempt the write. Outside `Act`, an attempt whose fact is unknown is sent, and of its redirects only one net/http would follow with another method, or outside `Config.Destinations`, is refused. A write net/http follows inside an entry after a 307 or 308 is sent with its method and body, since the 307 or 308 shows the write did not run. A `GET` net/http would send after a 301, 302 or 303 answers an attempt `WriteOf` names a write, does not know, or, when `WriteOf` is nil, whose method is not safe is refused `write_redirect` before it is sent, inside `Act` or not, and the write may have run. The write cap counts by the same fact unless `WriteCap.Mutates` is set, as [The write cap and the time cap](write-cap.md) describes.

Each attempt teaches from its own answer, never from a later refusal. When the gate refuses an attempt, `fn`'s error is that refusal, so the call learns the attempt sent before it from what that attempt met: no answer (a cut connection, a timeout) is a `Transient` answer, because it may have run; a status `Classify` read as `Limited` at its headers, a 503 included, was held then; a 429 is a limit held for its own `Retry-After` on the attempt's own pool; a status httpclient retries is an unattributed `Transient` answer; any other status teaches nothing. The refusal itself teaches nothing.

When another attempt reaches the gate after a write, refused or sent, the write's own answer decides it: a 2xx may have run, because whether the upstream applied it is `fn`'s reading of the answer, a status httpclient retries other than 429 may have run, so may a write net/http would follow with another method, which it does only after a 301, 302 or 303, because the `GET` it would send shows nothing of the write, any other status did not, and no answer is decided by the proof of rule 6 below. The last write, when no attempt followed it and none was still under way when it was sent, is decided by `fn`'s error through `OutcomeOf` when the `Answer` carries the status the write was answered with. A read is under way until its body is read to the end or closed, so close it, and return on its error, before you send the write. `Act` cannot tell the error of a read that ended just before from the write's own answer. So a 2xx `fn` reads as refused, such as a GraphQL `200` with errors or a merge answered not merged, is `OutcomeRefused` when its `Answer` says 200. An error with no status or another one says nothing of the write, such as an answer that is cut off, a save of your own that fails or a second read, and what the write itself met decides then. A `Deferred` answer describes an attempt the client held unsent after the write, so the write's own answer decides it then. A 301, 302 or 303 that a client does not follow leaves the write `OutcomeUnknown`, since a 303 is the usual answer to a write that ran. When `fn` fails, across the action's write attempts, the least sure decides: one that may have run makes the outcome `OutcomeUnknown`, else it is `OutcomeRefused`, so an answered read-back never hides a write that may have run. Rule 3 below holds after a write too: an `Unsure` answer for `fn`'s own error is `OutcomeUnknown`, except for a `Deferred` one, which leaves the write's own answer in charge. When `fn` fails and the gate sent only reads, by `WriteOf`'s answer or by their safe method, nothing was written, and `Act` answers `OutcomeRefused`.

`OutcomeOK` means `fn` returned no error: the caller read the write's answer as accepted. The gate never reads a business outcome from a status, and learns its own health only from what `Classify` reads of `fn`'s error and from a 429 the gate saw. `OutcomeOK` does not mean the write was applied exactly once. The transport `Wrap` wraps must not carry an idempotency header on a write unless the upstream deduplicates on it.

### A client library's attempt hook

A client library that sends on its own transport takes the gate inside its retry layer. forgeapi v3's `WithAttemptObserver` takes a round-tripper wrapper, so it takes `gate.Wrap` itself, and every attempt meets `Wrap`'s rules with its full request and response headers. The client is built with its retries off, as [Act sends a write once](#act-sends-a-write-once) requires, since each retry it sent would reach the gate as another attempt. The gate reads the pool and the write fact from the client, so it is reconfigured once the client exists:

```go
client, err := github.New(conn, forgeapi.WithAttemptObserver(gate.Wrap), forgeapi.WithRetries(0))
if err != nil {
    return err
}
cfg.PoolOf = client.PoolOf
cfg.WriteOf = func(r *http.Request) (write, known bool) { return forgeapi.Mutates(r), true }
err = gate.Reconfigure(cfg)
```

Such a gate sets `Config.Destinations` to the forge's entries ([Classifying GitHub answers](github.md#destinations)), and `Wrap` closes the request body of an attempt it refuses, as a round tripper must.

A hook that hands the gate no `*http.Request` calls `Admit(ctx, attempt)` before the send and `Done` once it ended. `fn` runs the client's operation under `Binding.Call` or `Act` with the context it was given, which carries the call to `Admit`. `Admit` runs the rules per attempt that need no request ([The write cap and the time cap](write-cap.md#the-rules-per-attempt)) and answers the same `*RefusedError` codes as `Wrap`; a gate fed this way sets no `Config.Destinations`, since it never sees a URL. `Attempt.Pool` names the pool for holds, `TimeCap.PoolCap` and `State()`, and `Attempt.Write` with `Known` is the write fact `Act` and the write cap read. A counted write is committed before `Admit` answers.

`Headers(status, header)` reports the attempt's answer once its headers arrive, before its body is read, and holds at once on a status `Classify` reads as `Limited`, a 503 included, as `Wrap` reads one at its headers, with the headers' `Retry-After`. A hook that has the response's headers calls it, so the stated wait holds even when the call ends on its context while the body is read. Only the first `Headers` counts.

`Done(dispatched, status)` completes the attempt once, and a second call does nothing. A dispatched attempt adds its time since `Admit` to the time cap. Unless `Headers` reported it, its status, 0 when no answer came, is the answer `Act` reads to tell whether a write may have run, as the rules above decide it for `Wrap`, and it holds as `Headers` does with no headers: a 429 `Classify` does not answer holds the attempt's pool provisionally, for the curve's current step, and the whole service on the curve when `Attempt.Pool` is empty. An attempt never dispatched adds nothing, and as a write it did not run. Until `Headers` or `Done` a write that `Admit` let through may have run. Neither learns anything else: the call learns at its end from `fn`'s error, and a call refused by a later attempt learns the attempt before it from its status alone.

## The outcome

`OutcomeOf(err, answer)` decides, in this order:

1. A nil error is `OutcomeOK`.
2. A `*RefusedError` from the gate anywhere in the error is `OutcomeRefused`, because admission refuses before anything is sent, except `write_redirect`, which is `OutcomeUnknown`: it refuses the `GET` net/http would send after a write it redirected with a method change, and that write may have run.
3. An `Unsure` answer is `OutcomeUnknown`. The app's classifier sets `Unsure` when its client says the call may have run whatever its status, such as a merge the upstream accepted with no verdict yet.
4. The status 301, 302 or 303 is `OutcomeUnknown`, the usual answer to a write that ran. Otherwise `Refused`, `Limited`, `Deferred`, or `OK` with an error, is `OutcomeRefused`: the upstream answered and refused, or the client held the call and sent nothing.
5. `Transient` with a status is `OutcomeRefused` when the answer is `Attributed` to the upstream itself, else `OutcomeUnknown`. A reverse proxy's 502 or 504 after it forwarded the request looks the same as the upstream's own, so only an attributed status shows the write did not run. When another attempt followed the write, a 503 the upstream itself sent reads `OutcomeUnknown` instead, on purpose: a retryable status means the request may have reached the handler.
6. `Transient` with no status is `OutcomeRefused` where `httpclient.Unsent` says that the error proves the write never left, such as a name that does not resolve, a refused connection, one that took too long to open or a certificate that is not trusted. Every other error is `OutcomeUnknown`. The `Cause` alone proves nothing, because a body that is sent as it is read can fail with the same cause. `Wrap` watches an `*http.Transport` for that proof. When you hand the gate another transport, put `httpclient.WitnessSend` around the one that sends.

The error has to come from one send. A write that a client sent more than once has an outcome for each try, and one `OutcomeUnknown` among them decides. `Act` knows the attempts it saw. When it let no write through, the write did not run, also when an attempt's own time was over before the gate admitted it. When `fn` returns a gate's refusal or an error that does not carry the write's own status, what the write itself met decides.

An answer of no `Kind` is `OutcomeUnknown`. `OutcomeOf` needs no `Binding`, so a write that crosses no gate, such as a container start over a host channel, builds its own `Answer`, for example `{Kind: Transient, Unsure: true}` when no reply came.

## The re-read decides

`Settle(ctx, result, reread)` runs `reread` only when the outcome is `OutcomeUnknown`:

- `done` true answers `OutcomeOK`.
- `done` false keeps `OutcomeUnknown`, because an accepted write can still land later.
- An error keeps `OutcomeUnknown`, with the re-read's error joined to the action's.
- With a re-read given, a context that has already ended runs none and keeps `OutcomeUnknown`, with the context's error joined to the action's.

`Settle` never turns an unknown outcome into `OutcomeRefused`, and any other outcome comes back as it is: only an answer can show a write did not run. An upstream re-read runs through the same binding at the action's class, and a local re-read, such as reading a file back, passes no gate. `Settle` needs no `Binding` either.

The app may map one of its own refusals to `OutcomeUnknown` before `Settle` when the refusal can be the action's own earlier effect. A resent file write that answers `stale_version` may have found the file changed by its own first attempt, so the re-read compares the file with what the write meant to leave.

An action with no re-read, such as a rescan an upstream runs on its own queue, passes a nil `reread`, and `Settle` keeps its result as it is, `OutcomeUnknown` included. The app answers an unknown outcome with httpwire's `outcome_unknown` code, which a keyed row's replay store keeps, so a resend with the same `Idempotency-Key` from the page never sends a second write.

## The cooldown per action and item

`NewCooldowns(map[string]time.Duration{"rescan": 2 * time.Minute, "search": 10 * time.Minute})` builds one map of deadlines under one lock. A key is an (action, item) pair, so a rescan never delays a search of the same item. An action the map does not name, or names with no duration above 0, has no cooldown.

- `Check(action, item)` answers nil, or a `*RefusedError` with `CodeCooldownActive` and `Until` the key's deadline, with no upstream call. An entry is deleted by the first `Check` after its deadline.
- `Start(action, item, outcome)` starts the key's cooldown on `OutcomeOK` and `OutcomeUnknown`, never on `OutcomeRefused`, so a refused write can be fixed and sent again at once.
- `Clear(action, item)` ends the key's cooldown, so a person who fixed the cause can send the action again; `ClearAll()` ends every key's.

The app calls `Check` and `Start` under the item's lock, the same lock it takes to act on the item, so a second request cannot pass `Check` before the first sets its deadline. The cooldowns live in memory and a restart forgets them, which is safe while the app's replay store and its check against the stored item still stand.

## Bounds

- One write per action.
- The action within the caller's deadline.
- One cooldown entry per live (action, item) key, removed after its deadline or by `Clear`.
