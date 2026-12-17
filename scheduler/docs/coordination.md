# Overlap guard and run coalescing

This page covers how scheduler stops two runs of one job from overlapping when they start from different processes, such as the daemon's timer and a `docker exec` trigger. It is for developers whose job can start from more than one entry point.

## The overlap guard

`TryLock(path)` takes a non-blocking `flock(2)` lock on a file, and `Unlock` releases it. The lock serializes runs within one process, such as a startup run racing a tick, and across processes, such as a `docker exec` trigger racing the loop. When another holder owns the lock, `TryLock` returns `ok == false` with no error. `TryLock` says where to put the file and what it records in it.

With `TryLock` alone, a trigger that arrives mid-run is refused. `Exclusive` can queue it as a rerun instead.

## Run coalescing across processes

`Exclusive` runs at most one job at a time among the calls that share its directory. Pass the same directory to `NewExclusive` at every entry point of the job, such as the daemon's tick and a subcommand that an operator or an external scheduler runs with `docker exec`. `Run` and `RunOrSkip` say what a call records when the job is busy, and `WithQueueCapacity` sets how many requests the queue holds.

After each run, the holder checks the counter file `cycle.queued`. It takes one request before each rerun, until a deferral rule or a counter file failure below stops it. The counter file schedules no work on its own. When a later call clears a positive count as it starts and then calls the job, that run covers the requests it cleared.

```go
ex := scheduler.NewExclusive("/config", scheduler.WithLogger(logger))

// Daemon: RunLoop ticks use skip mode. A busy lock means the job is already
// running, and the next tick provides freshness, so never queue a tick.
scheduler.RunLoop(ctx, func(ctx context.Context) {
	_, err := ex.RunOrSkip(func() error { return runCycle(ctx) })
	if err != nil {
		logger.Error("timer run failed", "err", err)
	}
}, scheduler.LoopOptions{Cadence: scheduler.Scheduled(sched.Interval)})

// Poll subcommand, run by an operator or an external scheduler, uses queue
// mode, so the request is met by a run that starts after it arrived.
outcome, err := ex.Run(func() error { return runCycle(ctx) })
if err != nil {
	logger.Error("poll failed", "err", err)
	os.Exit(1)
}
switch outcome {
case scheduler.OutcomeQueued, scheduler.OutcomeDiscarded:
	os.Exit(0) // recorded, or covered by a request already queued
}
```

`OutcomeQueued` and `OutcomeDiscarded` are success for the requesting process, so it can log and exit 0. `Outcome` says how to read each result beside its error.

A lock, queue or slot file failure is an `*Error`. `Error` says what its message holds, and `Error.Unwrap` which causes `errors.Is` and `errors.As` reach. An `Exclusive` failure names `cycle.lock` or `cycle.queued` in its operation and keeps only the errno as its cause, since `Exclusive` built that path itself.

`Pending` reports the queued request count. For holder diagnostics, call `ReadHolder` with `filepath.Join(dir, ExclusiveLockName)`. `NewExclusive` and `Exclusive` say what the directory needs and where to put it.

## Counter file failures and panics

`Exclusive` normally decides each start inside a transaction on `cycle.queued`. `Outcome` says how a file failure shows in the result. This is what each failure and each panic does:

- When the transaction fails before the decision, the call probes the cycle lock alone. A failed probe returns `OutcomeNone`. A busy lock returns `OutcomeSkipped` from `RunOrSkip` and `OutcomeNone` from `Run`, which cannot record the request. A call that takes the lock reads the gate, then calls the job or returns `OutcomeGated`.
- When the clear at the start fails, the call still calls the job. Old requests can stay in the file, or the failed write can leave the count incomplete. When the write that records a request fails, the call returns `OutcomeNone`.
- When a check after the job fails before it reads the count, the holder changes nothing in the file and releases the cycle lock. When the write that takes a rerun fails, that rerun does not start.
- A panic releases the cycle lock the call holds before it reaches your code. A panic in the job leaves the file alone. After a failed rerun write, or a panic in your log handler between a decided start and its job, the call tries to leave at least one request queued.
- A restore that fails can lose that request. On an ordinary return, its error joins the call's error.

Content the counter cannot parse, such as an incomplete write, reads as no requests.

## Deferral rules

Three rules are deliberate. A request a rule defers stays in the counter file.

- A failed run does not stop queued demand. The holder takes the next request whether the job succeeded or failed, up to the rerun cap below.
- `WithGate` puts a stop signal, usually the shutdown context's `Done`, in front of every start. Its documentation says what a closed gate does to a start and to queued requests.
- One holder runs at most 8 queued reruns per acquisition. Past that cap it stops and defers the rest.

## Log lines

`WithLogger` sets the logger an `Exclusive` reports to. The message text is stable, so alert rules can match it, and a change to any message is a breaking change. Every attribute is an integer. `pending` is the new count when `Run` records a request, and the count read from the counter file otherwise. `capacity` is the queue capacity in effect, `cap` is the rerun cap, and `attempt` numbers the reruns from 1. The two lines logged just before the job is called can have no run after them, when your log handler panics.

| Message | Level | When |
| --- | --- | --- |
| `cycle lock busy; queued rerun request` | INFO | `Run` found the cycle lock busy and recorded a request |
| `cycle lock busy; rerun already queued; discarding request` | INFO | `Run` found the cycle lock busy and the queue full |
| `cycle lock busy; skipping tick` | WARN | `RunOrSkip` found the cycle lock busy |
| `running queued cycle request` | INFO | The holder took a queued request and is about to call the job |
| `stale queued-run marker cleared at startup` | WARN | A call that just took the lock cleared a positive count and is about to call the job |
| `rerun cap reached; deferring queued demand` | WARN | The holder reached the rerun cap with requests still queued |
| `cycle gate closed; skipping run` | INFO | A call took the cycle lock and found the gate closed |
| `cycle gate closed; deferring queued demand` | INFO | The holder had rerun budget left and found requests queued at a closed gate |

## Custom coalescing state

Use `SlotFile` to share your own coalescing payload across processes, when your state needs more than a count. `SlotFile` and `SlotFile.Mutate` say how a transaction locks the file, what your function gets, how your parser reads damaged bytes, the size limit and the errors. What the bytes mean, how concurrent requests merge and when a request counts as served are your policy.
