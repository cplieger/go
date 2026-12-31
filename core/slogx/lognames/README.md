# lognames

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/core/slogx/lognames.svg)](https://pkg.go.dev/github.com/cplieger/go/core/slogx/lognames) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=core%2Fgo.mod)](https://github.com/cplieger/go/blob/main/core/go.mod)

lognames is a test that reads your program's source and refuses a log line whose message is no name.

A message such as `store.export.failed` never changes with the case, so an alert and a search can rely on it. What changes stands in fields. It works for lines written with Go's `log/slog`, uses only the standard library, and is licensed under Apache-2.0.

## Install

```sh
go get github.com/cplieger/go/core@latest
```

## Usage

One test for the whole program:

```go
func TestLogNames(t *testing.T) { lognames.Check(t, "../..") }
```

It passes for this line:

```go
slog.Error("store.export.failed", "error", err, "detail", "make room on the disk, the next export runs tonight")
```

Name the page that lists your lines, and the test keeps it complete: each name stands there in code marks, and no row of a table begins with a name that is gone, as long as the program has another line of that area:

```go
func TestLogNames(t *testing.T) { lognames.Check(t, "../..", "../../docs/logs.md") }
```

It names the file and the line of each of these:

```go
slog.Error("could not export the store")          // no name
slog.Error("store." + event)                      // put together while the program runs
slog.Error("store.export.failed", "detail", err.Error()) // the text of an error, which belongs into error
```

- A name has at least two words, lower case, with a dot between them: `<area>.<object>.<event>`.
- The sentence for a person stands in `detail`, where the name does not say it by itself. A function of your own can make it, as in `adviceFor(err)`.
- Tests, a file that imports `testing`, and the folders `testdata`, `vendor` and `node_modules` are left out.
- A folder without a single log line fails the test, since the path is wrong then.

### What it takes for a log line

- **A logger is known by its type or its name:** a parameter, a field or a variable of a type such as `*slog.Logger`, and else anything called `log`, `logger`, `slog` or `...Log`. So `s.toasts.Error("could not save")` is none.
- **Anything else counts by the form of the call:** `InfoContext` and its like, or a constant message with the name of a field after it.
- **`Log` of a [`slogx.Limited`](../README.md)** is a line too. Its message is the fifth argument.

### Where the name may come from

- A constant, also of another package of the program, or several put together.
- A parameter. The check then looks at the callers in the same package, for a function, a function in a variable or a field, and a method. Of a method it has to know the type it is called on, unless the method is lower case and the only one of its name.
- The field of a struct, as in `for _, w := range warnings { log.Warn(w.event) }`. The check then looks at each `warning{event: "store.opened"}` of the program, but not for one that leaves the field out. It has to know the type of `w`, or `event` has to be a field of one struct alone.

Any other message is refused, such as one in a local variable, since nobody can tell its name from the source. Write the log line where the name is, or hand the name to a helper.

## API

- `Check` reports each such line below a folder as a failure of the test, and each difference to the pages you name.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/core/slogx/lognames).

## Contributing

Issues and pull requests are welcome. The [shared contributing rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) apply.

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](../../LICENSE).
