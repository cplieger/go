# toast

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/toast.svg)](https://pkg.go.dev/github.com/cplieger/go/toast) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=toast%2Fgo.mod)](https://github.com/cplieger/go/blob/main/toast/go.mod)

toast decides what a person using your Go app gets told, in the app and as a browser push. Your app declares its kinds of toast once and raises each one in the save that records its fact.

It replaces the preference, grouping, wording and retry code an app would otherwise write around Web Push. It keeps its rows in your app's SQLite file with [sqlitestore](https://github.com/cplieger/go/tree/main/sqlitestore). It also depends on the [webpush](https://github.com/cplieger/go/tree/main/webpush), [callgate](https://github.com/cplieger/go/tree/main/callgate), [errcode](https://github.com/cplieger/go/tree/main/core/errcode), [health](https://github.com/cplieger/go/tree/main/health), [masked](https://github.com/cplieger/go/tree/main/core/masked), [measure](https://github.com/cplieger/go/tree/main/measure), [scheduler](https://github.com/cplieger/go/tree/main/scheduler), [sealed](https://github.com/cplieger/go/tree/main/core/sealed) and [textsafe](https://github.com/cplieger/go/tree/main/core/textsafe) modules and on `golang.org/x/text`, and is licensed under Apache-2.0.

## Why use it

toast is built for a self-hosted web app with several people, where each person picks what reaches them.

- Each toast is checked against the reader's rights when it is listed and before each push.
- A toast the person sees on an open page gets no push. One nobody sees gets it after ten seconds, and with no page open it goes at once.
- Bursts fold into one toast, daily digests gather routine items, and an hourly cap limits pushes.
- Words render in the reader's language and time zone, within a push's size limit.
- Account security toasts stay on under every preference.
- Every rule runs in your tests on a file of the test and a clock you move.

toast speaks no HTTP. Your app gives it a place in its file and serves its toasts to the browser.

## Install

```sh
go get github.com/cplieger/go/toast@latest
```

## Usage

```go
svc, err := toast.New(cfg) // the table, the file, the sealer and the app's own functions
if err != nil {
    return err
}
go func() { errs <- svc.Run(ctx) }()

// Inside the save that records the import as finished:
err = svc.Raise(ctx, tx, toast.Toast{
    Kind:    "import.finished",
    Subject: "import:" + id,
    To:      toast.Starter(startedBy),
    Facts:   map[string]any{"job": id, "series": title},
})
```

The `CheckTable` example on pkg.go.dev declares a whole table, and `go test` keeps it true. [Adding toasts to an app](docs/app-toasts.md) covers the table, the configuration and the wiring.

## API

- The table: `Table`, `Kind` with its `Fold`, `Digest` and `Fact`, `Words`, and `CheckTable`.
- The service: `New` with its `Config`, `Run`, `OnChange`, `MarkReady`, `Ready` and `Metrics`.
- Raising: `Raise`, `Close`, `ClosePrefix`, `Sync` and `DigestDue`, each in your own save, with receivers built by `Person`, `Starter`, `Holder`, `Role` or `Accounts`.
- Reading and settings: `Get`, `List`, `Dismiss`, `MarkSeen`, `Kinds`, `Preferences`, `SavePreferences`, `PageOpen` and `Shown`.
- Devices: `Key`, `Subscribe`, `Resubscribe`, `Rebind`, `Grants`, `Stop` and `ParseProof`.
- Accounts: `ReadCursor`, `Advance`, `EndGrants`, `Forget`, `Discontinue`, `Reset` and `VerifyProof`, called as your app follows its security log.
- The file: `Part`, toast's tables, `KindMessages`, which a save that wrote toasts says it changed, and `ResealHook` for a key rotation.
- Tests: package `toasttest`, with `Clock`, `Harness` and `FakeSender`.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/toast).

### What may still change

This is a `v1.0.0-dev` release. The tables may still change without a step that carries over old rows, until the first app with toast has its 1.0.

## Documentation

- [Adding toasts to an app](docs/app-toasts.md) walks through the table, the service, raising, health, metrics and tests.
- [Toasts in your app's file](docs/store.md) says what is stored, what a backup holds and what a restore does.
- [Log events](docs/events.md) lists every log line with its level and fields.
- [Upgrading](docs/migrating.md) lists the edits each breaking release needs.

## Contributing

Issues and pull requests are welcome. The [shared contributing rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) apply.

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
