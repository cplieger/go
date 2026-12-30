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
- The sentence for a person stands in `detail`, where the name does not say it by itself.
- A helper of your own that passes a message on is followed to its callers in the same package.
- Tests, a file that imports `testing`, `testdata` and `vendor` are left out.
- A message in a variable is refused when a field follows it. Without one, `log.Info(x)` can be a method of anything, and is left alone.
- So is a method of a parameter whose type has no `Log` in its name, such as `f.Warn(code)` for a `f *Finding`.
- A name that comes out of a table is seen when the row calls a small helper with it, such as `told("auth.passkey.added")`.
- A folder without a single log line fails the test, since the path is wrong then.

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
