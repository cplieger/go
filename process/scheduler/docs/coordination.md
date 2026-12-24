# Overlap guard and run coalescing

This page covers how scheduler stops two runs of one job from overlapping when they start from different processes, such as the daemon's timer and a `docker exec` trigger. It is for developers whose job can start from more than one entry point.

## The overlap guard

`TryLock(path)` takes a non-blocking `flock(2)` lock on a file, and `Unlock` releases it. `Lock` says which runs it serializes, and `TryLock` what it returns, where to put the file and what it records in it.

With `TryLock` alone, a trigger that arrives mid-run is refused. With `Exclusive`, it can be recorded as a request, as `OutcomeQueued` says.

## Run coalescing across processes

`Exclusive` runs at most one job at a time among the calls that share its directory. Pass the same directory to `NewExclusive` at every entry point of the job, such as the daemon's tick and a subcommand that an operator or an external scheduler runs with `docker exec`. `Outcome` says what a call records when the job is busy, and `WithQueueCapacity` sets how many requests the queue holds.

After the job returns, with or without an error, the holder checks the counter file `cycle.queued`. It takes one request before each rerun, until a deferral rule or a counter file failure below stops it. The counter file schedules no work on its own. When a later call clears a positive count as it starts and then calls the job, that run covers the requests it cleared.

```go
ex := scheduler.NewExclusive("/config", scheduler.WithLogger(logger))

// Daemon ticks use skip mode.
scheduler.RunLoop(ctx, func(ctx context.Context) {
	_, err := ex.RunOrSkip(func() error { return runCycle(ctx) })
	if err != nil {
		logger.Error("timer run failed", "err", err)
	}
}, scheduler.LoopOptions{Cadence: scheduler.Scheduled(sched.Interval)})

// Poll subcommand, run by an operator or an external scheduler, submits in
// queue mode.
outcome, err := ex.Run(func() error { return runCycle(ctx) })
if err != nil {
	logger.Error("poll failed", "err", err)
	os.Exit(1)
}
switch outcome {
case scheduler.OutcomeQueued, scheduler.OutcomeDiscarded:
	os.Exit(0)
}
```

`OutcomeQueued` and `OutcomeDiscarded` are success for the requesting process, so it can exit 0. See `Outcome` for result handling and `Error.Unwrap` for the causes of a file error.

`Pending` reports the queued request count. For holder diagnostics, call `ReadHolder` with `filepath.Join(dir, ExclusiveLockName)`. `NewExclusive` and `Exclusive` say what the directory needs and where to put it.

## Counter file failures and panics

`Exclusive` normally decides each start inside a transaction on `cycle.queued`. `Outcome` says how a file failure shows in the result. This is what each failure and each panic does:

- When the transaction fails before the decision, the call probes the cycle lock alone. A failed probe returns `OutcomeNone`. A busy lock returns `OutcomeSkipped` from `RunOrSkip` and `OutcomeNone` from `Run`, which cannot record the request. A call that takes the lock reads the gate, then calls the job or returns `OutcomeGated`.
- When the clear at the start fails, the call still calls the job. Old requests can stay in the file, or the failed write can leave the count incomplete. When the write that records a request fails, the call returns `OutcomeNone`.
- When the transaction after the job fails before it reads a count, the holder releases the cycle lock without changing the counter. Every request still recorded, including one recorded before that release, stays pending for a later call. When the write that takes a rerun fails, the job is not called for that rerun.
- When a panic unwinds the call, the call releases any cycle lock it still holds before the panic reaches your code. A panic in the job makes no further counter update. After a failed rerun write, or a panic in your log handler between a decided start and its job, the call tries to leave at least one request queued.
- A restore that fails can lose that request. On an ordinary return, its error joins the call's error.

## Deferral rules

Two rules are deliberate. A request a rule defers stays in the counter file.

- See `WithGate` for when a closed gate defers a rerun.
- One holder runs at most 8 queued reruns per acquisition. Past that cap it stops and defers the rest.

## Log lines

Set the logger with `WithLogger`. The message text is stable, so alert rules can match it, and a change to any message is a breaking change.

Every attribute added by `Exclusive` is an integer. `pending` is the new count when `Run` records a request, and the count read from the counter file otherwise. `capacity` is the queue capacity in effect, `cap` is the rerun cap, and `attempt` numbers the reruns from 1. When your log handler panics on either line logged just before the job is called, that job is not called.

| Message | Level | When |
| --- | --- | --- |
| `cycle lock busy; queued rerun request` | INFO | A `Run` call decided `OutcomeQueued` |
| `cycle lock busy; rerun already queued; discarding request` | INFO | A `Run` call decided `OutcomeDiscarded` |
| `cycle lock busy; skipping tick` | WARN | A `RunOrSkip` call decided `OutcomeSkipped` |
| `running queued cycle request` | INFO | The holder took a queued request and is about to call the job |
| `stale queued-run marker cleared at startup` | WARN | A call that just took the lock cleared a positive count and is about to call the job |
| `rerun cap reached; deferring queued demand` | WARN | The holder reached the rerun cap with requests still queued |
| `cycle gate closed; skipping run` | INFO | A call decided `OutcomeGated` |
| `cycle gate closed; deferring queued demand` | INFO | The holder had rerun budget left and found requests queued at a closed gate |

## Custom coalescing state

Use `SlotFile` to share your own coalescing payload across processes, when your state needs more than a count. `SlotFile` and `SlotFile.Mutate` say how a transaction locks the file, what your function gets, how your parser reads damaged bytes, the size limit and the errors. What the bytes mean, how concurrent requests merge and when a request counts as served are your policy.
