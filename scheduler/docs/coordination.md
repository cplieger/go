# Overlap guard and run coalescing

This page covers how scheduler stops two runs of one job from overlapping when they start from different processes, such as the daemon's timer and a `docker exec` trigger. It is for developers whose job can start from more than one entry point.

## The overlap guard

`TryLock(path)` takes a non-blocking `flock(2)` lock on a file, creating the file when it is absent, and `Unlock` releases it. The lock serializes runs within one process, such as a startup run racing a tick, and across processes, such as a `docker exec` trigger racing the loop. When another holder owns the lock, `TryLock` returns `ok == false` with no error.

Each acquisition writes the current time into the file. `ReadHolder(path)` reads it back, so a contender can report how long the current holder has held the lock. That value is for logs only and never affects locking.

Put the lock file where untrusted local users cannot write, such as a container-private directory, never a shared host `/tmp`. The file is opened following symlinks, so a planted symlink would be overwritten.

With `TryLock` alone, a trigger that arrives mid-run is refused. `Exclusive` can queue it as a rerun instead.

## Run coalescing across processes

`Exclusive` runs at most one cycle at a time per app instance, across every entry point. Entry points include the daemon's tick and a subcommand that an operator or an external scheduler runs with `docker exec`.

A `Run` call that finds the cycle lock busy does not wait for the run. It records a rerun request in a counter file, waiting only for that file's short lock, and returns `OutcomeQueued`. With the queue full, it records nothing and returns `OutcomeDiscarded`. A `RunOrSkip` call that finds the lock busy skips instead.

After each run, the holder checks the counter file. It takes one recorded request and runs the job again, unless a deferral rule below stops it. The next call that takes the lock covers requests that earlier runs left, all with one run. A request and the holder's check take the counter file's lock in turn. So while that file works, a request recorded during a run is seen by one of the holder's checks, and a request that comes after the last check finds the lock free.

The queue holds 1 request by default, set with `WithQueueCapacity`. Requests beyond it are discarded, because a queued request already asks for a rerun that starts after they arrived.

`Run` is queue mode, for callers whose request must be met by a run that starts after it arrives. `RunOrSkip` is skip mode, for timer ticks. When it finds the lock busy, it logs a warning and skips the tick, because the next tick brings fresh results.

```go
ex := scheduler.NewExclusive("/config", scheduler.WithLogger(logger))

// Daemon: RunLoop ticks use skip mode. A busy lock means the job is already
// running, and the next tick provides freshness, so never queue a tick.
scheduler.RunLoop(ctx, func(ctx context.Context) {
	_, _ = ex.RunOrSkip(func() error { return runCycle(ctx) })
}, scheduler.LoopOptions{Cadence: scheduler.Scheduled(sched.Interval)})

// Poll subcommand, run by an operator or an external scheduler, uses queue
// mode: the request must be met by a run that starts after it arrived.
outcome, err := ex.Run(func() error { return runCycle(ctx) })
switch outcome {
case scheduler.OutcomeQueued, scheduler.OutcomeDiscarded:
	os.Exit(0) // recorded, or covered by a request already queued
default:
	if err != nil {
		os.Exit(1)
	}
}
```

`OutcomeQueued` and `OutcomeDiscarded` are success for the requesting process, so it can log and exit 0. Check the error before the outcome. The `Outcome` documentation says what each outcome means beside an error. The error can be a join, so match it with `errors.As` and `errors.Is`.

A lock, queue or slot file failure is an `*Error`. Its message names the operation and the operating system's reason, never the file's path, and `errors.Is(err, fs.ErrNotExist)` still matches the cause. A `TryLock`, `SlotFile.Mutate` or `Stamp.Record` failure keeps the `*fs.PathError` whole, for `errors.As`, since its path is the one you passed. An `Exclusive` failure names its file, `cycle.lock` or `cycle.queued`, in the operation and keeps only the errno, since Exclusive built that path itself.

The lock is a `flock(2)` on `cycle.lock` in the directory, so the kernel releases it when the holding process dies, and a crashed run never blocks the scheduler. `Pending` reports the queued request count, and `ReadHolder` on `ExclusiveLockName` reports when the current holder took the lock.

The directory must exist. Both files stay in it for good, because deleting a locked file would let a second opener lock a different file. The same symlink caution as `TryLock` applies to the directory.

## Counter file failures and panics

`Exclusive` records each decision in `cycle.queued` while that file works. A call that meets a failure of that file returns the file's `*Error` beside its outcome. This is what each failure and each panic does:

- When the file cannot be opened, locked or read, the call decides on the cycle lock alone. If it takes the lock, it reads the gate there, then runs the job or returns `OutcomeGated`. If the lock is busy, `RunOrSkip` returns `OutcomeSkipped`, and `Run` returns `OutcomeNone` because it cannot record the request.
- When the write after a decision fails, the decision stands. A call that took the lock runs the job, and the requests it meant to clear can stay in the file. A request decided as queued returns `OutcomeNone`, because it may not be recorded.
- When the holder's check after a run fails, the holder stops and releases the lock, and requests in the file stay there. When the write that takes a rerun fails, that rerun does not start, and the holder first tries to put one request back.
- A panic in the job releases the lock before it reaches your code, and requests not yet taken stay in the file. A panic in your log handler after a start was decided, before its job is called, also releases the lock, and the holder first tries to put one request back.
- A restore that fails can lose that request. A crash or a failed write can tear the file, and torn content reads as no requests.

Nothing starts a run for requests left in the file. The next call that takes the lock and clears the file covers them with one run, and logs `stale queued-run marker cleared at startup`.

## Deferral rules

Three rules are deliberate. A request a rule defers stays in the counter file for the next call that takes the lock. Nothing schedules that call, so with the gate closed or no more calls, the request stays queued.

- A failed run does not stop queued demand. The holder takes the next request whether the job succeeded or failed, up to the rerun cap below.
- `WithGate(done)` puts your shutdown signal, usually the shutdown context's `Done`, in front of every run start. A closed gate makes a call that takes the cycle lock return `OutcomeGated` without adding a request, and makes a holder leave its queued requests queued. A busy call still queues or skips. The `WithGate` documentation says how to close the gate and what a close does to a start already decided.
- One holder runs at most 8 queued reruns per acquisition. Past that cap it stops and defers the rest, so a constant stream of triggers cannot hold one runner forever.

## Log lines

`WithLogger` sets the `*slog.Logger` an `Exclusive` reports to, and a nil logger falls back to `slog.Default()`. The message text is stable, so alert rules can match it, and a change to any message is a breaking change. Every attribute is an integer. `pending` is a count read from the counter file, `capacity` is the queue capacity in effect, `cap` is the rerun cap of 8, and `attempt` numbers the reruns from 1. The stale marker line and the queued rerun line come just before the job is called, so a panic in your log handler can leave one with no run after it.

| Message | Level | When |
| --- | --- | --- |
| `cycle lock busy; queued rerun request` | INFO | `Run` recorded a request behind a run in flight |
| `cycle lock busy; rerun already queued; discarding request` | INFO | `Run` found the queue full and discarded the request |
| `cycle lock busy; skipping tick` | WARN | `RunOrSkip` found a run in flight |
| `running queued cycle request` | INFO | A holder starts a queued rerun |
| `stale queued-run marker cleared at startup` | WARN | A call that just took the lock cleared requests that earlier runs left, and its run covers them |
| `rerun cap reached; deferring queued demand` | WARN | A holder ran 8 reruns and left the rest queued |
| `cycle gate closed; skipping run` | INFO | The gate was closed when a run was about to start |
| `cycle gate closed; deferring queued demand` | INFO | The gate closed with requests still queued |

## Custom coalescing state

The counter under the queue is exported as `SlotFile`. It stores one payload of bytes, shared across processes through one file, and changes it by read-modify-write transactions under a short exclusive `flock` on the file itself. Build on it when your coalescing state needs more than a count.

`SlotFile` owns only the transaction. It creates the file on first use, takes a blocking lock, skips the write when the bytes are unchanged and never deletes a live slot. Your function gets its own copy of the bytes, so it may edit them in place and return them. A payload holds at most 64 KiB: a larger file or a larger return fails the transaction with an `*Error` matching `syscall.EFBIG`, with no `*fs.PathError` behind it, and leaves the file's bytes as they were. A first use that fails this way still leaves the new empty file. What the bytes mean, how concurrent requests merge and when a request counts as served are your policy. Your parser must read torn or unreadable bytes as the zero value, because a crash mid-write can tear the slot.
