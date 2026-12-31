# Upgrading

This page lists, newest first, each change of scheduler that asks you to make an edit, and the edit. A section is named by its change, not by a release. To read the steps between the version you pin and the one you move to, run `git diff scheduler/<old tag>..scheduler/<new tag> -- scheduler/docs/migrating.md` in a clone of cplieger/go; a change not listed asks nothing of you.

## The message of a log line is a name

Each message was a sentence, or began with one. It is a name now, and what the sentence said beyond the name stands in the field `detail`. If a test, an alert or a log query of yours looks for an old message, look for the name. A test that wants an old message to be absent passes without proving anything, so change it too.

| Old message | Name |
| --- | --- |
| `interval clamped` | `scheduler.interval.clamped` |
| `interval is negative, using default` | `scheduler.interval.negative` |
| `cannot parse interval, using default` | `scheduler.interval.unreadable` |
| `rerun cap reached; deferring queued demand` | `scheduler.queue.capped` |
| `stale queued-run marker cleared at startup` | `scheduler.queue.cleared` |
| `cycle gate closed; deferring queued demand` | `scheduler.queue.gated` |
| `running queued cycle request` | `scheduler.queue.started` |
| `cycle lock busy; rerun already queued; discarding request` | `scheduler.run.discarded` |
| `cycle gate closed; skipping run` | `scheduler.run.gated` |
| `cycle lock busy; queued rerun request` | `scheduler.run.queued` |
| `cycle lock busy; skipping tick` | `scheduler.run.skipped` |
| `trigger connection closed without sending a request` | `trigger.connection.unused` |
| `ignoring unknown event` | `trigger.event.unknown` |
| `trigger event write failed (client gone?)` | `trigger.event.write_failed` |
| `trigger request rejected: undecodable` | `trigger.request.rejected` |
| `trigger request rejected` | `trigger.request.rejected` |
| `triggered run queued` | `trigger.run.queued` |
| `trigger socket accept failed` | `trigger.socket.accept_failed` |

A request that could not be read has `reason` set to `undecodable`. An interval that is no duration, or a negative one, is an ERROR line now, where it was a warning: the app runs at another pace than somebody asked for.

## Submit checks the daemon's user before it sends

`trigger.Submit` now dials with `ownersock.Dial` and the caller's effective uid. It sends the payload only after `SO_PEERCRED` shows that the socket's server runs as that uid, so a socket another user bound at the path receives nothing. The scheduler module now requires `ownersock`. Make these edits:

1. Run a trigger client as the daemon's user, as before. A client running as root against a daemon of another user, which used to fail with `ErrSend` or `ErrConnectionLost` once the daemon closed its connection, now fails with `ErrUnreachable` before it sends anything. Its cause matches `*ownersock.Error` with the code `admin_peer_refused`, and its message ends in ownersock's hint. Update a test or a monitor that expects the old class or text for that case.
2. Keep the socket path you passed for your own diagnostics. A `*net.OpError` that `errors.As` finds below a dial, read or write failure now has no `Addr` or `Source`, and a refused server has no `*net.OpError` at all. `errors.As` to `*ownersock.Error` gives a dial failure's code.
3. Keep the socket path at 107 bytes or less. A longer one now fails with `ErrUnreachable` before any dial, and its cause names the length and the limit, instead of a `*net.OpError` holding `EINVAL`.

## The executor is gone

`Executor`, its kinds, records, slots, batches and deadlines are gone, with the packages `memrecords` and `schedulertest` and the module `jobhttp`. No app used them: work that has to go on after a restart needs a list in the app's own database, in the same transaction as the app's own rows. `RunLoop`, `Stamp`, `TryLock`, `Exclusive`, `NewCommandRunner`, `trigger` and `admit` are unchanged.

1. Replace `TriggerOnly()` with the zero `Cadence{}`. `RunLoop` returns at once on it, as before.
2. Remove `Retry` from a `Cadence`. `RunLoop` never read it. Where a timer of your own used `Next` or `Anchor`, let `RunLoop` time it, or work out the instant yourself.
3. Read the cause of a `*scheduler.Error` with `errors.Is` or `errors.As`. The field `Class` is gone, and no file or command error set it.

## An Exclusive gate is a channel

`WithGate` now takes a channel, such as the shutdown context's `Done`, instead of a function. `WithGate` says what the channel must be, and [Counter file failures and panics](coordination.md#counter-file-failures-and-panics) says what a counter file failure does. A tick that waits for the counter file while the run in flight ends can now run instead of skipping. Make these edits:

1. Replace `WithGate(func() bool { return ctx.Err() == nil })` with `WithGate(ctx.Done())`.
2. If the old gate read other state, close a channel of your own when that state calls for a permanent stop. If the condition can reopen, check it before you call `Run` or `RunOrSkip`. To admit runs after a gate channel closed, build a new `Exclusive` with a new channel. A check inside the job comes after the start is decided, so a job that returns early still counts as a run.
3. Update your result handling to follow `Outcome`, including any branch for `OutcomeSkipped` or `OutcomeGated`.

## A trigger request is one line holding one JSON value

`trigger.Server` now reads the request line on its own and decodes exactly one JSON value from it. A line with more after the value, such as a second value or stray text, is refused as an undecodable request, where the server used to run the first value and ignore the rest. The 8 MiB cap now counts the whole line with its newline. A line with invalid UTF-8 is refused, where the server used to replace each bad byte. Make these edits:

1. A client that sends its request with `trigger.Submit` needs no change unless its payload encodes to exactly 8 MiB. `Submit` adds a newline, which now counts toward the cap, so keep the encoded payload under 8 MiB.
2. A client of your own that writes to the socket sends one JSON value in valid UTF-8 and a newline, and nothing else on that line. Without a newline, it closes its write side after the value. A client that does neither waits out the 30-second read deadline and its request is refused.

## SlotFile refuses a payload past 64 KiB and gives its function a copy

`SlotFile.Mutate` now hands its function its own copy of the bytes, so an edit made in place and returned is written. Before, that edit compared equal to the bytes read and was dropped. A payload holds at most 64 KiB: a file past the cap fails the read and a return past it fails the write, both with an `*Error` matching `syscall.EFBIG`, and the file stays as it was. Before, the read kept only the first 64 KiB of the file and the write stored the whole return. `ReadHolder` and `Stamp.Last` likewise answer unknown for a file longer than the line they write, where they used to parse its start. Make these edits:

1. Before upgrading, stop every process that uses a slot whose file is over 64 KiB, and rewrite that file in the payload format you move to.
2. Where your function can return more than 64 KiB, keep the payload under the cap, for example by storing the data in a file of its own and keeping its name in the slot.

## Errors answer no path

`scheduler.Error` and `trigger.Error` no longer have a `Path()` method. A `TryLock`, `SlotFile.Mutate` or `Stamp.Record` failure still wraps the operating system's error whole, so `errors.As` to the `*fs.PathError` reaches the path you passed. An `Exclusive` failure on its lock or queue file now names the file in its message, as in `scheduler: open lock file cycle.lock: no such file or directory`, and its cause is the errno alone: `errors.Is(err, fs.ErrNotExist)` and `errors.Is(err, syscall.ENOENT)` still match, and `errors.As` finds no `*fs.PathError`. A `trigger.Submit` failure still wraps the `*net.OpError`, whose address is the socket path you passed. Make these edits:

1. Replace each call to `Path()` on a `*scheduler.Error` or a `*trigger.Error` with the path you passed to the call that failed. For an `Exclusive`, that is `filepath.Join(dir, scheduler.ExclusiveLockName)` or `filepath.Join(dir, scheduler.ExclusiveQueueName)`.
2. Change a test that matches an `Exclusive` file error's whole text to the new text, which names the file after the operation.
3. Where you match a `Command.Start` failure with `errors.As` to an `*fs.PathError`, match `errors.Is` against the errno or `fs.ErrNotExist` instead. `Start` now answers an `*Error` with the operation `start command` whose cause is the errno, since the path `os/exec` found through `PATH` is not one you passed. A command not found still matches `exec.ErrNotFound` with `errors.Is`, one found only through a relative `PATH` entry still matches `exec.ErrDot`, and the context's own end is still its error.

## Errno reasons read Go's own text and panic stacks list base names

The operating system's reason in an `*Error` message, a `*trigger.Error` message and a log line's `reason` is now Go's own text for the errno, read through `slogx.Reason`. On Linux, every errno scheduler named before reads the same. An errno it did not name read `operating system error` and now reads Go's text: `no such device or address` for ENXIO, for example, and `errno N` with N in decimal for a number Go has no name for either.

On other systems some named errnos now read the system's own wording in place of the Linux text. On macOS, ETIMEDOUT reads `operation timed out`, EBUSY `resource busy`, EDQUOT `disc quota exceeded`, ENODEV `operation not supported by device`, EXDEV `cross-device link`, ENOTCONN `socket is not connected` and EOPNOTSUPP `operation not supported on socket`. On FreeBSD, OpenBSD, NetBSD and DragonFly BSD, EBUSY reads `device busy`, and ENODEV, EXDEV and ENOTCONN read as on macOS. ETIMEDOUT reads `operation timed out` there except on NetBSD, and EDQUOT reads `disc quota exceeded` except on OpenBSD. ENOTSUP reads `not supported` on OpenBSD and NetBSD. For trigger on Windows, ENOENT and ENOTDIR read the system's message, and a number Go has no name for reads `winapi error #N`.

The `stack` attribute of the `job panicked` line, from slogx v1.2.0-dev.6's `PanicAttrs`, is now one `function file:line` line per frame. The file is its base name only, and frames of the Go runtime are left out.

Make these edits:

1. Change a log query, alert or test that matches `operating system error` to match the errno's own text, or `errno N`, N being the number in decimal. On macOS, a BSD or Windows, also change one that matches the old Linux text of an errno listed above to match its new text.
2. Change a log query that matches a directory prefix in `stack` to match the file's base name.

## CommandRunner returns a Command that stops its process group

`CommandRunner` now returns a `*scheduler.Command` in place of an `*exec.Cmd`. The child always leads its own process group, and the `Command` stops that whole group, SIGTERM then SIGKILL after the grace, when the context ends and again after the child exits. Make these edits in order:

1. Change `*exec.Cmd` to `*scheduler.Command` in every signature and test fake that holds a `CommandRunner`'s result. A fake builds its `Command` with `scheduler.NewCommandRunner(scheduler.DefaultGrace)(ctx, name, args...)` in place of `exec.CommandContext`. Delete a test that reads or sets `SysProcAttr`, `Cancel`, `WaitDelay` or `Process`, since `Command` has none of them; scheduler's own tests cover the group start, the cancel and the stop after exit.
2. Replace an `.Output()` call with a `bytes.Buffer` set as `Stdout` and a `Run`, and `cmd.ProcessState.ExitCode()` with `cmd.ExitCode()`. `Command` keeps only `Stdin`, `Stdout`, `Stderr` and `Env`, with `Start`, `Wait`, `Run` and `ExitCode`.
3. Delete the parts of a wrapper that set `SysProcAttr.Setpgid` or replace `Cancel` with a signal to the process group, and any group stop of your own after `Wait`. The `Command` does both. Keep the rest of the wrapper, such as setting `Stdout` and `Stderr`.
4. Read a timeout from `Wait`'s error with `errors.Is(err, context.DeadlineExceeded)` instead of reading `ctx.Err()` after `Wait`. A helper that runs the command and returns only its output or exit code now also returns `Wait`'s error, so its callers can read it. `Wait`'s error is the one [`exec.Cmd.Wait`](https://pkg.go.dev/os/exec#Cmd.Wait) returns for the child and its copied streams. The context's error is joined to it only when the context's SIGTERM reached a live group. A context that ends while `Wait` stops leftovers of a child that exited in time is not in it.
5. Budget a run's shutdown for two graces after the child's exit or the context's SIGTERM. The one exception is a copy inside your own reader or writer. `Wait` waits until a `Read` from a copied `Stdin` or a `Write` to a copied `Stdout` or `Stderr` returns.
6. Treat an error matching `scheduler.ErrGroupSurvived` as a process group that outlived its SIGKILL. It matches whatever ended the child, a clean exit, a failed exit or a cancel, so check it before you classify the exit. `errors.Unwrap` on it returns the error it wraps, the one step 4 describes, nil when there is none, so you can still classify the exit.

## A job panic logs stack in place of frames

The executor's `job panicked` ERROR line now carries `slogx.PanicAttrs`'s attributes in place of `frames`: `panic_type`, the panic value's Go type, and `stack`, one string with a function name and a file position per frame. The file position is the full source path a build records, so build with `-trimpath` where the build machine's paths must not reach a log. Make this edit:

1. Change a log query or alert that reads `frames` on `job panicked` to read `stack`.

## Observer callbacks run asynchronously and in order

`Observer.Transition` and `Observer.SlotWait` now run on one goroutine `Run` starts, in the order the transitions and waits happened, and `Run` returns once each has run. A panic in either ends the process instead of reaching the call that caused the transition. Make this edit:

1. Do not assume an observer has seen a transition when the call that caused it returns: `Start` can answer before the job's `queued` transition is observed. Read the record or `Live()` for the state at that moment, and wait on the observed transition where you must know the observer has it.

## History takes a list of kinds and binds cursors to the set

`Records.History` now reads a set of kinds, so one page and one exact total can span several kinds. Make these edits in order:

1. Change each `History(ctx, kind, page)` call to `History(ctx, []scheduler.Kind{kind}, page)`, and each `History(ctx, "", page)` to `History(ctx, nil, page)`. Where `kind` is a variable that may be `""`, pass `nil` when it is: an empty or nil list means every kind, and `""` inside a list is not a kind, so it matches no record.
2. In a `Records` implementation, take `kinds []scheduler.Kind`. Count `Total` exactly over the set, leave the caller's `kinds` slice unmodified, and bind a cursor to the set, not to its spelling: the order of `kinds` and a repeated kind must not change the answer, and a cursor sent with another set must answer an error matching `ErrCursorInvalid`. `schedulertest.Records` now checks all of this.

## RunLoop takes a Cadence, and Start refuses a reused key and waits for Run

`RunLoop` now runs on a `Cadence`, the value `Executor.Schedule` takes, counted from the end of the last run that counts, and `Stamp.LastRun` answers that end. `Start` answers a key a stored job holds for another request with `ErrKeyMismatch`, and a start whose answer depends on the stored records waits until `Run` has read them. Make these edits in order:

1. Replace `LoopOptions.Interval: d` with `Cadence: scheduler.Scheduled(d)`, so a `ParseInterval` result passes `Cadence: scheduler.Scheduled(sched.Interval)`. `Scheduled` raises an interval under 1 second to 1 second, where `RunLoop` returned at once on an `Interval` that was not positive, so a loop that relied on that passes `scheduler.TriggerOnly()` or is not started.
2. Replace `FireOnStart: true` with no `Last`. A zero `Last` runs the job at once.
3. Replace `FirstDelay: stamp.Remaining(iv, now, p)`, with its `FireOnStart: stamp.Due(iv, now, p)`, with `Last: stamp.LastRun(p)`.
4. A loop that set neither `FireOnStart` nor `FirstDelay` waited one interval before its first run. Pass `Last: time.Now()` to keep that wait, since a loop with no `Last` now runs at start.
5. Replace any other call of `Stamp.Due` or `Stamp.Remaining` with `Stamp.LastRun(policy)`. It answers when the last run that qualifies under `policy` ended, zero when none does, and the current time for a record dated after it, so such a record still costs at most one cadence. With `last := stamp.LastRun(p)` and a positive `iv`, `Due(iv, now, p)` is `last.IsZero() || now.Sub(last) >= iv`, and `Remaining(iv, now, p)` is zero for a zero `last`, else `iv - now.Sub(last)` floored at zero.
6. `Jitter` now spreads the first wait of an interval loop too, where `FirstDelay` was not jittered. Set `Jitter: 0` where the first run must come exactly one interval after `Last`.
7. Answer `ErrKeyMismatch` as `idempotency_key_reused`, which httpwire's catalog sends as 422. `Start` answers it, writing and running nothing, to a keyed start whose key a stored job holds under another `Fingerprint`; it used to answer that job as a replay. Drop any fingerprint comparison of your own after a `Replayed` answer.
8. In a `Records` implementation, `Insert` and `ByKey` answer the record that holds the key whatever its `Fingerprint`, since the executor compares it. `schedulertest.Records` now checks this, so a store that refused a held key under another fingerprint answers the held record instead.
9. Call `Run` before or beside the first `Start` of a kind with `Fresh` or `Kept`. Such a start now waits until the executor has read `Records.LastEnds`, at `Run`'s start or at the end of a hold, so a `Start` made before `Run` on the same goroutine waits until its context ends. Give each such `Start` a context that ends, bounded by its request's deadline.
10. Answer the `ErrStoreUnavailable` such a `Start` returns while that read fails as you answer a failed record write, `store_unavailable`. It comes at once, with nothing written, until one of the read's retries answers.

Two further changes ask for no edit. `Run` dispatches no job of any kind admitted before that read answers, so a job started before `Run` runs only after the read. And `Daily(hour, minute, loc)` is new, a cadence at a wall-clock time in `loc` for both `Schedule` and `RunLoop`: its `==` compares the location pointer, and each `time.LoadLocation` call answers a new one, so load each zone once, or a `Schedule` with another copy of the zone counts as a cadence change.

## The module moves to scheduler/v3 and its errors carry no path

These are the edits to move from scheduler/v2. Work through the whole list before you move. The release notes name the steps that stop a build, and the rest change the shape of log lines and what a call answers.

1. The module path is now `github.com/cplieger/go/scheduler/v3`. Run `go get github.com/cplieger/go/scheduler/v3@latest`, then change every import from `/v2` to `/v3`, the `trigger` and `schedulertest` packages included. The module stays in the same directory of the repository, so no other path changes.
2. `WithRedactedValue` is removed with no replacement. Delete every call, whether it passed `true` or `false`. The option defaulted to `false` in `scheduler/v2.0.0`, so that release echoed the raw interval value in its fallback warning by default, not only for a caller who asked for it. `ParseInterval` warnings never log the supplied value now, the clamp warning included, which names the field and the bound it applied. Your warning lines change shape even if you never called the option.
3. A `TryLock`, `SlotFile.Mutate`, `Stamp.Record` or `Exclusive` run that fails on a file operation returns an `*Error`. Its message names the operation and the operating system's reason, never the file's path. Read the path with `Error.Path()`, until the change "Errors answer no path" removes it. It is a method because a field would render itself in a JSON log record. `errors.Is` and `errors.As` still reach the cause.
4. A `trigger.Submit` that fails on the socket transport returns a `*trigger.Error` whose message names no socket path. `errors.Is` against `ErrUnreachable`, `ErrSend` and `ErrConnectionLost` still matches, and `Error.Path()` answers the socket path, until the change "Errors answer no path" removes it. It is a method because a field would render itself in a JSON log record.
5. When a run panics under `trigger.Execute`, `Execute` now panics with a `*trigger.PanicError` whose message is fixed. A caller that recovers reads the run's own panic value with `PanicError.Value()`. It is a method because a field would render itself in a JSON log record.
6. The executor's `job panicked` ERROR line no longer carries the panic value or the raw stack. It carries the job's id and a `frames` attribute, one entry per frame. Each entry holds a function name, a file name and a line number. Frame argument words are gone, because a numeric credential passed to a helper appeared there in hexadecimal.
7. `Exclusive`'s log lines no longer carry `dir`. Tell instances apart with `slog.With` on the logger you inject.
8. The trigger server's undecodable-request warning no longer carries `error`, and its accept-failure and event-write lines carry `reason` in place of `error`. Update any log query on those attributes.
9. No line the executor writes carries `kind` or `scope` any more. A log query on either attribute stops matching, so label the logger you pass in `Config.Logger` instead. The three scheduled-deadline lines name no scope at all, because they never carried a job id either.
10. The store-failure lines carry `reason` in place of `err`. This covers `job end not recorded`, `job record not written`, `scheduled job not started` and both `last job ends not read` lines. The reason is a fixed phrase the library classified from the cause, so a store error's own text, which can name a path, no longer reaches a line.
11. The trigger client's `ignoring unknown event` DEBUG line no longer carries `event`. The daemon chooses that string, so the line now reports only that an event was ignored.
12. The trigger server's `trigger request rejected` warning carries a fixed `reason`, either `queue full` or `shutting down`, in place of the rejected error's text. Set `OnRejected` to log the rejection in your own words.
13. `Exclusive.Run` and `RunOrSkip` return the error your job returned, with no text of the library's added to it. When a rerun or a queue fault adds an error, the call returns an `errors.Join` of all of them, so read the result with `errors.Is` or `errors.As` instead of matching its message.
14. `trigger.Submit` returns `ctx.Err()` itself when the context is cancelled, not an `*Error`. Test for `context.Canceled` and `context.DeadlineExceeded` to tell a cancellation from a transport failure. A bare `ctx.Err()` matches none of `ErrUnreachable`, `ErrSend` and `ErrConnectionLost`, so the order of those checks changes no answer.
15. The `Result.Reason` a panicking run sends the waiting client is now `job panicked`, the `trigger.PanickedReason` constant. `scheduler/v2.0.0` sent `panic: <value>` there. A client that matched that prefix, or read the panic value out of the reason, stops working. The value no longer travels the wire.
16. `Records.History` now takes one `Page` and answers one `List`. The old method took a cursor string and a count, and answered a slice, the next page's cursor and an error. The new signature is `History(ctx, kind, Page) (List[Record], error)`. `Page` holds `Cursor`, `Limit` and `Backward`, so a caller can page backward as well as forward. `List` holds `NextCursor`, `PrevCursor`, `Items`, `Offset` and `Total`. `Total` is the exact count of records matching the query at that read, and a store that cannot count exactly does not satisfy `Records`. A `Limit` below 1 is now an error, where the old method answered an empty last page. When a store refuses a cursor you still hold, restart paging from the first page. A page is a privileged storage result: each item carries the job's payload, owner, idempotency key, reasons and facts, so nothing JSON-encodes `List.Items` as it stands. An HTTP adapter projects an allowlist of display fields instead, and seals each cursor before it encodes the page.
17. `scheduler.ErrCursorInvalid` is new. `History` answers an error matching it for a cursor it cannot use, whether that cursor is stale, was handed out for another kind or direction, or is malformed. Match it with `errors.Is`. The three causes are one error on purpose, so a store adds no second sentinel to tell them apart, and a caller holding a bad cursor starts again from the first page. `memrecords` answers the sentinel itself, and wrapping it with one `%w` keeps `errors.Is` matching. If you implement `Records` and your own position error has to match as well, return fixed `Error()` text and expose both errors through `Unwrap() []error`. `errors.Join` and a message built from two `%w` verbs both render the backend cause, which can publish the rejected cursor. No release before this one carried the name, so no call you have today changes.
18. `memrecords` is now public, at `github.com/cplieger/go/scheduler/v3/memrecords`. It was `scheduler/internal/memrecords`, which only a package whose import path starts with `github.com/cplieger/go/scheduler`, a nested module under that path included, could import, so nothing you have today changes. It is a `scheduler.Records` held in memory with no durability, and it loses every record when the process exits. Use it for an app whose history does not need to survive a restart, and a durable store otherwise. Its own `ErrCursor` is gone, and `History` answers `ErrCursorInvalid` in its place. It has no prune operation, so an ended job's payload stays in memory until the process exits, and a store whose `Capacity(n)` is full refuses new work for as long as it stays full.
19. A start of a scope whose job is running now joins that job, whatever its trigger and however long ago the job started: `Start` answers the running job with `Joined` set and writes no record. `scheduler/v2.0.0` queued one follow-up job behind it for a person's start outside the kind's `Fresh` window. An app that relied on that follow-up loses it; treat `Joined` as "you got an existing job" and decide in the app whether that is a refusal, a retry later or a screen refresh. If an app needs the follow-up again, it returns as an explicit option on the kind. `KindSpec.Fresh` now only refuses a start after a recent end, with `*RecentError`. A keyed start is answered in this order: the stored job its `Key` names (`Replayed`), then a queued or running job of its scope (`Joined`), then a new job. A `Hold(all)` or a shutdown answers `ErrQueueFull` before the key is read. A key a stored record still holds always wins, so a resend of a start whose job ended still answers that job while another job of the scope runs; a kind with `Kept` 0 stores no key, so its resend after the end joins as an unkeyed start does.
20. `Executor.Cancel` answers `stopping` true only while the job still has to return. A repeat cancel of a job that already ended cancelled answers `(false, nil)`, where `scheduler/v2.0.0` answered as the first cancel did. Drop any re-read of `Live()` you used to correct the answer.
21. `Started` carries `Record`, a copy of the answered job's record, and `Replayed`, set when the request's own `Key` answered its stored job (`Joined` is set then too, as for any join). Read the started job from `Started.Record` instead of calling `Records.Get` after `Start`. `Started` holds a `Record`, so it is no longer comparable with `==`: compare its fields.
22. `Executor.Kind(k)` answers a copy of the spec the executor registered for `k`, false for a kind it was not configured with, and `Executor.Records()` answers the configured store, nil for none. Read a kind's `Kept` or the store from the executor instead of a copy passed beside it.
23. `Started.JoinUntil` is set on a join of an ended job, a proposing kind's held proposal: the instant that join stops, the later of the proposal's expiry and the scope's `Fresh` window. It is zero for a live job, a new job and a replay. Derive a retry time from it instead of from `EndedAt` plus `Fresh`.
