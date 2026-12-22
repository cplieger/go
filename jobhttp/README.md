# jobhttp

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/jobhttp.svg)](https://pkg.go.dev/github.com/cplieger/go/jobhttp) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=jobhttp%2Fgo.mod)](https://github.com/cplieger/go/blob/main/jobhttp/go.mod)

jobhttp serves your Go app's background jobs over HTTP: the rows that start a job, list the live ones, read one, page through the ended ones, cancel one and, for an app whose kinds yield, wake a yielded one, declared as [`httpwire`](../httpwire) rows over a [`scheduler`](../scheduler) executor.

It is licensed under Apache-2.0.

## Why use it

jobhttp is built for apps that run long work from a button or an API call and show its progress in a browser.

- A start that finds the same work already queued or running is refused with `409 job_running` instead of queuing a second job. The screen that started it already shows the live jobs, and `jobs.list` answers that job under its own kind and scope, a queued job of a covering kind included, when the caller may read that kind. A start inside the kind's window after that work ended, or while a proposing kind's ended job still holds its owner's proposal, is refused with `429 job_recent` and a `Retry-After` at the end of that wait.
- `jobs.list` and `jobs.history` read a set of kinds (`?kind=scan&kind=batch`) as one page with one exact total, and refuse a set naming a kind the caller may not read with `403 auth_forbidden`, so a page never shows "no jobs" for a kind the caller cannot see.
- A start whose answer was lost reads the jobs it may read for its scope in `jobs.list` and `jobs.history`, of every kind; a job found there may be an older one, another kind's or another request's, so the start's outcome stays unknown unless the client can tell which request the job answered.
- A batch job's answer counts its lines in each state: queued, running, done, skipped and review.
- `jobs.list` and `jobs.get` merge the executor's live counts (queue position, progress, a yielded job's wake time) over the stored records, so one read shows both.
- `jobs.history` pages the ended jobs newest first in both directions, with an exact total and sealed cursors.
- Every scheduler refusal answers one declared error code with its status, and a `Retry-After` where the code has a wait.

## Install

```sh
go get github.com/cplieger/go/jobhttp@latest
```

## Usage

List the job rows' adapter on the table wiregen reads, add your start rows to its `Endpoints`, and pass the start rows' bindings to `httpwire.New`:

```go
// isAdmin reports whether the request's caller may cancel, wake or dismiss
// the lines of any job, and cancel a proposing kind's job. jobhttp asks it
// only of a caller the job's Owner does not let act, and its false answers
// job_not_owned, which httpwire hands to a guard implementing
// httpwire.RefusalAuditor: record refused authorizations there, not here.
// canRead reports whether the caller may read a kind's jobs, and every
// kind's for ""; a job of a kind it refuses is absent from every row.
jobs, err := jobhttp.Adapter(ex, jobhttp.Access{Read: read, Write: write}, isAdmin, canRead)
if err != nil {
    return err
}
table.Adapters = append(table.Adapters, httpwire.AdapterUse{
    Adapter: jobs,
    Mount:   []string{jobhttp.RowList, jobhttp.RowGet, jobhttp.RowHistory, jobhttp.RowCancel, jobhttp.RowDismiss},
    // Mount jobs.wake instead when one of your kinds calls Run.Yield.
    Skip: []string{jobhttp.RowWake},
})
table.Endpoints = append(table.Endpoints,
    jobhttp.Start("scans.start", "/scans", write, reflect.TypeFor[ScanBody]()))

scan, err := jobhttp.BindStart(ex, "scans.start", scanKind, scheduler.TriggerAPI, startScan)
if err != nil {
    return err
}
api, err := httpwire.New(table, []httpwire.Binding{scan},
    // WithSchema, WithGuard, WithFeed and the rest of your options
)
```

The table's fold brings in the job rows, their bindings, `CodeSpecs()` and the owner that maps scheduler's errors to those codes, so the app's catalog holds only its own codes and its guard's, `auth_forbidden` among them. A start row answers scheduler's refusals through that owner, so declare it on a table that lists the adapter. Every row is unkeyed, so the job rows need no idempotency store.

The executor's `Observer.Moved` is the one source of the `job_counts` feed kind, whatever store backs the executor. Wire it when you build the executor:

```go
ex, err := scheduler.NewExecutor(scheduler.Config[Payload]{
    Records: records,
    Kinds:   []scheduler.KindSpec[Payload]{scanSpec},
    Observer: scheduler.Observer{
        // feed is the app's change feed, with job_counts in its "live" source.
        Moved: func() { feed.Bump("live", jobhttp.ChangeJobCounts) },
    },
})
```

Register `Trigger`, `JobState`, `Result` and `LineState` with `wiregen.StringEnum`, so your schema enumerates them.

## API

- `Adapter` answers the job rows, their bindings, their codes and scheduler's owner as one `httpwire.Adapter`.
- `Start` declares a start row and `BindStart` binds it to a kind.
- `CodeSpecs` declares the codes the rows answer.
- `Proposal` answers a held proposal, or the `proposal_unknown` refusal, for an app's apply row.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/jobhttp).

## Documentation

- [The rows](docs/jobhttp.md) covers the job rows, the start rows, the codes and the feed kinds, for anyone wiring jobhttp into an app or writing its client.
- [Upgrading](docs/migrating.md) lists what each release asks an app to change.

## Contributing

Issues and pull requests are welcome. The [shared contributing rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) apply.

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
