# jobhttp

jobhttp declares a `scheduler.Executor`'s jobs as `httpwire` rows. This page covers each row, the start rows, the idempotency store, the codes and the feed kinds.

## Two halves

The rows come in httpwire's two halves:

- `Endpoints(read, write)` answers the rows for a table. It needs no executor, so wiregen reads the table at `go generate`.
- `Bindings(e, admin, read)` answers their handlers for `httpwire.New`, matched by name. They read the `scheduler.Records` the executor was configured with, through `e.Records()`. `admin` reports whether the request's caller may act on any job (see the ownership rule below), and `read` whether it may read a kind's jobs (see the read rule below); `Bindings` refuses a nil one of either.

Append both on each table that serves them, the product table and the admin table alike.

A job's `trigger`, `state` and `result` and a batch line's `state` are closed sets, typed `Trigger`, `JobState`, `Result` and `LineState`. Register the four in the wiregen registry, so the schema and the generated client enumerate their members:

```go
Enums: []wiregen.EnumRef{
    wiregen.StringEnum[jobhttp.Trigger](), wiregen.StringEnum[jobhttp.JobState](),
    wiregen.StringEnum[jobhttp.Result](), wiregen.StringEnum[jobhttp.LineState](),
},
```

A kind, a phase and a reason code are the app's own, so they stay strings.

## The job rows

| Row | Route | Access | Answers |
| --- | --- | --- | --- |
| `jobs.list` | `GET /jobs` | read | `{jobs}`: the queued, running and recently ended jobs |
| `jobs.get` | `GET /jobs/{id}` | read | one job with its batch lines, phase times and facts |
| `jobs.history` | `GET /jobs/history` | read | an `httpwire.List` of ended jobs, newest first |
| `jobs.cancel` | `POST /jobs/{id}/cancel` | write | `{stopping}` |
| `jobs.wake` | `POST /jobs/{id}/wake` | write | the woken job; Keyed |
| `jobs.dismiss` | `POST /jobs/{id}/lines/{n}/dismiss` | write | nothing; a line in review becomes skipped |

- `jobs.list` takes a `kind` filter.
- Every row asks the app's read check, `func(ctx context.Context, kind string) bool`, before it counts or answers a job, so a table whose callers may read only some kinds serves the rows to all of them. It is required, so no default lets every caller read every kind. A job of a kind the check refuses is absent: `jobs.list` and `jobs.history` leave it out of their items and their `total`, and `jobs.get`, `jobs.cancel`, `jobs.wake` and `jobs.dismiss` answer `404 job_unknown`, the same status and body as an id no record holds, so the answer never tells the job exists. `jobs.list` asks the check once per kind in the request. A `jobs.history` page of every kind asks it of `""`: the store counts every kind's jobs at once, so a caller the check does not let read every kind is answered `400 bad_query` naming `kind`, and pages one kind at a time.
- A batch job carries `lines`, the count of its lines in each state: `queued`, `running`, `done`, `skipped` and `review`.
- `jobs.list` and `jobs.get` merge `Executor.Live()` over the records by id. `position` (queued jobs only), `done`, `total` and `until` (running jobs only) come from the live job of that id, so a job that is not live carries none of them. The record's state decides which are taken: a job the executor moved between the two reads answers its record's state with that state's fields only, so an ended job never carries progress and a queued one never carries `until`.
- `jobs.history` pages forward and backward with `next_cursor` and `prev_cursor`, and answers `offset` and the exact `total` of jobs matching the query at that read. The store's cursor is sealed by httpwire, which binds it to the row, the query and the owner. A cursor the store cannot use answers `cursor_invalid`.
- `jobs.cancel` ends a queued job without running it, or stops a running one at the phase it reached. `stopping` is `Executor.Cancel`'s answer, passed through as it is: true while the job has still to return.
- `jobs.cancel`, `jobs.wake` and `jobs.dismiss` act on a job only for its starter, the caller whose `httpwire.CredentialOf` is the job's `Owner`, or an admin; any other caller is answered `403 job_not_owned` and the job and its lines stay as they were. A job with no person owner, such as a scheduled one, is an admin's alone, and `jobs.cancel` of a proposing kind's job, which holds its starter's proposal, is an admin's alone too. The admin test is the predicate the app passes to `Bindings`, `func(ctx context.Context) bool`; it is required, so no default lets every caller act on every job. The three rows call it only for a caller the job's `Owner` does not let act (one who did not start the job, or the starter cancelling a proposing kind's job), once per request, and its `false` is the `job_not_owned` refusal, so the predicate is where the app records each refused authorization in its security log. A refused `jobs.wake` resend is the one request that asks twice, once in `Keys`' `Load` and once in the row, so it records two refusals. An id no record holds answers `job_unknown`.
- `jobs.wake` brings a yielded job's return to its slot forward to now with `Executor.Wake`, and answers the job. A job that is not yielded answers `job_not_yielded`. The row is `Keyed`, so the table needs `WithHold`, and a resend with the same `Idempotency-Key` answers the first wake. `Keys` replays that answer only after the checks a live wake makes, the read check for the job's kind and the ownership rule, so a resend from a caller they now refuse answers as a live wake would: `404 job_unknown` or `403 job_not_owned`. The refused resend runs as a fresh request, so a key that caller reuses on a different `jobs.wake` runs that wake rather than answering `422 idempotency_key_reused`.
- Instants are RFC 3339 strings that keep the record's fraction of a second.

## Start rows

A start row is the app's own: it decides the path, the access and the request body.

- `Start(name, path, access, body)` declares a `Keyed` POST answering `202` with the started `Job` and its idempotency window `StartWindow` (24 hours). It sets no `MaxKept`: a start key lives on its job record and goes with it, so job retention bounds the keys (the executor's queue, `job_recent` and the kind's `Kept`). A resend with the same `Idempotency-Key` inside the window is the result lookup: it answers the job the first request started.
- `BindStart(e, name, kind, trigger, f)` binds it to one kind, which the executor must run: the binding reads the kind's spec with `e.Kind` and its records with `e.Records()`, so no second copy of either can disagree with the executor. `f` builds the job from the body; the binding sets its `Kind`, `Trigger`, `Owner` (the request's credential) and `Key` (the request's idempotency slot). It refuses a kind the executor was not configured with, and one whose `Kept` is under `StartWindow`: a store prunes an ended record after `Kept`, and the start's key must outlive its 24-hour window.
- A job `f` builds with a scope outside the scheduler's grammar, or with more items than the kind's `MaxItems`, answers `400 bad_body` with fixed text, since the body asked for it. Any other error of `f` answers `internal_error`.
- A start whose scope already has a queued or running job, or, for a proposing kind, its owner's proposal held by a job still queued or running, is refused with `409 job_running` and no job: the screen that started it already shows the live jobs from `jobs.list` and the feed, and `jobs.list?kind=` answers that job. A start of a scope whose job ended inside the kind's `Fresh` window, or of a proposing kind's scope whose ended job still holds the owner's proposal, is refused with `429 job_recent` and a `Retry-After` at the window's end. The scheduler does not yet say when a held proposal's join stops, so for a proposal outside the `Fresh` window the `Retry-After` is one second. Every `202` is the job the request's own key started, its key written in the record's insert.

## The idempotency store

`Keys(e, admin, read, others, starts...)` is the API's `httpwire.IdempotencyStore`. `admin` and `read` are the two `Bindings` takes; `Keys` refuses a nil one, a nil `others` and a nil executor.

- A start row's key is answered from the record that holds it, with `Records.ByKey`, so a resend finds the job it started after a crash and restart.
- Every other key goes to `others`, the app's durable `httpwire.IdempotencyStore` (bolttable's in a bolttable app). That covers `jobs.wake`, the app's other Keyed rows, a start's kept refusals, which leave the key on no record, and a start whose answer passed `MaxAnswer`, kept with no body. `others` is read first, so a resend of that start answers `409 idempotency_answer_too_large`.
- A kept `jobs.wake` answer is replayed only to a caller the live wake would let act on its job now, checked through `admin` and `read`; otherwise `Load` answers no kept answer, the row runs as a fresh request, and its refusal is kept by no one. httpwire compares the request's fingerprint only when it replays, so a key reused on a different request after a refused recheck runs that request instead of answering `422 idempotency_key_reused`, and a kept answer whose body names no job is never replayed. httpwire replays a kept answer before the handler runs, so an app's own Keyed row that acts on an object rechecks that object in its own store's `Load` the same way.
- jobhttp keeps no answers in memory, so a restart never replays a write twice.
- httpwire saves an answer under a context that never ends and holds the key's slot until the save returns, so `Keys` gives each save, its `ByKey` read included, 30 seconds. A store that answers nothing by then fails the save with `context.DeadlineExceeded`, and httpwire keeps the answer in memory until it expires. httpwire replays that memory copy without calling `Load`, so it is not rechecked, and neither is the answer a request gets by joining a run already in flight on the same key.

## Codes

`CodeSpecs()` declares the codes for `Catalog.AddOwned`. Each is `NoEffect`: the request changed nothing.

| Code | Status | Retry-After | When |
| --- | --- | --- | --- |
| `queue_full` | 503 | 5 s | the job queue is full |
| `job_capacity` | 503 | 60 s | the record store has no room for another job |
| `job_recent` | 429 | the `Fresh` window's end, else one second | the kind ran this scope too recently |
| `job_running` | 409 | | a job of this scope is already queued or running |
| `job_unknown` | 404 | | no job has this id |
| `job_not_owned` | 403 | | the caller is not an admin and did not start the job, or is cancelling a proposing kind's job |
| `job_not_cancellable` | 409 | | the job has ended |
| `job_committing` | 409 | 5 s | the job is writing its result |
| `job_not_yielded` | 409 | | the job is queued, running or ended, not waiting to return |
| `line_unknown` | 404 | | the job has no line of this number |
| `proposal_unknown` | 404 | | no proposal of this id is held for this credential |

`store_unavailable` is answered for a failed record store but is the recovery gate's code, so `CodeSpecs` does not declare it. `cursor_invalid` and `bad_query` are httpwire's.

`Proposal(e, owner, id)` answers a held proposal for an app's row that applies one, or `proposal_unknown`.

## The feed kinds

`jobs.list` and `jobs.get` name two feed kinds in their `Changes`:

- `jobs` (`ChangeJobs`) is the record store's kind: a write to the records bumps it.
- `job_counts` (`ChangeJobCounts`) is an unlogged live kind for the counts. The executor's `Observer.Moved` is its one source, whatever store backs the executor: no store bumps it. Moved is called at most once a second while counts move.

```go
ex, err := scheduler.NewExecutor(scheduler.Config[Payload]{
    Records: records,
    Kinds:   kinds,
    Observer: scheduler.Observer{
        // feed is the app's change feed, with job_counts in its "live" source.
        Moved: func() { feed.Bump("live", jobhttp.ChangeJobCounts) },
    },
})
```

The two kinds carry different facts under different names, because the client keeps one watermark per kind and a feed refuses one kind name in two sources.
