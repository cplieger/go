# Job admission queue

This page covers the `admit` package, an in-memory queue for an app that runs its own jobs. It is for developers who need a job held back while they write the state the job will read.

## How it works

A job moves through three calls:

1. `Reserve` reserves the job. It counts toward `MaxQueued` unless `Exempt` marks it, and `Config.Coalesce` can join a later job to it, but `Take`, `Wait` and `Cancel` do not see it, and nothing runs it.
2. The app commits what the job reads, such as a manifest entry or a database row.
3. `Publish` makes the job runnable, or `Release` drops it without trace when the commit failed.

`Enqueue` is `Reserve` and `Publish` in one call, for a job with nothing to commit first.

A published job then runs in one of two ways:

- `Run` is the queue's own worker. It runs each job with `Config.Run`, one at a time, in reservation order. A job published after an earlier reservation waits behind it, so no job runs on state an earlier job has not committed yet. [Running jobs with Run](#running-jobs-with-run) covers its timeout and shutdown.
- `Take` is for an app that orders the queue itself. It marks the job running and hands over its context. The `done` function it returns ends the job: `Cancelled` when `Cancel` came first, else `Failed` with the body's error, or `Done`. An app may hold several taken jobs at once. A queue with `Config.Run` refuses `Take`.

The payload is a type parameter, and the queue never logs it or puts it in an error message the queue creates. A body's own error, and one passed to `Take`'s `done`, is kept as it came. A callback's panic value can hold the payload too: `Run` hands that value back only through `PanicError.Value()`, as the app's own data. Nothing is stored. After a restart, the queue starts empty, and the app's own durable state decides what to queue again.

## Joining a queued job

`Config.Coalesce` decides whether an arriving job joins a job already queued, instead of queueing a second one. It is asked only about queued jobs, never a running one, and its `reserved` argument says whether the queued job is still unpublished.

- A join of a published job answers that job's id with `joined` true.
- A join of a reserved job answers that job's id with a `wait` channel. The channel closes when that job is published or released, and the caller then calls `Reserve` again. `Enqueue` does that wait itself.

```go
q, err := admit.New(admit.Config[syncJob]{
	// A sync of a scope joins the queued sync of the same scope, even
	// while that one is still reserved.
	Coalesce: func(queued syncJob, _ bool, arriving syncJob) bool {
		return queued.Scope == arriving.Scope
	},
})
```

## Bounds and cancel

- `MaxQueued` caps the queued jobs, reservations included, and refuses one more with `ErrQueueFull`. A job `Exempt` marks is neither counted nor refused. A taken job is no longer queued. Zero sets no cap, for an app that bounds its queue itself.
- `Cancel` drops a queued job. On a taken job it records `CauseCaller` and ends the job's context, unless `done` ran first, and the job then ends `Cancelled` whatever `done` receives. `Cancel` answers whether it found a queued or running job. A reservation is not found.

## Locks and callbacks

- `Take`, `Publish`, `Release` and `Cancel` call nothing of the app's but `Config.Moved`. An app that sets no `Moved` may call them while it holds a lock of its own. With `Moved`, a call may deliver views, so `Moved` then runs under that lock.
- `Reserve` and `Enqueue` call `Config.Coalesce`, `Config.Exempt` and `Config.NewID` under the queue's lock. Each must answer at once, take no lock the app holds around its queue calls, and never call the queue.
- `Enqueue` can wait for a reserved job it joins, and `Wait` waits for a job to end. Never call either while holding a lock that the app needs to publish, release or end that job.
- `NewID` must never repeat an id over the queue's life, since a late call with an old id would act on the new job. The queue panics on an id it still holds. The default id is unique within one queue, and across restarts and queues that start in distinct milliseconds. An app that holds several queues and needs ids unique across them passes its own `NewID`.

## Waiting for a job

`Wait` blocks until a job ends. When its context ends first, it answers `ctx.Err()` unless the job has ended by the time it looks again, so a job that had already ended answers its view even with a done context. An id never published, or ended and no longer kept, is `ErrUnknownJob`. `Config.Finished` sets how many ended jobs are kept, the newest. With zero, only a `Wait` that found the job before it ended gets its end.

## Running jobs with Run

`Run(ctx)` runs until `ctx` ends. Each job's context keeps the values of `ctx` and ends only at the job's first stop. A running job has four kinds of stop: its deadline at `Config.Timeout`, a `Cancel`, `Run`'s shutdown, and its own end, when its body returns or panics.

- The first stop decides how the job ends, even when the body then returns nil. The deadline ends it `Failed` with `ErrTimeout` itself, and the body's own returned error is not kept in `View.Err`. A `Cancel` ends it `Cancelled` with `CauseCaller`, and the shutdown ends it `Cancelled` with `CauseShutdown`. When the body's end comes first, the job keeps the body's own result. A later stop changes nothing, and a later `Cancel` still answers true while the job runs.
- The first stop to end the job's context wins, even if that stop checked the clock before the deadline and reached the context after it. A stop that checks the clock at or after the deadline never ends the context itself. It waits for the context to end, and the stop that ended it decides.
- When the body returns or panics, the worker tries to end the job's context before it takes the queue's lock to finish the job, so waiting on a busy queue never turns a timely end into a timeout.
- The job's context names the same stop. For the deadline, `ctx.Err()` is `context.DeadlineExceeded` and `context.Cause` is `ErrTimeout`. For any other stop, `ctx.Err()` is `context.Canceled`, and the cause wraps it.
- `ErrTimeout` wraps `context.DeadlineExceeded`. A body's own error is kept as it returned it, so `errors.Is(v.Err, admit.ErrTimeout)` tells the queue's timeout from an upstream deadline, unless the body itself returns an error that matches `ErrTimeout`.
- The deadline counts from `StartedAt`. When it wins, it ends the job's context but does not force the body to return. The job ends `Failed` with `ErrTimeout` after the body returns or panics, if it started, and stays `Running` until then.
- The queue looks at a job one last time before its body starts. A job stopped by then, its deadline included, never runs. A stop just after that look reaches the body through its context.

The queue shuts down as soon as `Run`'s watcher or a call sees `ctx` end, even if no call is made:

1. `Reserve` and `Enqueue` refuse new jobs with `ErrShuttingDown`. An `Enqueue` waiting on a reservation it joined answers the same.
2. The running job is stopped the way `Cancel` stops it. When the shutdown is its first stop, `CauseShutdown` is recorded and the job's context ends. It stays `Running` until its body returns.
3. Every published job still queued ends `Cancelled` with `CauseShutdown`. A `Wait` already waiting on it returns that view, even with `Config.Finished` at 0.
4. A reservation stays. Its `Publish` answers the job ended `Cancelled` with `CauseShutdown`, and `Release` drops it.

Once the queue has shut down and its worker has stopped, `Run` ends in three steps. First comes the delivery cutoff: a look under the lock that finds no view queued and no delivery running, so every view queued so far has gone to `Config.Moved`. Then `Run` stops its watcher and waits for it. Only then does it return nil, raise a panic it recovered, or, after a `runtime.Goexit` on its worker, end its goroutine. A second `Run`, or one on a queue with no `Config.Run`, returns an error.

A panic in a body, or in a `Moved` that `Run`'s worker calls, ends the running job and shuts the queue down. A panic in a `Moved` that `Run`'s watcher calls comes during a shutdown already under way, and cannot make a body return. Either way it leaves through `Run` at the point where a normal return would, after the cutoff and the watcher's stop.

That panic leaves as a `*PanicError`. Its message is fixed, so crash output renders no part of a payload, and `PanicError.Value()` answers the value `recover` observed for it. When the worker panicked, its panic is the one raised, whether or not the watcher caught one first. When the worker stopped normally, `Run` raises the first panic the watcher caught.

A body, or a `Moved` on the worker, that calls `runtime.Goexit`, as `t.FailNow` does, ends the same way as a panic there. The running job, if there is one, ends as its first stop decides, `Failed` with a fixed error when its own end comes first. The queue shuts down, and `Run` goes through the cutoff and the watcher's stop. Then `Run`'s goroutine exits without returning and raises nothing, not even a panic the watcher caught.

The queue stays shut down after that, as at a normal shutdown: a new `Reserve` or `Enqueue` answers `ErrShuttingDown`, and a job already queued, or a reservation published later, ends `Cancelled` with `CauseShutdown`.

## Watching jobs

`Config.Moved` gets a published job's view at each change of state, and again at each `Touch`. It runs outside the queue's lock, one view at a time, in the order of the changes.

- The call that queues a view and finds no delivery running delivers every queued view, its own and those of calls made meanwhile. So a call can return before another goroutine delivers its view. Any call that reads or changes jobs can be the one that applies shutdown, while a refused `Take` or a second `Run` returns before it looks. The views shutdown queues then go out from a delivery already running, or else from that call, so `Wait`, `Cancel` or `Snapshot` can run `Moved` too, or else from `Run`'s watcher.
- `Moved` may call `Publish`, `Release`, `Cancel`, `Touch` or `Snapshot`, and `Wait` only for a job that has ended or with a context that has ended, so it returns at once. It must never call `Enqueue` or `Reserve`: both can make it wait on another job's reservation. It must never wait for a job to end, and never call `Run` or wait for it.
- A panic in `Moved` unwinds the call that delivered the view, never a call that only queued one. The views left go out at the next call that queues a view.
- When an app's call delivered it, that call unwinds with the panic as `Moved` raised it, and `Run` goes on. A call that a running body makes is the app's too: if the body lets that panic escape, it is a body panic.
- When `Run`'s worker delivered it, the panic shuts the queue down and leaves through `Run`.
- At shutdown, `Run`'s own watcher delivers the views left and tries each once past a panic. `Run` raises the first panic it caught, as a `*PanicError`, unless its worker panicked or left by `runtime.Goexit` ([Running jobs with Run](#running-jobs-with-run)).
- `Moved` must not call `runtime.Goexit`, as `t.FailNow` does. If it does on the watcher, a new watcher takes over the views left. On the worker, it ends `Run` as a body's `runtime.Goexit` does.
- `Run` returns after its delivery cutoff and its watcher's stop ([Running jobs with Run](#running-jobs-with-run)). A view queued after the cutoff, such as by a `Publish` of a reservation, follows the delivery rules above, including the one for views left after a panic. No watcher delivers it, and it can go out before `Run` has returned. So an app that closes its view sink when `Run` returns first waits for every goroutine that publishes or releases its reservations.

`Touch(id)` re-sends a queued or running job's view after the app changed its own payload. An ended job, a reservation or an unknown id is a no-op. `Snapshot` answers the job `Run` is running, or with none the oldest queued job; every published queued job in run order; and the ended jobs kept, newest first.
