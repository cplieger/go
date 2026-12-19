# jobhttp

jobhttp declares a `scheduler.Executor`'s jobs as `httpwire` rows. This page covers each row, the start rows, the codes and the feed kinds.

## The adapter

`Adapter(e, Access{Read: read, Write: write}, admin, canRead)` answers the job rows as one `httpwire.Adapter`: every row with its binding, `CodeSpecs()` as its codes, and one owner mapping scheduler's sentinels and error types to those codes. It grants no stream topic, so it declares none. It describes the `jobs` area its rows sit in, so the table describes only the areas of its own start rows. The rows read the `scheduler.Records` the executor was configured with, through `e.Records()`. `admin` reports whether the request's caller may act on any job (see the ownership rule below), and `canRead` whether it may read a kind's jobs (see the read rule below). `Adapter` refuses a nil executor and a nil one of either.

List the adapter on each table that serves the job rows, the product table and the admin table alike, as an `httpwire.AdapterUse` whose `Mount` and `Skip` name every row once:

```go
table.Adapters = append(table.Adapters, httpwire.AdapterUse{
    Adapter: jobs,
    Mount:   []string{jobhttp.RowList, jobhttp.RowGet, jobhttp.RowHistory, jobhttp.RowCancel, jobhttp.RowDismiss},
    Skip:    []string{jobhttp.RowWake},
})
```

Mount `jobs.wake` only on a table whose kinds call `Run.Yield`: with no yielding kind it could only answer `job_not_yielded`. `Derive` and `httpwire.New` fold the adapter's rows, bindings and codes into the table, so the app passes no job row to `Endpoints`, no job binding to `New` and no `CodeSpecs()` to `NewCatalog`. `Derive` refuses an adapter row with no binding, so the app's `go generate` builds an executor, without running it, to build the adapter.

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
| `jobs.list` | `GET /jobs` | read | an `httpwire.List` of the queued, running and recently ended jobs, oldest queued first |
| `jobs.get` | `GET /jobs/{id}` | read | one job with its batch lines, phase times and facts |
| `jobs.history` | `GET /jobs/ended/history` | read | an `httpwire.List` of ended jobs, newest first |
| `jobs.cancel` | `POST /jobs/{id}/cancel` | write | `{stopping}` |
| `jobs.dismiss` | `POST /jobs/{id}/lines/{n}/dismiss` | write | nothing; a line in review becomes skipped |
| `jobs.wake` | `POST /jobs/{id}/wake` | write | the woken job; skipped on a table whose kinds never yield |

- `jobs.list` and `jobs.history` take a set of kinds, one `kind` parameter per kind (`?kind=scan&kind=batch`), 1 to 32 distinct kinds; more answers `400 bad_query`. The set is sorted and its repeats dropped before the row reads it, so the order of the kinds and a kind named twice change nothing in the answer or in its cursors. Each row answers the jobs of every kind in the set, with one exact `total` over the set.
- `jobs.list` is a List row, as the API layer guide's reserved `list` verb requires: it pages the live view with `next_cursor` and `prev_cursor`, `offset` and the exact `total` at that read, each cursor sealing an offset into the view. A page read after a job queued or ended can repeat or skip one, so a screen reads again from the first page on the feed's `jobs` change.
- Every row asks the app's read check, `func(ctx context.Context, kind string) bool`, before it counts or answers a job, so a table whose callers may read only some kinds serves the rows to all of them. It is required, so no default lets every caller read every kind. A request asks it once per kind, however many times the request names or meets that kind. A job of a kind the check refuses is absent: `jobs.list` and `jobs.history` leave it out of their items and their `total`, and `jobs.get`, `jobs.cancel`, `jobs.wake` and `jobs.dismiss` answer `404 job_unknown`, the same status and body as an id no record holds, so the answer never tells the job exists. Either row with no `kind` answers every kind the caller may read. `jobs.history` asks the check of `""` first: a caller it lets read every kind reads every kind's jobs, and any other reads the kinds the executor serves that the check lets it read, with one exact `total` over them. A caller who may read none of them, or an executor serving no kind, is answered an empty page without a store read.
- A set naming a kind the check refuses is refused whole with `403 auth_forbidden`, before either row reads the store, whether the set names only such kinds or names readable ones beside it. The rows never cut a set down to its readable kinds: an emptied set would read every kind, and a page would show "no jobs" for a kind the caller asked for and cannot see. `auth_forbidden` is the app's guard's code, so the table's catalog holds it, flagged `PreLookup`, as a guard's codes are. Its remediation answers these reads as well as the guard's refusals, so word it for both.
- A batch job carries `lines`, the count of its lines in each state: `queued`, `running`, `done`, `skipped` and `review`.
- `jobs.list` and `jobs.get` merge `Executor.Live()` over the records by id. `position` (queued jobs only), `done`, `total` and `until` (running jobs only) come from the live job of that id, so a job that is not live carries none of them. The record's state decides which are taken: a job the executor moved between the two reads answers its record's state with that state's fields only, so an ended job never carries progress and a queued one never carries `until`.
- `jobs.history` pages forward and backward with `next_cursor` and `prev_cursor`, and answers `offset` and the exact `total` of jobs matching the query at that read. The store's cursor is sealed by httpwire, which binds it to the row, the query and the owner, and a cursor that does not open answers httpwire's `cursor_invalid`. Send a cursor with the query it came from: the same set of kinds in any order or with a kind repeated opens it, and another set refuses it. One that opens on a position the store no longer holds, such as a pruned record's, answers `job_cursor_stale`, and the client reads the history again from its first page.
- `Adapter` needs an executor with a record store (`Config.Records`), since every row reads it, and refuses one with none.
- `jobs.cancel` ends a queued job without running it, or stops a running one at the phase it reached. `stopping` is `Executor.Cancel`'s answer, passed through as it is: true while the job has still to return.
- `jobs.cancel`, `jobs.wake` and `jobs.dismiss` act on a job only for its starter, the caller whose `httpwire.PrincipalOf` credential is the job's `Owner`, or an admin; any other caller is answered `403 job_not_owned` and the job and its lines stay as they were. A job with no person owner, such as a scheduled one, is an admin's alone, and `jobs.cancel` of a proposing kind's job, which holds its starter's proposal, is an admin's alone too. The admin test is the predicate the app passes to `Adapter`, `func(ctx context.Context) bool`; it is required, so no default lets every caller act on every job. The three rows call it only for a caller the job's `Owner` does not let act (one who did not start the job, or the starter cancelling a proposing kind's job), once per request, and its `false` is the `job_not_owned` refusal. The binder hands that 403 to the app's guard when the guard implements `httpwire.RefusalAuditor`, which then records each refused authorization; with such a guard the predicate must not record it, or each refusal is recorded twice. An id no record holds answers `job_unknown`.
- `jobs.wake` brings a yielded job's return to its slot forward to now with `Executor.Wake`, and answers the job. A job that is not yielded answers `job_not_yielded`, so a resend after a lost answer wakes nothing twice while the job is still in that wait; a job that yielded again since is woken from its new wait, so read the job before you resend.
- Instants are RFC 3339 strings that keep the record's fraction of a second.

## Start rows

A start row is the app's own: it decides the path, the access and the request body.

- `Start(name, path, access, body)` declares an unkeyed POST answering `202` with the started `Job`.
- `BindStart(e, name, kind, trigger, f)` binds it to one kind, which the executor must run, and refuses a kind the executor was not configured with. `f` builds the job from the body; the binding sets its `Kind`, `Trigger` and `Owner` (the request's credential) and clears its `Key`. Pass the binding to `httpwire.New`.
- A start row answers the scheduler's refusals through the job adapter's owner, so declare it on a table that lists the adapter.
- A job `f` builds with a scope outside the scheduler's grammar, or with more items than the kind's `MaxItems`, answers `400 job_invalid` with fixed text, since the body asked for it. An error of `f` carrying a scheduler sentinel or error type answers that code where the row declares it, with jobhttp's text; any other error of `f`, an `*httpwire.Error` included, answers `internal_error`, its text neither logged nor answered.
- A start whose scope already has a queued or running job, or, for a proposing kind, its owner's proposal held by a job still queued or running, is refused with `409 job_running` and no job: the screen that started it already shows the live jobs from `jobs.list` and the feed, and `jobs.list` answers that job under its own kind and scope, a queued job of a covering kind, whose scope may differ, included, when the caller may read that kind. A start of a scope whose job ended inside the kind's `Fresh` window, or of a proposing kind's scope whose ended job still holds the owner's proposal, is refused with `429 job_recent` and a `Retry-After` at the window's end (`RecentError.Until`), or, for a proposing kind's held proposal, at the instant that join stops (`Started.JoinUntil`).
- A start whose answer was lost reads the jobs it may read for its scope in `jobs.list` and `jobs.history`, of every kind; a job found there may be an older one, another kind's or another request's, so the start's outcome stays unknown unless the client can tell which request the job answered.
- A start of a kind with a `Fresh` window or records waits for the executor's first read of the last ends, so the app calls `Executor.Run` before or beside its first start. While that read fails the start answers `503 store_unavailable` at once and writes no job, as a start whose record write fails does.

## Codes

`CodeSpecs()` declares the codes as one set, the adapter's `Specs`, which the table's fold adds to its catalog. Each but `queue_full` is `NoEffect`: the request changed nothing. A start refused at the queue bound, or at a proposing kind's proposal bound, of a kind that keeps records, has its record inserted, and the scheduler ends it `skipped`, before its `queue_full` (a held or stopping executor writes none), so `queue_full` is not `NoEffect`, and its answers carry their own wait, which owner's entry for `scheduler.ErrQueueFull` gives: answer `queue_full` through that sentinel. The adapter's owner maps each scheduler sentinel and error type the rows meet to its code, with the text and `Retry-After` the table gives; httpwire logs each `503` an owner answers at Warn.

| Code | Status | Retry-After | When |
| --- | --- | --- | --- |
| `queue_full` | 503 | 5 s | the job queue is full |
| `job_capacity` | 503 | 60 s, its catalog entry's fixed delay | the record store has no room for another job |
| `job_recent` | 429 | the time left until the join's end, under a second included; 1 s, its catalog default, once that end has passed | the kind ran this scope too recently |
| `job_running` | 409 | | a job of this scope is already queued or running |
| `job_unknown` | 404 | | no job has this id |
| `job_not_owned` | 403 | | the caller is not an admin and did not start the job, or is cancelling a proposing kind's job |
| `job_not_cancellable` | 409 | | the job has ended |
| `job_committing` | 409 | 5 s | the job is writing its result |
| `job_not_yielded` | 409 | | the job is queued, running or ended, not waiting to return |
| `line_unknown` | 404 | | the job has no line of this number |
| `proposal_unknown` | 404 | | no proposal of this id is held for this credential |
| `job_invalid` | 400 | | the start's body asks for a job its kind refuses |
| `job_cursor_stale` | 400 | | the history cursor's position is no longer in the store |

`store_unavailable` (503, a 5 s `Retry-After`) is answered for a failed record store; it is httpwire's, so `CodeSpecs` does not declare it. `cursor_invalid` and `bad_query` are httpwire's too, and `auth_forbidden` is the app's guard's.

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
