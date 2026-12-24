# Job admission queue

This page covers the `admit` package, an in-memory queue for an app that runs its own jobs. It is for developers who need a job held back while they write the state the job will read.

## How it works

A job moves through three calls:

1. `Reserve` reserves the job. It counts toward `MaxQueued` unless `Exempt` marks it, and `Config.Coalesce` can join a later job to it, but `Take`, `Wait` and `Cancel` do not see it, and nothing runs it.
2. The app commits what the job reads, such as a manifest entry or a database row.
3. `Publish` makes the job runnable, or `Release` drops it without trace when the commit failed.

`Enqueue` is `Reserve` and `Publish` in one call, for a job with nothing to commit first.

A published job then runs in one of two ways:

- `Run` is the queue's own worker. It starts the queued jobs one at a time, in reservation order, and calls `Config.Run` for each, unless a stop ended the job first. A job published after an earlier reservation waits behind it, so no job runs on state an earlier job has not committed yet. [Running jobs with Run](#running-jobs-with-run) covers its shutdown and how it ends.
- `Take` is for an app that orders the queue itself. It marks the job running and hands over its context, and the `done` function it returns ends the job. An app may hold several taken jobs at once. A queue with `Config.Run` refuses `Take`.

[How a running job ends](#how-a-running-job-ends) covers both ways.

The payload is a type parameter, and the queue never logs it or puts it in an error message of its own. A callback's panic value can hold the payload too: [How Run ends](#how-run-ends) says how `Run` hands that value back. Nothing is stored. After a restart, the queue starts empty, and the app's own durable state decides what to queue again.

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
- `Cancel` ends a queued job `Cancelled` with `CauseCaller`. On a running job it is one of the job's stops ([How a running job ends](#how-a-running-job-ends)). `Cancel` answers whether it found a queued or running job. A reservation is not found.

## Locks and callbacks

- `Take`, `Publish`, `Release` and `Cancel` call nothing of the app's but `Config.Moved`. An app that sets no `Moved` may call them while it holds a lock of its own. With `Moved`, a call may deliver views, so `Moved` then runs under that lock.
- `Reserve` and `Enqueue` call `Config.Coalesce`, `Config.Exempt` and `Config.NewID` under the queue's lock. Each must answer at once, take no lock the app holds around its queue calls, and never call the queue.
- `Enqueue` can wait for a reserved job it joins, and `Wait` waits for a job to end. Never call either while holding a lock that the app needs to publish, release or end that job.
- `NewID` must never repeat an id over the queue's life, since a late call with an old id would act on the new job. The queue panics on an id it still holds. The default id is unique within one queue, and across restarts and queues that start in distinct milliseconds. An app that holds several queues and needs ids unique across them passes its own `NewID`.

## Waiting for a job

`Wait` blocks until a job ends. When its context ends first, it answers `ctx.Err()` unless the job has ended by the time it looks again, so a job that had already ended answers its view even with a done context. An id never published, or ended and no longer kept, is `ErrUnknownJob`. `Config.Finished` sets how many ended jobs are kept, the newest. With zero, only a `Wait` that found the job before it ended gets its end.

## How a running job ends

A running job has these stops:

- Its own end. For a job `Run` runs, its body returns, panics or calls `runtime.Goexit`, or `Run`'s worker leaves on a panic or `runtime.Goexit` in a `Moved` it calls. For a taken job, its `done` function's first call, or `Take` itself when a `Moved` panic leaves its delivery, since no caller then holds `done`.
- A `Cancel`.
- For a job `Run` runs, `Run`'s shutdown and the deadline at `Config.Timeout`.

The first stop to end the job's context wins and decides how the job ends, even when the body then returns nil:

- The deadline ends it `Failed` with `ErrTimeout`.
- A `Cancel` ends it `Cancelled` with `CauseCaller`, and `Run`'s shutdown ends it `Cancelled` with `CauseShutdown`.
- Its own end keeps its own result: `Failed` with the error the body returned or `done` received, as it was, or else `Done`. When the code that would end the job is gone, it ends `Failed` with a fixed error: after a panic or `runtime.Goexit` left `Run`'s worker, and after a `Moved` panic in `Take`.

A later stop does not change how the job ends, and a later `Cancel` still answers true while the job runs. A stop that wins while the body runs ends the job's context but does not force the body to return. The job stays `Running` until its body returns, panics or exits, or until a taken job's `done` runs.

The job's context names the stop that won. For the deadline, `ctx.Err()` is `context.DeadlineExceeded` and `context.Cause` is `ErrTimeout`. For any other stop, `ctx.Err()` is `context.Canceled`, and the cause wraps it. `ErrTimeout` wraps `context.DeadlineExceeded`, and the queue never wraps a body's error, so `errors.Is(v.Err, admit.ErrTimeout)` tells the queue's timeout from an upstream deadline, unless the body itself returns an error that matches `ErrTimeout`.

For a job `Run` runs:

- The deadline counts from `StartedAt`. A stop that checked the clock before the deadline and reached the context after it can still win, if it ends the job's context first. A stop that checks the clock at or after the deadline never ends the context itself: it waits for the context to end, and the stop that ended it decides.
- The queue looks at the job one last time before its body starts. A job stopped by then, its deadline included, never runs. A stop just after that look reaches the body through its context.
- When the body returns, panics or exits, the worker first tries to end the job's context. Only then does it take the queue's lock to finish the job, so waiting on a busy queue never turns a timely end into a timeout.

## Running jobs with Run

`Run(ctx)` serves the queue until the queue shuts down, then ends as [How Run ends](#how-run-ends) says. Each job's context keeps the values of `ctx` and ends only at the job's first stop. A second `Run`, or one on a queue with no `Config.Run`, returns an error.

The queue shuts down as soon as `Run`'s watcher or a call sees `ctx` end, even if no call is made:

1. `Reserve` and `Enqueue` refuse new jobs with `ErrShuttingDown`. An `Enqueue` waiting on a reservation it joined answers the same.
2. The running job gets the shutdown stop. [How a running job ends](#how-a-running-job-ends) says what that stop makes of it.
3. Every published job still queued ends `Cancelled` with `CauseShutdown`. A `Wait` already waiting on it returns that view, even with `Config.Finished` at 0.
4. A reservation stays. Its `Publish` answers the job ended `Cancelled` with `CauseShutdown`, and `Release` drops it.

A panic or `runtime.Goexit` that leaves `Run`'s worker ends the running job, if there is one, and shuts the queue down the same way if it has not shut down yet. The queue stays shut down after any shutdown.

### How Run ends

Once the queue has shut down and its worker has stopped, `Run` waits for its delivery cutoff. The cutoff is a look under the lock that finds no view queued and no delivery running, so every view queued so far has gone to `Config.Moved`. `Run` then stops its watcher and waits for it. What comes next depends on how the worker stopped:

- It stopped at the shutdown: `Run` returns nil, or raises the first panic its watcher caught in `Moved`.
- A panic in a body, or in a `Moved` the worker called, left it: `Run` raises that panic, even if the watcher caught one too.
- A `runtime.Goexit` in a body, or in a `Moved` the worker called, as `t.FailNow` does, left it: `Run`'s goroutine exits without returning, and raises nothing, not even a panic the watcher caught.

`Run` raises a panic as a `*PanicError`. Its message is fixed and leaves out the recovered value, which can hold a payload, so rendering the error shows none of it. `PanicError.Value()` returns that value.

## Watching jobs

Each change of a published job's state, and each `Touch` of a queued or running job, queues the job's view for `Config.Moved`. `Moved` receives the views one at a time, in the order they were queued, outside the queue's lock.

- The call that queues a view and finds no delivery running delivers every queued view, its own and those of calls made meanwhile. So a call can return before another goroutine delivers its view. Any call that reads or changes jobs can be the one that applies shutdown, while a refused `Take` or a second `Run` returns before it looks. The views shutdown queues then go out from a delivery already running, or else from that call, so `Wait`, `Cancel` or `Snapshot` can run `Moved` too, or else from `Run`'s watcher.
- `Moved` may call `Publish`, `Release`, `Cancel`, `Touch` or `Snapshot`, and `Wait` only for a job that has ended or with a context that has ended, so it returns at once. It must never call `Enqueue` or `Reserve`: both can make it wait on another job's reservation. It must never wait for a job to end, and never call `Run` or wait for it.
- A panic in `Moved` unwinds the call that delivered the view, never a call that only queued one. The views left go out at the next call that queues a view, or, once the queue has shut down, from `Run`'s watcher until the delivery cutoff.
- When an app's call delivered it, that call unwinds with the panic as `Moved` raised it, and `Run` goes on. A call that a running body makes is the app's too: if the body lets that panic escape, it is a body panic.
- When `Run`'s worker delivered it, the panic leaves the worker ([How Run ends](#how-run-ends)).
- At shutdown, `Run`'s own watcher delivers the views left, tries each once past a panic, and keeps the first panic it caught for `Run` ([How Run ends](#how-run-ends)).
- `Moved` must not call `runtime.Goexit`, as `t.FailNow` does. If it does on the watcher, a new watcher takes over the views left. On the worker, it leaves the worker as a body's `runtime.Goexit` does.
- `Run` returns after its delivery cutoff ([How Run ends](#how-run-ends)). A view queued after the cutoff, such as by a `Publish` of a reservation, follows the delivery rules above, including the one for views left after a panic. No watcher delivers it, and it can go out before `Run` has returned. So an app that closes its view sink when `Run` returns first waits for every `Publish` call on its reservations to return, one still delivering included.

`Touch(id)` re-sends a queued or running job's view after the app changed its own payload. An ended job, a reservation or an unknown id is a no-op. `Snapshot` answers the job `Run` is running, or with none the oldest queued job. It also answers every published queued job in run order, and the ended jobs kept, newest first.
