# jobhttp

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/jobhttp.svg)](https://pkg.go.dev/github.com/cplieger/go/jobhttp) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=jobhttp%2Fgo.mod)](https://github.com/cplieger/go/blob/main/jobhttp/go.mod)

jobhttp serves your Go app's background jobs over HTTP: the rows that start a job, list the live ones, read one, page through the ended ones, cancel one and, for an app whose kinds yield, wake a yielded one, declared as [`httpwire`](../httpwire) rows over a [`scheduler`](../scheduler) executor.

It is licensed under Apache-2.0.

## Why use it

jobhttp is built for apps that run long work from a button or an API call and show its progress in a browser.

- A start that finds the same work already queued or running is refused with `409 job_running` instead of queuing a second job. The screen that started it already shows the live jobs, and `jobs.list?kind=` answers that job. A start inside the kind's window after that work ended, or while a proposing kind's ended job still holds its owner's proposal, is refused with `429 job_recent` and a `Retry-After` at the end of that wait.
- A start whose answer was lost needs no key to recover: a scope runs one job at a time, so the kind's `jobs.list` and `jobs.history` show the job it started, or the one that answered it.
- A batch job's answer counts its lines in each state: queued, running, done, skipped and review.
- `jobs.list` and `jobs.get` merge the executor's live counts (queue position, progress, a yielded job's wake time) over the stored records, so one read shows both.
- `jobs.history` pages the ended jobs newest first in both directions, with an exact total and sealed cursors.
- Every scheduler refusal answers one declared error code with its status and `Retry-After`.

## Install

```sh
go get github.com/cplieger/go/jobhttp@latest
```

## Usage

Append the job rows and your start rows to the table wiregen reads, and their bindings to `httpwire.New`:

```go
// yields: whether any of your kinds calls Run.Yield; only then is
// jobs.wake among the rows.
const yields = false
table.Endpoints = append(table.Endpoints, jobhttp.Endpoints(read, write, yields)...)
table.Endpoints = append(table.Endpoints,
    jobhttp.Start("scans.start", "/scans", write, reflect.TypeFor[ScanBody]()))
catalog, err := httpwire.NewCatalog(jobhttp.CodeSpecs(), appCodes)
if err != nil {
    return err
}

scan, err := jobhttp.BindStart(ex, "scans.start", scanKind, scheduler.TriggerAPI, startScan)
if err != nil {
    return err
}
// isAdmin reports whether the request's caller may cancel, wake or dismiss
// the lines of any job, and cancel a proposing kind's job. jobhttp asks it
// only of a caller the job's Owner does not let act, so its false is a
// refused authorization: record it there. canRead reports whether the
// caller may read a kind's jobs, and every kind's for ""; a job of a kind it
// refuses is absent from every row.
rows, err := jobhttp.Bindings(ex, isAdmin, canRead, yields)
if err != nil {
    return err
}
api, err := httpwire.New(table, append(rows, scan),
    // WithSchema, WithGuard, WithFeed and the rest of your options
)
```

Every row is unkeyed, so the job rows need no idempotency store.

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

- `Endpoints` declares the job rows and `Bindings` binds them.
- `Start` declares a start row and `BindStart` binds it to a kind.
- `CodeSpecs` declares the codes the rows answer.
- `Proposal` answers a held proposal, or the `proposal_unknown` refusal, for an app's apply row.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/jobhttp).

## Documentation

- [The rows](docs/jobhttp.md) covers the job rows, the start rows, the codes and the feed kinds, for anyone wiring jobhttp into an app or writing its client.

## Contributing

Issues and pull requests are welcome. The [shared contributing rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) apply.

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
