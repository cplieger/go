# The write cap and the time cap

This page describes the two caps a gate can keep on top of its rate-limit holds, the write cap with its reservations and the response-time cap, for anyone whose app writes to an upstream that limits content creation or CPU time.

## Why the caps exist

Some upstreams limit what a client creates, not only how many requests it sends. GitHub counts "no more than 80 content-generating requests per minute and no more than 500 content-generating requests per hour", and "No more than 90 seconds of CPU time per 60 seconds of real time", which a client can "roughly estimate" from "the total response time for your API requests" ([REST rate limits](https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api), "About secondary rate limits"). A breach arrives as a secondary limit, which holds the whole connection. The caps keep the app below those figures, so it never draws the limit.

## The write cap

```go
WriteCap: &callgate.WriteCap{
    Windows: []callgate.WriteWindow{{Limit: 400, Window: time.Hour}, {Limit: 60, Window: time.Minute}},
    Store:   writes, // a WriteStore that keeps counted writes across restarts
},
```

`Mutates` tells the attempts that count toward the cap. When it is nil, the cap counts by the write fact `Act` reads: `Config.WriteOf`'s answer where it knows, else every request whose method RFC 9110 section 9.2.1 does not define as safe, so the cap and `Act` never disagree about an attempt. A set `Mutates` is the cap's own counter, such as one that counts only some of the writes, and `Act` still tells a write by `WriteOf`, as [Writes and their outcome](actions.md) describes. `New` refuses a `WriteCap` with no `Store`, no window, or a window whose `Limit` or `Window` is not above 0, and a `Store` that is not a pointer, map, channel or func.

Every window is checked together. A write leaves its window exactly `Window` after it was made. GitHub's web interface counts toward the same limits, so leave a margin for the person's own writes there.

The `WriteStore` keeps the counted writes. `CountSince` compares exact `time.Time` order, so a write at `t` is counted for `since` equal to `t` and not for `t.Add(1)`. `Reserve`'s search for `Until` is the only place the gate calls the store again because of its previous answer: it asks again past the oldest write counted. A store that answers the same oldest write again, such as one that keeps whole seconds, gives `Reserve` no known moment, and it refuses `write_cap_reached` with a zero `Until`.

## Reserving writes

An action reserves what it may send before it sends anything:

```go
r, err := gate.Reserve(ctx, 2) // a label change that removes one name and adds one
if err != nil {
    return err // write_cap_reached or store_unavailable, a *RefusedError
}
defer r.Release()
res := b.Act(callgate.WithReservation(ctx, r), callgate.Person, send)
```

`Reserve(ctx, n)` checks the cap and takes the units in one step. In each window it counts the stored writes and the units running reservations hold.

- A window that `n` would pass refuses with `write_cap_reached`. `Until` is the latest moment across the refusing windows at which `n` fits again, the oldest counted writes leaving or a running reservation's deadline. It is zero when no moment is known, such as when only reservations with no deadline fill the window.
- A store that cannot be read refuses with `store_unavailable`.
- No `WriteCap`, `n` below 1, or `n` above a window's `Limit` is an error, never a refusal, since such a reservation can never fit.
- The units come back at `Release`, when `ctx` ends or at its deadline, so reserve under the context the writes are sent on. `Release` writes nothing and may be called more than once.
- `Reserve` also prunes the store with `PruneBefore`, dropping writes older than the longest window. A prune that fails is logged and the reservation is still taken.

A `Reservation` counts its writes on the `WriteCap` it was taken from, whatever the gate's `Config` reads when the write is sent.

## The rules per attempt

`Wrap(next)` returns the round tripper every attempt passes. Pass it as the base transport of the app's client, or through the client's own attempt hook. Its rules apply in this order:

1. An attempt inside `Act` whose method is not safe and whose write fact `Config.WriteOf` does not know, or any such attempt when `WriteOf` is nil, is refused `write_unclassified`, logged at ERROR and sent nowhere. This is a fault in the app's code, never an answer for its client.
2. An attempt on a held pool, or naming no pool while any pool is held, is refused `upstream_held` and sent nowhere.
3. A `Background` attempt on a pool at its `TimeCap.PoolCap` is refused `upstream_paced` and sent nowhere.
4. An attempt the cap counts is committed to the store with `AddWrite` and drawn from the context's reservation, under the gate's write lock, and only then sent. A commit that fails sends nothing, keeps the unit and answers `store_unavailable`. A check made at any moment sees each write as reserved or counted, never as neither, and a restart inside the window keeps the count.
5. A counted attempt with no reservation in its context, or one released, ended, taken from another gate or with no unit left, is refused `write_unreserved` and sent nowhere. This is a fault in the app's code, never an answer for its client. The spent case is a keyed write a retrying client sends again, which would otherwise let writes pass `Limit`.

Every refusal from `Wrap` is a `*RefusedError`, which a call's classifier never sees: the call answers it as it is. It teaches the gate nothing. The attempt sent before it is learned from its own answer, as [Admission and learning](admission-and-learning.md) describes.

## The time cap

```go
TimeCap: &callgate.TimeCap{
    Window:  time.Minute,
    Cap:     30 * time.Second,
    PoolCap: map[string]time.Duration{"graphql": 20 * time.Second},
},
```

`Wrap` adds every attempt's response time, from the request to the end of its body or its transport error, to a rolling window. An attempt counts when it ends and leaves the window `Window` after that. `Config.PoolOf` names the pool each attempt draws on, and `PoolCap` caps one pool's sum.

- `Cap` is checked when a `Background` call is admitted, over the service's whole window, and refuses with `upstream_paced`. `Until` is the moment enough counted time has left the window for the sum to drop below the cap. `State()` reads `paced` meanwhile.
- `PoolCap` is checked by `Wrap` on each `Background` attempt, because a call names no pool before it sends.
- A `Person` call and its attempts pass both caps and still count toward them, so a person's press always runs.

A batch of person presses is the app's loop, which stops starting targets while `State().Code` is `paced`. `New` refuses a `TimeCap` with no `Window`, a negative `Cap` and a `PoolCap` value not above 0. A `Cap` of 0 sets no service cap.

## What stays with the client

The budget reserve, which defers reads while a pool runs low, needs to know which pool a request draws on before it is sent, so it stays in the upstream's client. The client answers such a deferral with an error the classifier reads as `Deferred`, which the gate answers as `upstream_reserve`. A poller's allowance per cycle is the poller's own arithmetic over its client's budget figures.
