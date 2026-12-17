# Job admission queue

This page covers the `admit` package, an in-memory queue for an app that runs its own jobs. It is for developers who need a job held back while they write the state the job will read.

## How it works

A job moves through three calls:

1. `Reserve` reserves the job. It counts toward `MaxQueued` unless `Exempt` marks it, and `Config.Coalesce` can join a later job to it, but `Take`, `Wait` and `Cancel` do not see it, and nothing runs it.
2. The app commits what the job reads, such as a manifest entry or a database row.
3. `Publish` makes the job runnable, or `Release` drops it without trace when the commit failed.

`Enqueue` is `Reserve` and `Publish` in one call, for a job with nothing to commit first.

The app then starts each published job with `Take`, in the order it chooses. `Take` marks the job running and hands over its context. The `done` function it returns ends the job: `Cancelled` when `Cancel` came first, else `Failed` with the body's error, or `Done`. An app may hold several taken jobs at once.

The payload is a type parameter, and the queue never logs it or puts it in an error. Nothing is stored. After a restart, the queue starts empty, and the app's own durable state decides what to queue again.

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
- `Cancel` drops a queued job, or cancels a taken job's context after recording `CauseCaller`. A cancelled taken job ends `Cancelled` whatever its `done` receives. A reservation is not found.

## Locks and callbacks

- `Take`, `Publish`, `Release` and `Cancel` call nothing of the app's, so an app may call them while it holds a lock of its own.
- `Reserve` and `Enqueue` call `Config.Coalesce`, `Config.Exempt` and `Config.NewID` under the queue's lock. Each must answer at once, take no lock the app holds around its queue calls, and never call the queue.
- `Enqueue` can wait for a reserved job it joins, and `Wait` waits for a job to end. Never call either while holding a lock that the app needs to publish, release or end that job.
- `NewID` must never repeat an id over the queue's life, since a late call with an old id would act on the new job. The queue panics on an id it still holds. The default id is unique within one queue, and across restarts and queues that start in distinct milliseconds. An app that holds several queues and needs ids unique across them passes its own `NewID`.

## Waiting for a job

`Wait` blocks until a job ends. When its context ends first, it answers `ctx.Err()` unless the job has ended by the time it looks again, so a job that had already ended answers its view even with a done context. An id never published, or ended and no longer kept, is `ErrUnknownJob`. `Config.Finished` sets how many ended jobs are kept, the newest. With zero, only a `Wait` that found the job before it ended gets its end.
