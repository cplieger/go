# The write cap and the time cap

This page describes the two caps a gate can keep on top of its rate-limit holds, the write cap and the response-time cap, for anyone whose app writes to an upstream that limits content creation or CPU time.

## Why the caps exist

Some upstreams limit what a client creates, not only how many requests it sends. GitHub counts "no more than 80 content-generating requests per minute and no more than 500 content-generating requests per hour", and "No more than 90 seconds of CPU time per 60 seconds of real time", which a client can "roughly estimate" from "the total response time for your API requests" ([REST rate limits](https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api), "About secondary rate limits"). A breach arrives as a secondary limit, which holds the whole connection. The caps keep the app below those figures, so it never draws the limit.

## The write cap

```go
WriteCap: &callgate.WriteCap{
    Windows: []callgate.WriteWindow{{Limit: 400, Window: time.Hour}, {Limit: 60, Window: time.Minute}},
    Store:   writes, // a WriteStore that keeps counted writes across restarts
},
```

`Mutates` tells the attempts that count toward the cap. When it is nil, the cap counts by the write fact `Act` reads: `Config.WriteOf`'s answer where it knows, else every request whose method RFC 9110 section 9.2.1 does not define as safe, so the cap and `Act` never disagree about an attempt. A set `Mutates` is the cap's own counter, such as one that counts only some of the writes, and `Act` still tells a write by `WriteOf`, as [Writes and their outcome](actions.md) describes. `Admit` counts an `Attempt` that writes or whose fact is not known, and never asks `Mutates`, which reads a request. `New` refuses a `WriteCap` with no `Store`, no window, or a window whose `Limit` or `Window` is not above 0.

Every window is checked together. A write leaves its window exactly `Window` after it was made. GitHub's web interface counts toward the same limits, so leave a margin for the person's own writes there.

The `WriteStore` keeps the counted writes. `CountSince` compares exact `time.Time` order, so a write at `t` is counted for `since` equal to `t` and not for `t.Add(1)`. The search for a refusal's `Until` is the only place the gate calls the store again because of its previous answer: it asks again past the oldest write counted. A store that answers the same oldest write again, such as one that keeps whole seconds, gives no known moment, and the write is refused `write_cap_reached` with a zero `Until`.

## A batch of writes

The cap checks each write when `Wrap` or `Admit` commits it, and there is no reservation ahead of a batch. A batch learns the cap is full from the refusal at the write that meets it, `write_cap_reached` with `Until` the latest moment across the refusing windows at which one more write fits, the oldest counted writes leaving. The writes before it were sent. `Until` is zero when no moment is known.

## The rules per attempt

`Wrap(next)` returns the round tripper every attempt passes. Pass it as the base transport of the app's client. A client library that sends on its own transport and reports each attempt to a hook of its own, with no `*http.Request`, calls `Admit` from that hook instead, as [Writes and their outcome](actions.md#a-client-librarys-attempt-hook) shows. `Admit` runs rules 3 to 8 below, reading the pool and the write fact from its `Attempt`; rules 1 and 2 need a request and are `Wrap`'s alone. `Wrap` is `Admit` for an `*http.Request`, so both answer the same codes in the same order. An attempt whose context has ended answers its context's error before rule 1 and sends nothing ([Admission and learning](admission-and-learning.md#admission)); `Wrap` then calls neither `PoolOf` nor `WriteOf`:

1. An attempt net/http follows with another method than the request it follows, which it does only by sending a `GET` after a 301, 302 or 303 answers any method but `GET` or `HEAD`, inside a call or not, is refused `write_redirect` and sent nowhere when `Config.WriteOf` names that request a write, does not know it, or is nil and its method is not safe, since the `GET` shows nothing of whether the write ran: the write may have run. A redirected read is followed, to the next rule.
2. An attempt inside no `Config.Destinations` entry, every attempt when the gate has none, inside a call or not, is refused `destination_refused` and sent nowhere, the first send and each redirect net/http follows alike: on a redirect net/http drops only its own credential headers, and only off the first host's domain, so a key in a header of the client's own would reach the new place. An attempt is inside an entry when its scheme, host and port are the entry's and its path, with no `.` or `..` segment, is the entry's exact path, or, for an entry ending in `/`, that path without its `/` or any path below it. An attempt inside a call is judged by the entries of the `Config` the call was admitted under, so a `Reconfigure` never re-judges a running call. A redirect inside goes on to the next rule, a write after a 307 or 308 among them, with its method and body: the 307 or 308 shows the write did not run, and the rules below count the attempt again, the write cap's unit included. net/http resends the body only when the request has `GetBody`, so a streaming body is not followed and `fn` gets the 307 or 308.
3. An attempt on a gate that left its `Set`, or inside a call whose binding was released, is refused `gate_removed` or `binding_released` and sent nowhere. This is a fault in the app's code, never an answer for its client.
4. An attempt inside `Act` whose method is not safe and whose write fact `Config.WriteOf` does not know, or any such attempt when `WriteOf` is nil, or an `Attempt` with `Known` false, is refused `write_unclassified`, logged at ERROR and sent nowhere. This is a fault in the app's code, never an answer for its client.
5. An attempt on a held pool, or naming no pool while any pool is held, is refused `upstream_held` and sent nowhere.
6. A `Background` attempt on a pool at its `TimeCap.PoolCap` is refused `upstream_paced` and sent nowhere.
7. An attempt the cap counts, by `Mutates` under `Wrap` and by the `Attempt`'s fact under `Admit`, is checked against every window and committed to the store with `AddWrite` under the gate's write lock, and only then sent, or for `Admit` only then admitted, so two attempts never both take a window's last room and a restart inside the window keeps the count. A full window refuses `write_cap_reached` and sends nothing. A store that cannot be read or written sends nothing and answers `store_unavailable`. Once the attempt's context has ended, the check starts no further store call, `AddWrite` included, and answers the context's error, never `store_unavailable`. The check first prunes the store with `PruneBefore`, dropping writes older than the longest window; a prune that fails under a live context is logged with its error's class and the check goes on.
8. An attempt that passed the rules above waits out any header classification still running for another attempt, then is refused `upstream_held` and sent nowhere if a hold now refuses it, so a limit read while its write committed reaches it. A send already granted is not recalled: a limit read after the grant reaches only later attempts. A write refused here stays counted in the write cap's windows, as does a write the store recorded, whether the attempt's context ended during `AddWrite` or after it, since `WriteStore` has no call to take a write back: the cap over-refuses by that one unit until the write ages out of the window, and recovers with no action.

Every refusal from `Wrap` or `Admit` is a `*RefusedError`, which a call's classifier never sees: the call answers it as it is. It teaches the gate nothing. The attempt sent before it is learned from its own answer, as [Admission and learning](admission-and-learning.md) describes.

## The time cap

```go
TimeCap: &callgate.TimeCap{
    Window:  time.Minute,
    Cap:     30 * time.Second,
    PoolCap: map[string]time.Duration{"graphql": 20 * time.Second},
},
```

`Wrap` adds every attempt's response time, from the request to the end of its body or its transport error, to a rolling window, and `Admitted.Done` adds a dispatched attempt's time since `Admit`. An attempt counts when it ends and leaves the window `Window` after that. `Config.PoolOf` names the pool each `Wrap` attempt draws on, `Attempt.Pool` each `Admit` one, and `PoolCap` caps one pool's sum.

- `Cap` is checked when a `Background` call is admitted, over the service's whole window, and refuses with `upstream_paced`. `Until` is the moment enough counted time has left the window for the sum to drop below the cap. `State()` reads `paced` meanwhile.
- `PoolCap` is checked by `Wrap` and `Admit` on each `Background` attempt, because a call names no pool before it sends.
- A `Person` call and its attempts pass both caps and still count toward them, so a person's press always runs.

A batch of person presses is the app's loop, which stops starting targets while `State().Code` is `paced`. `New` refuses a `TimeCap` with no `Window`, a negative `Cap` and a `PoolCap` value not above 0. A `Cap` of 0 sets no service cap.

## What stays with the client

The budget reserve, which defers reads while a pool runs low, needs to know which pool a request draws on before it is sent, so it stays in the upstream's client. The client answers such a deferral with an error the classifier reads as `Deferred`, which the gate answers as `upstream_reserve`. A poller's allowance per cycle is the poller's own arithmetic over its client's budget figures.
