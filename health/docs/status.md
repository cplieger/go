# The health verdict

This page is for a Go developer wiring health into a service. It covers recording the verdict, serving it at `/healthz`, shutdown, a work loop that stops, several work loops, other signals and the log lines.

## Recording the verdict

A service keeps its verdict in one `*health.Status`, created with `NewStatus` in the long-running process. A Status starts unhealthy. Call `Set(true)` once the service is doing its job, and `Set(false)` when it cannot. `Set` is safe to call from any goroutine, and `Healthy` reads the verdict without waiting on a writer.

Healthy should mean that the service is doing its own job now. Never make it depend on an upstream outside the service. A restart cannot fix an upstream, and a healthcheck that fails for one restarts a working container.

The zero `Status` is ready to use, with no marker and `slog.Default`. Only its first healthy log line lacks a `duration` (see Logging). A `Status` must not be copied after first use.

## Serving it

`CheckHandler` serves the verdict at `GET /healthz`. Each `Check` pairs a `Signal` with a `Reason`, one plain sentence that the body lists while that signal is unhealthy:

```go
mux.Handle("GET /healthz", health.CheckHandler(
    health.Check{Signal: st, Reason: "the service is starting or shutting down"},
    health.Check{Signal: store, Reason: "the store is not writable"},
))
```

The handler answers 200 while every check is healthy, and 503 otherwise, listing the reason of each failing check in order:

```json
{"status":"ok"}
{"status":"unhealthy","reasons":["the store is not writable"]}
```

Give a check a `Name` too, a short word such as `store`. The header `Health-Failing` names up to five failing checks and counts the rest, and the [HTTP probe](http-probe.md) prints it. So `docker inspect` names the part that is down: `unhealthy: LISTEN_ADDR: answered 503 Service Unavailable: store`. A name follows the rule of `ValidID`, and one that does not is left out. Anyone who can reach the address can read the name, like the reason.

Each response loads the state of this package's own signals once each: a `*Status`'s verdict, the verdict behind the `Signal` that `Fresh` returns, and a `*Loop`'s last beat. Then it reads the clock once. So a Status and its `Fresh` answer from one verdict, and every lease is measured at one time. Two different Status or Loop values are loaded one after the other, not at one instant. Any other signal, including a type of yours that embeds a `*Status`, is read through its own `Healthy`, once per check.

Both carry `Content-Type: application/json`, `Cache-Control: no-store` and `X-Content-Type-Options: nosniff`, and no timestamp: the `Date` header carries the time. Registered as `GET /healthz`, the route also answers `HEAD`, and 405 to every other method. A nil `Signal` is unhealthy, and an empty `Reason` reads as "the app reports itself unhealthy".

Write each reason where you wire the check, never from an error's text. The endpoint answers without authentication, and error text can carry paths, hosts or tokens.

Each request reads every signal again. Reading a Status costs one atomic load and no file access, so a busy prober costs the service almost nothing.

## Shutdown

During shutdown, work that finishes late can call `Set(true)` and hide that the service is stopping. Call `BeginDrain` when shutdown begins, before you wait for work in flight:

```go
st.BeginDrain()
// wait for work in flight; a Set(true) from it is dropped
```

`BeginDrain` makes the verdict unhealthy at once and for good. After it, a healthy `Set` is dropped and an unhealthy one still lands. One lock covers the drain check and the write, so shutdown wins a race with a completion. Calling it twice is safe. With a marker, `BeginDrain` also tries to remove the file unless the marker stays in degraded mode; a removal that fails is logged, once per distinct error in a run of failures, as the [marker file](file-marker.md) page describes.

## A work loop that stops

A verdict that a work loop sets once per cycle stays healthy after the loop deadlocks. `Fresh(d)` returns a `Signal` that fails while the verdict is healthy and its last healthy `Set` is older than `d`. List it beside the Status:

```go
lease := health.Lease{Interval: interval, Cycles: 3}.Duration()
mux.Handle("GET /healthz", health.CheckHandler(
    health.Check{Signal: st, Reason: "the last run failed"},
    health.Check{Signal: st.Fresh(lease), Reason: "the work loop has stopped"},
))
```

Every healthy `Set` restarts the age, even when the verdict was already healthy. `Fresh` passes an unhealthy verdict, so each failure gives its own reason. The Status's reason shows when the service reports a fault, and `Fresh`'s when a loop stopped refreshing a healthy verdict.

During a drain only the Status's reason is listed. A non-positive `d` never fails. Pass `Fresh` the same lease the healthcheck gives `WithMaxAge`. The [freshness deadline](freshness.md) page explains how to build it.

To test the stale case, create the Status inside `synctest.Test`, call `Set(true)` and sleep one nanosecond past the lease. Then serve the request with `httptest.NewRecorder` and the handler's `ServeHTTP`. Do not send it through a listener: a goroutine waiting on the network keeps the bubble's clock from moving, so the sleep never returns. Check the marker file there only by whether it exists, never by its age, because its modification time comes from the real clock.

## Several work loops

A service with several event-driven loops gives each loop its own lease and one owner of the Status. Loops that each refresh one shared verdict hide a stopped loop behind a live one. `Loops` is that owner. On every tick it sets the Status healthy only while every loop has beaten within its lease. `/healthz` lists one `Check` per loop, so its reasons name the loop that stopped.

```go
st := health.NewStatus()
loops, err := health.NewLoops(st, health.LoopsOptions{Logger: logger})
if err != nil {
    return err
}
watch, err := loops.Add("watch", health.Lease{Interval: 10 * time.Second, Cycles: 3})
if err != nil {
    return err
}
mux.Handle("GET /healthz", health.CheckHandler(
    health.Check{Signal: st, Reason: "the service is starting, shutting down or not running all its loops"},
    health.Check{Signal: st.Fresh(loops.Lease().Duration()), Reason: "the loop owner has stopped"},
    health.Check{Signal: watch, Reason: "the watch loop has stopped"},
))
go func() { _ = loops.Run(ctx) }()

for {
    select {
    case ev := <-events:
        handle(ev)
    case <-watch.C():
    case <-ctx.Done():
        return
    }
    watch.Beat()
}
```

- Once `NewLoops` has the Status, `Loops` is its only writer. A Status holds one verdict, so a second writer's verdict would last only until the next tick. Only a writer that ticks keeps `Fresh` passing.
- The owner sets the Status on every tick, 5 seconds unless `LoopsOptions.Tick` says otherwise, not only when the value changes. That is because a healthy `Set` is what restarts the age `Fresh` and `RunProbe` read. `Lease` is the owner's own lease, three ticks, for `Fresh` and `WithMaxAge`, so an owner that stopped fails too.
- An idle loop still beats. It selects on its own `C` in the same wait that receives its events, and beats after every wake. `C` ticks every `Interval` of its lease. A loop that stopped turning, idle or busy, stops beating and goes stale. Treating a loop that is idle by design as holding its deadline would let a wedged idle loop read healthy for ever.
- One goroutine is one loop, and every wait in it wakes within `Interval`:
  - A goroutine with several phases, such as a connection's read phase and its reconnect backoff, registers one loop, and every phase beats. Two loops that hand liveness to each other inside one goroutine are that goroutine's one loop. One parked while the other runs could never fail.
  - A wait that cannot select, such as a blocking network read, wakes on a read deadline of `Interval` or on the connection's keepalive. It beats on that wake.
  - A loop may wait for a dependency before its first pass, such as a scan that starts once an upstream answers. It starts its goroutine at boot and waits in a `select` on the dependency's signal, the context and `C`. An upstream that stays down keeps it turning and healthy, so an upstream problem never fails `/healthz`.
- A library that registers several loops on the app's `Loops` uses `AddAll`, one `LoopSpec` per loop. It registers every loop or none, and returns them in spec order. A refused batch leaves the `Loops` as it was, so an app that keeps running without that library never reads stalled for a loop it does not run. `Add` is `AddAll` of one spec, with the same refusals. `AddAll` of zero specs registers nothing.
- A loop's lease counts from `Run`'s start until its first `Beat`. `Add` refuses a lease no longer than its `Interval`, which would read a turning loop as stale between its beats. The owner's tick only sets how late a stall is read.
- A verdict the service already keeps moves into `Loops` by its kind:
  - A level verdict is true or false now, and false by itself when its cause fails (a supervisor's last ping). It goes in `LoopsOptions.Also` as a `Signal`, which `Loops` ANDs into every `Set`.
  - A per-pass beat is a `Set(true)` after each pass (a sweeper's committed pass). It becomes a loop. Register it with a lease longer than its longest pass interval, call `Beat` where it called `Set(true)`, and never read its `C`. Folded into `Also`, the stored value would stay true after the passes stop, and a stalled sweeper would read healthy for ever.
- After `BeginDrain` every healthy `Set` the owner makes is dropped, so a shutdown never reads healthy. Call `BeginDrain` before ending `Run`'s context. Once `Run` returns, every loop's `C` stops ticking, so a loop also selects on that context.
- `NewLoops`, `Add`, `AddAll` and `Run` answer an error for a call the API does not allow:
  - A nil Status, a negative tick or a nil `Also` entry.
  - A loop id outside `a-z`, `0-9` and `_`, taken twice, or repeated within one `AddAll`.
  - A lease `Add` refuses.
  - An `Add` or `AddAll` after `Run` began, or a second `Run`.

`Loops` logs a loop's lease running out and its return through `LoopsOptions.Logger`, or `slog.Default()` at the time of each line. It writes them after it sets the Status on that tick, so a log write that blocks never holds that tick's verdict back. It does hold back the owner's next tick, and `Run`'s return after its context ends, until the write returns. Its events are part of the module's API: an alert may key on them, so a rename waits for a major release.

| `msg` | Level | Attributes |
| --- | --- | --- |
| `health.loop.stalled` | Warn | `loop_id`, the id `Add` or `AddAll` took, and `code=loop_stalled` |
| `health.loop.resumed` | Info | `loop_id`, and `duration`, from the tick that first read the loop stale to the tick that read its beat |

`loop_id` is the service's constant loop name, never a setting's value. The Status logs its own changes of verdict as well, as [Logging](#logging) says.

## Other signals

Any type with a `Healthy() bool` method is a `Signal`. `SignalFunc` adapts a function, as `http.HandlerFunc` adapts one to a handler, for a condition the service already tracks:

```go
health.Check{
    Signal: health.SignalFunc(func() bool { return queue.Len() < queue.Cap() }),
    Reason: "the job queue is full",
}
```

A nil `SignalFunc` is unhealthy.

## Logging

The Status logs one line for each change of verdict, with the message `health state changed`:

| Change | Level | Attributes |
| --- | --- | --- |
| Turned healthy | Info | `healthy=true`, and `duration`, how long the service was unhealthy |
| Turned unhealthy | Warn | `healthy=false` |
| `BeginDrain` on a healthy verdict | Warn | `healthy=false draining=true` |

A `Set` that repeats the verdict logs no change line, and neither does a first `Set(false)`, because a Status starts unhealthy. The marker's own failure and recovery lines can still appear. A lease that lapses under `Fresh` changes no recorded verdict, so it logs nothing either: `/healthz` names it. The first healthy line after start carries how long the service took to turn healthy. A zero `Status` that never ran `NewStatus` has no start time, so its first healthy line has no `duration`.

Lines go to the logger passed with `NewStatus(health.WithLogger(l))`, or to `slog.Default()` at the time of each line. The marker's own lines are on the [marker file](file-marker.md) page.

Each call hands its own lines to the logger's handler after it releases the Status's lock, and returns once those handler calls return. Each line carries the time of its change and, with `AddSource`, a source inside this package. `BeginDrain` changes the verdict, and tries the marker removal unless the marker stays in degraded mode, before it writes its line.

A log write that blocks, such as a full container log pipe, holds back no reader and no verdict another goroutine records. The verdict of the call that writes the line has already landed. That goroutine itself waits for the write, so a loop that sets its verdict on every tick records nothing new until the write returns. A handler or pipe that two calls share can delay both, after their verdicts have landed.

So when calls overlap, their lines can reach the log out of order. Each line's time is read under the lock, at its change. A handler that writes the record's time therefore keeps the order of the changes, unless two times tie or the wall clock steps back. The default logger before `slog.SetDefault` stamps a line when it writes it instead. A handler that panics ends its own call's remaining lines, and the panic reaches that call.
