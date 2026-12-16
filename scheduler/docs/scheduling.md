# Scheduling a job

This page covers how scheduler reads an interval setting, runs the job loop, keeps a schedule across restarts and stops subprocesses. It is for developers wiring the library into a job runner's `main`.

## Interval values

`ParseInterval` reads a raw `*_INTERVAL` value and returns a `Schedule` with a cadence and a `Mode`. Leading and trailing spaces are ignored.

| Raw value | Result |
| --- | --- |
| `"30m"`, `"1h30m"` (positive Go duration) | `ModeBuiltin` at that cadence, clamped by `WithBounds` |
| `""` (unset) | `ModeBuiltin` at the default cadence |
| `"off"`, `"disabled"` (case-insensitive across ASCII letters only) | `ModeExternal` |
| `"0"`, `"0s"` (zero) | `ModeExternal`, or `ModeOnce` with `WithZeroAsOnce(true)` |
| `"-1h"` (negative) | `ModeBuiltin` at the default, with a warning for a likely typo |
| `"banana"` (unparseable) | `ModeBuiltin` at the default, with a warning |

The default must be positive, and `ParseInterval` panics otherwise. A `ModeBuiltin` result therefore always carries a positive interval that is safe to pass to `time.NewTicker`.

## Interval options

- `WithZeroAsOnce(true)` makes a zero duration select `ModeOnce`. `false` keeps the default, `ModeExternal`.
- `WithBounds(low, high)` clamps a positive cadence and logs a warning when it changes the value. A non-positive bound is ignored, so `WithBounds(time.Minute, 0)` sets only a floor. Bounds given in the wrong order are swapped.
- `WithName(env)` names the variable in warnings. It defaults to `interval`.
- `WithIntervalLogger(l)` sends warnings to a specific logger instead of `slog.Default()`.

When a bool option is passed more than once, the last one wins.

No `ParseInterval` warning renders the value it was given. The interval field can be fed by config expansion that holds secrets, and a typo there places an expanded secret in the field. A warning names the field and the default it applied instead, and the clamp warning names the field and the bound it applied.

## The run loop

`RunLoop` covers `ModeBuiltin`. For `ModeOnce`, call the job directly. For `ModeExternal`, wait on `ctx.Done()` while runs come from outside.

`RunLoop` runs one job at a time, so two runs never overlap in one process. It returns once the context is cancelled and the running job has returned, so its return means the drain is complete. A panic in a job is not recovered and ends the process. The job is a `func(context.Context)` and returns nothing, so it reports its own result, for example by setting its health verdict or writing a log line.

`LoopOptions` has four fields:

- `Cadence` times the runs: `scheduler.Scheduled(every)` on an interval, or `scheduler.Daily(hour, minute, loc)` each day at that wall-clock time in `loc`, the same values `Executor.Schedule` takes. `RunLoop` returns at once on `TriggerOnly()`, the zero value. A cadence's `Retry` has no effect here, because the job reports no result.
- `Last` is when the last run that counts ended. `RunLoop` runs the job at once when the cadence's next instant after `Last` has passed, and a zero `Last` has always passed, so a loop with no `Last` runs at start. Otherwise it waits for that instant: `Last: time.Now()` waits for the cadence's next instant after now, about one interval or the next `Daily` time. Each later run comes at the cadence's next instant after the previous run ended, so a long run pushes an interval loop back, never a `Daily` one.
- `Jitter` spreads each wait of an interval cadence, the first included, across plus or minus that fraction of the interval, so instances that restart together do not all reach a shared upstream at once. `0.10` spreads waits by 10 percent, and `0` turns jitter off. A `Daily` cadence is never jittered.
- `Scheduled`, when set, is called each time the loop arms its timer, with the time the job will run, for example to export a "next run" gauge. It runs on the loop's goroutine after the timer is armed, so a `Scheduled` still running at the fire time delays that run but not the next fire time.

`JitteredDelay(interval, fraction)` is the jitter calculation on its own, for code and tests that need the same spread.

For a timer of your own on a `Cadence`, `Cadence.Next(from, done, jitter)` computes the next wake with the executor's arithmetic. Pass `done` true for a startup or settings-change base, and false after an end whose work was not done, which takes the `Retry` wait. A `TriggerOnly` cadence has no wake, so arm a timer only when `Every` reports one. For a deadline, add your lease to `Cadence.Anchor(at)`, the instant it counts from.

## Restart-aware startup runs

A loop with no `Last` runs the job as soon as the container starts. A container that is recreated often, such as one that tracks a fast-moving upstream image, then repeats work the previous container finished minutes earlier. `Stamp` records when a scheduled run last completed, in a file on a persisted volume, and `LastRun` answers that time for `LoopOptions.Last`, so the startup run happens only when it is due and later runs keep the previous container's schedule:

```go
stamp := scheduler.NewStamp("/data/.myjob-last-run")

scheduler.RunLoop(ctx, runPass, scheduler.LoopOptions{
	Cadence: scheduler.Scheduled(sched.Interval),
	// A run 30 minutes old on a 1h interval means the next run comes in 30
	// minutes; no qualifying run means a run at once.
	Last: stamp.LastRun(scheduler.RetryFailed),
})
```

Your job records each completed scheduled pass and its result with `stamp.Record(ok)`. You decide which runs count, and a manually triggered, scoped run usually does not. `Record` has a single writer by contract and takes no lock. The `FailurePolicy` argument says what a failed last run means:

- `RetryFailed` means only a successful run counts. A restart after a failure runs again at once, so an operator who fixes a bad setting and recreates the container gets immediate feedback.
- `CountFailed` means any completed run counts, and the next due instant retries. Use it for jobs whose failed passes are expensive enough that a restart must not repeat them early.

`LastRun` answers the zero time when no run qualifies, and a missing, torn or unreadable record qualifies under neither policy, so a damaged file costs one extra startup run and never a skipped schedule. Without a persisted volume, the file is lost on every recreate, and every recreated container runs the job at start. A record dated after now, from a restored volume or a stepped clock, answers now, so it delays the schedule by at most one cadence.

`LastRun` panics on a `FailurePolicy` other than these two. Keep the stamp file where untrusted local users cannot write, because it is created following symlinks.

## Subprocesses

`NewCommandRunner(grace)` returns a `CommandRunner` that builds a `*Command` for a context and an argument vector. Set `Stdin`, `Stdout`, `Stderr` and `Env` on it as you would on an `exec.Cmd`, then call `Run`, or `Start` and `Wait`, and read the exit code with `ExitCode`. A non-positive grace uses `DefaultGrace`, which is 5 seconds. A `Start` that fails answers an `*Error` whose message and cause name no path: the cause is the errno, or os/exec's `*exec.Error`, which `errors.Is` matches to `exec.ErrNotFound` for a command not found and to `exec.ErrDot` for one found only through a relative `PATH` entry. The context's own end is answered as it is.

The child always starts in its own process group, so a signal sent to your process's group does not reach it. Every process it forks, as a package manager or a shell pipeline does, is in the child's group unless it starts a session or group of its own, which neither stop reaches. When the context ends while the child runs, the whole group gets SIGTERM, and SIGKILL once `grace` has passed.

After the child exits, `Wait` stops whatever is left in the group the same way: SIGTERM, then SIGKILL after `grace`, counted from the cancel's SIGTERM when there was one. `Wait` returns once the group is gone, or one more `grace` after the SIGKILL.

A group that is already gone when it is signalled is not an error. The stop costs nothing when the child leaves no process behind, up to one `grace` for a leftover that ignores SIGTERM, and up to two for a group that never empties. So `Wait` returns within two graces of the child's exit or of the context's SIGTERM. The one exception is a copy inside your own reader or writer. `Wait` waits until a `Read` from a copied `Stdin` or a `Write` to a copied `Stdout` or `Stderr` returns.

`Wait`'s error is the one [`exec.Cmd.Wait`](https://pkg.go.dev/os/exec#Cmd.Wait) returns for the child and its copied streams, with two additions. The first is the context's error, joined to it only when the context's SIGTERM reached a live group, so `errors.Is(err, context.DeadlineExceeded)` matches then. A deadline that passes while `Wait` stops the leftovers of a child that exited in time is not in the error, and leftovers that die are not an error.

The second is `ErrGroupSurvived`. A group can still be there one `grace` after its SIGKILL, as with a member your user cannot signal or a zombie no one reaps. `Wait` then wraps its error in one that matches `ErrGroupSurvived`, whatever ended the child. `errors.Unwrap` on it returns the error it wraps, nil when there is none, so you can still classify the exit.

The `Command` copies any `Stdin`, `Stdout` or `Stderr` that is not an `*os.File` through a pipe, as `exec.Cmd` does. `Wait` stops the group before it waits for those copies, so a leftover in the group that held a pipe costs no extra time.

A copy can still be running after the stop. A process the stop did not end, one that left the group or a member that survived the stop, can hold its pipe. Or your reader or writer can still be in a `Read` or `Write`. `Wait` then waits up to one `grace` for the copies, inside the same two-grace bound, closes the pipes and drops what was left in them. It reports that copy as `exec.Cmd.Wait` reports one still running when its `WaitDelay` ends, for example with `exec.ErrWaitDelay` after a clean exit.

Pass an `*os.File` such as `os.Stdout` where the child starts a long-lived process outside its group, such as a daemon. The runner needs process groups, which every system the package builds on has, so the package does not build on Windows.
