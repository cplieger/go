# lifecycle

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/core/lifecycle.svg)](https://pkg.go.dev/github.com/cplieger/go/core/lifecycle) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=core%2Fgo.mod)](https://github.com/cplieger/go/blob/main/core/go.mod)

lifecycle runs the parts of your Go app side by side and stops them in one order. A part is anything that runs as long as the app does: its ports, a nightly backup, a writer of its history.

It replaces the wait groups, contexts and channels at the end of `main`. It uses only the standard library and [`slogx`](../slogx), and is licensed under Apache-2.0.

## Why use it

lifecycle is built for a service in a container that has to stop within the ten seconds Docker gives it.

- When a part ends by itself, with an error, without one or by a panic, the app stops, and the error names the part. No app goes on with half of itself gone.
- The stop has one order. A part that others hand their work to is told after they have ended, so the last line of a history is written before its store closes.
- The stop takes eight seconds at most. The error names each part that still runs then, and nothing is closed under it.

Consider [`errgroup`](https://pkg.go.dev/golang.org/x/sync/errgroup) if your goroutines finish a piece of work and then return.

## Install

```sh
go get github.com/cplieger/go/core@latest
```

## Usage

```go
lifecycle.Begin(nil, "myapp", version) // the first line, once the logger stands

ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
defer stop()

err := lifecycle.Run(ctx, lifecycle.Config{
	Drain: status.BeginDrain, // /readyz answers 503 from here on
	Parts: []lifecycle.Part{
		{Name: "ports", Run: servePorts},
		{Name: "backups", Run: backups.Nights},
		{Name: "releases", Run: watchReleases, Optional: true},
		{Name: "history", Run: recorder.Run, Last: true},
	},
	Close: []func(context.Context) error{keys.Close, store.Close}, // the store first, then its keys
})
if err != nil {
	slog.Error("the app stopped", "stage", lifecycle.Stage(err), "error", err)
	os.Exit(1)
}
```

A part works until its context ends and then returns. To finish what it has begun, it has three quarters of the time.

An app that ends on purpose, for example to bring a backup back at the next start, ends the context it gave to `Run`. Then `Run` returns nil. A part that returns an error of yours ends the app as well, and `errors.Is` finds that error in what `Run` returns. It always writes an ERROR line, so an end on purpose goes by the context.

## The order of a stop

1. `Drain` is called.
2. Every part is told to stop, but not those with `Last`.
3. When they have ended, the parts with `Last` are told. They get at least a quarter of the time, however late the others are.
4. When all parts have ended, the functions in `Close` are called, the last one first.

`Within` changes the eight seconds. Set `stop_grace_period` in your compose file to at least two seconds more. When the time is over, `Run` returns a `*LateError` with the names of the parts that still run, and calls nothing in `Close`. The name is `drain` or `close` when one of these functions was late. End the process then.

## Log events

`Run` returns what ended the app, and the app logs it as its last line. When a part ended the app, that end is in the log before the stop begins. So it is there too when Docker ends the app before the stop is over. The line of `Begin` stands above it and says which version that was. These lines come from the package itself:

| Event | Level | Fields |
| --- | --- | --- |
| `lifecycle.app.started` | INFO, from `Begin` | `app`, `version` |
| `lifecycle.part.ended` | ERROR, for the part that ends the app, before the stop begins. Others that end by themselves before they are told to stop are in the error of `Run` alone. WARN, for a part with `Optional` | `stage`, `error` |
| `lifecycle.part.cut` | WARN, for a part that the stop interrupted in a call, such as a last write | `stage`, `error` |
| `lifecycle.part.panicked` | ERROR | `stage`, `panic_type`, `stack`, never the value |

## API

- `Begin` logs which app and which version starts, at INFO. Call it as soon as the logger stands.
- `Run` runs the parts of a `Config` until its context or one of them ends.
- `Part` has a `Name`, a `Run`, and the two marks `Last` and `Optional`.
- `EndedError` names the part that ended the app, and `LateError` those that did not stop in time.
- `Stage` turns such an error into the word for the field `stage`.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/core/lifecycle).

## Contributing

Issues and pull requests are welcome. The [shared contributing rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) apply.

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](../LICENSE).
