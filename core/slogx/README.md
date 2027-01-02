# slogx

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/core/slogx.svg)](https://pkg.go.dev/github.com/cplieger/go/core/slogx) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=core%2Fgo.mod)](https://github.com/cplieger/go/blob/main/core/go.mod)

slogx gives every Go service the same `log/slog` setup in one call, with JSON or text output, UTC timestamps, a level you can change at run time and `LOG_LEVEL` parsing. It supports Linux only.

It replaces the handler, level and timestamp code each Go service otherwise writes at startup, and it installs the standard library's `TextHandler` and `JSONHandler`. Its `capture` subpackage records log output for tests. It uses only the standard library and is licensed under Apache-2.0.

## Why use it

slogx is built for Go services and containers that log through `log/slog` and want the same logger setup in every app.

- `Setup` installs JSON, or logfmt text where a person wants it, with each record's timestamp in UTC whatever the container's time zone.
- It returns the `*slog.LevelVar` behind the level and a `*FormatVar` behind the form. You can install the logger before config is read and set both later, or change them while the app runs.
- `ParseLevel` accepts `warning` as well as slog's own level names and offsets such as `warn+1`. It reports a bad value for your app to warn about.
- `capture` passes the `testing/slogtest` handler checks and folds `Logger.With` attributes into each record. `capture.Default` restores the default logger and the `log` package's output after each test.

Consider [tint](https://github.com/lmittmann/tint) if you want colorized logs in a terminal. It is a zero-dependency `slog.Handler` that writes tinted output and takes options in the shape of `slog.HandlerOptions`.

## Install

```sh
go get github.com/cplieger/go/core@latest
```

## Usage

The common case parses `LOG_LEVEL` and `LOG_FORMAT` and installs the default logger. Parse first, install, then warn about a bad value, so the warning goes through the new handler:

```go
lvl, ok := slogx.ParseLevel(os.Getenv("LOG_LEVEL"), slog.LevelInfo)
format, formatOK := slogx.ParseFormat(os.Getenv("LOG_FORMAT")) // JSON unless somebody asks for text
slogx.Setup(slogx.Options{Level: lvl, Format: format})
if !formatOK {
	slog.Warn("config.log_format.invalid", "var", "LOG_FORMAT", "default", "json")
}
if !ok {
	// Log the variable's name, never its value, which a bad env expansion could fill with a secret.
	slog.Warn("config.log_level.invalid", "var", "LOG_LEVEL", "default", "info")
}
```

A title from a stranger can hold characters that move your terminal's cursor or turn the direction of the text. Neither form shows them: every character that does not print stands as a code such as `\u202e`, the joiners inside some emoji and every space but the plain one too. A program that reads a JSON line gets the same characters back. A duration that is an attribute of its own reads `1m0s` in both forms, where `log/slog` alone writes a number of nanoseconds into JSON. Inside a list or a struct it is that number, so give each one an attribute.

A value whose type has a `String` method, and none for JSON, stands as that text in both forms. `log/slog` alone would write its fields into JSON, also of a type that hides a secret in `String`. Inside a list or a struct this still holds: give a type that hides something a `MarshalText` too, or use [`masked.Secret`](../masked/README.md). Text shows every field of a struct, also one that JSON leaves out for its `json:"-"` or because it is not exported, and does not ask `MarshalJSON`. So a type that hides something has both `String` and `MarshalText`, whichever form your app begins with: somebody can change it.

Install a handler before config is read, so warnings from loading config still print, then set the level once it is known. What `Setup` returns also changes the level and the form at run time, from the app's settings:

```go
lv, form := slogx.Setup(slogx.Options{}) // Info and JSON, on stderr

cfg := loadConfig() // may log warnings, which emit at Info
lvl, _ := slogx.ParseLevel(cfg.LogLevel, slog.LevelInfo)
lv.Set(lvl)

// later, from a settings toggle:
func setDebug(on bool) {
	if on {
		lv.Set(slog.LevelDebug)
	} else {
		lv.Set(slog.LevelInfo)
	}
}

func setForm(f slogx.Format) { form.Set(f) } // every logger follows, from its next line on
```

`With` writes its values in both forms at once, so that a logger can follow. Hand it values that do not change afterwards.

When you build your own handler options, add `UTCTime` to get UTC timestamps:

```go
h := slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{ReplaceAttr: slogx.UTCTime})
```

A line that would repeat on every request, such as a refused connection, goes through one `Limited` that lives as long as the server. Log the errno text of an OS error with `Reason`, never the error itself:

```go
var refusals = slogx.NewLimited(time.Minute, 1024)

refusals.Log(ctx, logger, slog.LevelWarn, strconv.Itoa(uid), "refused a connection", "uid", uid, "reason", slogx.Reason(err))
```

The examples for `ParseLevel`, `ParseFormat` and `capture.New` on pkg.go.dev run as tests.

## API

- `Setup(Options) (*slog.LevelVar, *FormatVar)` builds a handler, installs it as slog's default and returns what changes its level and its form. Each call replaces the default logger. It also routes the `log` package's output through the new handler. The handler replaces the bytes a server sent in net/http's `Unsolicited response received on idle HTTP channel` line with their count, because net/http writes that line on the `log` package and no option of net/http reaches it. A handler you build with only `UTCTime` does not. `NewHandler(Options) (slog.Handler, *slog.LevelVar, *FormatVar)` does the same without installing it.
- `Options{Output, Format, Level, Cause, Errors, AddSource}` has a usable zero value, JSON at Info. With `Cause`, a line that is given an error value as `error` gets a `cause` with a short word, such as `refused`, so that a search finds it whatever the sentence says. An app that calls other servers passes `httpclient.CauseWord`. `Errors` is told the name of each line at ERROR, or `other` for a line that has none, so an app can count them. measure's [`NewErrorsLogged`](../../measure/README.md#patterns) is the counter for it. One `Output` takes every level, and a nil `Output` means stderr for both formats.
- `Format` is `JSON`, the default, or `Text` for logfmt. Any other value makes `NewHandler` and `Setup` panic, and `ParseFormat` returns only those two. It is written and read as `text` or `json`, in a settings file as well. `FormatVar` changes it with `Set` for every logger made from the handler, and tells it with `Format`.
- `ParseLevel(raw, def)` and `ParseFormat(raw)` trim the input and ignore case. `ParseLevel` returns `(def, true)` for an empty string and `(def, false)` for a value it does not know. `ParseFormat` returns `JSON` in both cases, with `true` and `false`. `ParseLevel` maps `warning` to `warn`, so `warning+1` parses like `warn+1`.
- `UTCTime(groups, attr)` is the `ReplaceAttr` that renders a record's time in UTC. It rewrites every top-level `time` attribute holding a `time.Time`, yours included, and a `time` attribute inside a group keeps its own time zone.
- `PanicAttrs(v)` returns the two attributes to log about a recovered value. `panic_type` is its Go type. `stack` reads one `function file:line` line per frame, as `Frames` renders it, starting at your deferred function. It never renders the value. Call it directly from the deferred function that recovered.
- `Frames(skip)` returns the calling goroutine's frames, one `function file:line` line each, such as `example.com/app/store.(*DB).Put db.go:42`. Files are base names, and no line carries argument words or a `runtime` frame. `skip` counts the way `runtime.Callers` does, from your call, so 1 starts at the function that calls `Frames`.
- `Reason(err)` returns the text of the first `syscall.Errno` in err's tree, such as `no such file or directory`, or an empty string. It never returns err's own text, which can hold a path or a host. On Unix an errno Go has no name for reads `errno N`, with N in decimal.
- `NewLimited(every, maxKeys)` returns a `Limited`, whose `Log(ctx, logger, level, key, msg, args...)` writes a repeating line once per key per window at your level. The key's next line carries `suppressed=<n>`. The key is never logged. Past `maxKeys` keys, new keys share one overflow window, so the map holds at most `maxKeys` keys of the length you pass. A count from the overflow window spans many keys and reads `suppressed=<n> overflow=true`. The `Limited` godoc covers which line carries it and the test clock.
- The `capture` types are covered below.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/core/slogx). Releases follow semantic versioning.

## Testing with capture

The `slogx/capture` subpackage records log output so a test can assert on it without a hand-written buffer handler. Import it only from `_test.go` files. It is a separate package, so its `testing` import never reaches a production build.

For code that logs through `slog.Default()`, `capture.Default(t)` installs a recorder. When the test ends, it restores the previous default logger and the `log` package's output and flags. `capture.SwapDefault(t, logger)` does the same for a logger you build yourself, such as one writing to a buffer. A test that uses either must not call `t.Parallel`.

```go
func TestWarnsWhenFull(t *testing.T) {
	rec := capture.Default(t)

	checkDisk() // logs through slog.Default()

	if rec.Count("disk almost full") != 1 {
		t.Errorf("want one warning, got %d", rec.Count("disk almost full"))
	}
}
```

For code that takes an injected `*slog.Logger`, `capture.New()` returns a logger and its recorder and leaves the global default alone, so the test can run in parallel:

```go
logger, rec := capture.New()
c := NewComponent(WithLogger(logger))
// ... exercise c, then assert on rec.Contains / Count / CountExact / Messages / Records
```

The recorder has message checks such as `Count`, `CountExact` and `CountLevel`, attribute checks such as `AttrValue` and `HasAttr`, and `Records()` for anything else. Each stored record matches what the standard `TextHandler` or `JSONHandler` would write, including attributes added with `Logger.With` and groups added with `Logger.WithGroup`. [Testing log output with capture](docs/capture.md) explains which check to use and how messages and values match.

## Unsupported by design

These are deliberate non-goals. The library does one job, installing the standard slog handler, and stays small on purpose.

| Feature | Rationale |
| --- | --- |
| A custom `slog.Handler` implementation | `slogx` composes the standard `Text` and `JSON` handlers. For different formatting, write your own handler and put `UTCTime` in its options. |
| Secret redaction or attribute scrubbing | Each call site keeps secrets out. Log `token_set=true` instead of the token. A blanket redacting ReplaceAttr gives false confidence. |
| Audit-event schemas | An audit log with actor, action and outcome is domain policy for the app. |
| `LOG_LEVEL` or any other env-var name | `ParseLevel` takes a string. The app owns which environment variable it reads and its default. |
| Per-app attribute conventions | Base attributes such as `slog.With("service", ...)`, key names and message wording are the app's choice. Call `.With` on the logger `Setup` installs. |
| A logging facade or leveled wrapper types | `slog` is the interface. `slogx` configures it and leaves `slog.Logger` unwrapped. |

## Documentation

- [Testing log output with capture](docs/capture.md) is for a developer writing assertions on log output.
- [Upgrading](docs/migrating.md) lists what each change asks you to edit.

## Contributing

Issues and pull requests are welcome. The [shared contributing rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) apply.

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](../LICENSE).
