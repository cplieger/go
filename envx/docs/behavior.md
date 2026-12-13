# Behavior contract

This page lists the guarantees envx gives a caller, for a developer deciding how each getter treats a value. The package documentation on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/envx/v3) has the full text of each symbol.

## Keys

Every getter takes the variable's name as a `Key`. A plain `string` variable in a key position does not compile. An untyped string literal converts to `Key` without a cast, so at a literal call site the guard is a check on first use.

That check panics when a `Key` is not an environment-variable name. The grammar is `[A-Za-z_][A-Za-z0-9_]*`, never empty, and the panic message quotes the name, capped at 64 bytes:

```text
panic: envx: "APP LISTEN" is not an environment variable name
```

The grammar is narrower than what an operating system accepts, on purpose. A typo such as `APP LISTEN` or `app.listen`, or a badly built dynamic name, then fails the first time it is read, usually at startup. Without the panic, it would read as a variable nobody can set, and the getter would return its default forever.

The value of a variable never causes a panic. Only the name can, and the name comes from the code. An injected `Source` can panic too, as [Injected environment](#injected-environment) says.

## Values

- Empty equals unset. Compose files and CI matrices often write `KEY=` for a setting left blank, and every getter treats that as absent. Use `os.LookupEnv` when the difference matters. The one blank value envx reports on its own is a blank `KEY_FILE`, described under [Secrets](#secrets).
- `String` returns the value, empty when the variable is unset. It takes no default, so there is no argument order to get wrong. Compose the default with `cmp.Or(envx.String("K"), "default")`. It does not trim, because whitespace can matter in a free-form string, so a whitespace-only value counts as set.
- `Bool`, `Int` and `Duration` take a default whose type differs from the key's, so a swapped call does not compile.
- `Bool` accepts `true`, `1`, `yes`, `on`, `false`, `0`, `no` and `off`, in any letter case, after trimming surrounding whitespace.
- `Int` parses the trimmed value with `strconv.Atoi`.
- `Duration` parses the trimmed value with `time.ParseDuration`, so `30s`, `6h` and `1h30m` work. A bare number without a unit is rejected, because `30` means seconds in one tool and minutes in another.

## Malformed values

No warning or error carries a malformed value, or any part of one. An operator can set a token on the wrong variable, and envx cannot tell a secret from a setting. So it names the variable and the form it wants, in fixed words. The operator reads the value where it is set.

A tolerant getter returns its default for a malformed value and logs one warning through `slog.Default()`, the event `envx.value.malformed` listed under [Log events](#log-events). The warning carries the `key`, the `reason` and the `fallback` used, so a deployment typo shows in the logs instead of silently changing behavior. A malformed value never stops the program. `Secret` never goes through this warning.

The strict getters hand the result to the caller and never log:

| State | `BoolStrict`, `IntStrict`, `DurationStrict` |
| --- | --- |
| Unset or empty | `(zero, false, nil)` |
| Malformed | `(zero, false, err)` |
| Valid | `(v, true, nil)` |

Read `ok`, not the value, to tell a variable set to `false` or `0` from one that is not set.

The error reads `environment variable KEY: malformed value: REASON`, and the warning's `reason` is the same text:

| Getter | Reason |
| --- | --- |
| `Bool`, `BoolStrict` | `want true/1/yes/on or false/0/no/off` |
| `Int`, `IntStrict` | `want a base-10 integer such as 8080`, or `out of range for an integer` for a number that does not fit an `int` |
| `Duration`, `DurationStrict` | `want a Go duration such as 30s or 1h30m` |

The error wraps nothing, so `errors.As` and `errors.Unwrap` reach no parser error, whose fields hold the input. No `fmt` verb, `slog` handler or `encoding/json` shows the value.

A tolerant getter and its strict variant share one parser, so they accept exactly the same values. Only the policy for a malformed value differs.

## Required values

`Require` returns the value, or a `*MissingError` carrying the `Key` when the variable is unset or empty. Detect it with `errors.As`. It never exits, so a caller can collect every missing variable and fail once.

## Secrets

`Secret` follows the Docker secrets convention. When `KEY_FILE` is present in the environment, even empty, the secret comes from the file that variable names, or the call fails, whatever `KEY` holds. Otherwise it returns `KEY`, or a `*MissingError` when `KEY` is unset or empty too. It reads `KEY` and then `KEY_FILE`, once each, before it opens anything.

The value comes back as a [`masked.Secret`](https://github.com/cplieger/go/tree/main/masked), never a `string`, so no `fmt` verb, `slog` handler or `encoding/json` shows it. Hold the `masked.Secret` and call `Reveal()` only where the value is sent, such as in an `Authorization` header. Every error path returns the zero `Secret`, so handle the error before the value. Only a `*MissingError` means the secret is absent, with `SecretSourceNone` from `SecretWithSource`. A zero `Secret` also comes back for a blank `KEY_FILE` or an unreadable file, so `IsZero()` alone never means absent.

- A `KEY_FILE` that is present but empty or only whitespace returns `ErrBlankSecretFilePath`, whatever `KEY` holds, and no file is opened. Compose writes an empty value for an unset variable it interpolates, so `AUTH_TOKEN_FILE: ${TOKEN_PATH}` with `TOKEN_PATH` unset reaches the app as a blank `AUTH_TOKEN_FILE`. Reading `KEY` instead would start the app on a value the operator did not choose, or with no secret at all. That matters where a missing secret means an open endpoint.
- The file is opened once, without waiting, then checked and read through that handle, so replacing the path cannot redirect the read. The content is returned only after the file closes cleanly, so a failed close returns an error and no secret.
- Only a regular file is read. A FIFO, a directory or a device is refused at once as unreadable, so a FIFO with no writer cannot hang startup. Symlinks are followed, so a Kubernetes secret's link reaches its file. The read is capped at 1 MiB. A file that grows past the cap during the read is refused rather than cut short.
- The path must already be clean and must have no `..` component, a rule from [pathinside](https://github.com/cplieger/go/tree/main/pathinside). Two dots inside a name, as in `/run/secrets/key..v2`, are allowed.
- `KEY` comes back exactly as set. The file's content comes back with at most one trailing line ending removed, `\n` or `\r\n`. That is because `echo` or an editor writes one after the value.
- Edge spaces, tabs, non-breaking spaces and a second trailing newline are part of the secret and stay. So a secret that itself ends in a newline is written to the file with a second one. A secret that ends in a lone `\r` is written with no line ending after it, or with a full `\r\n`. A `\n` alone after it would make one `\r\n` that is removed whole. Written so, a credential gets the same answer from either channel.
- A file whose content is empty or only whitespace returns `ErrBlankSecretFile`, because that is a broken mount rather than a secret. A caller's allow-empty policy can then treat a blank file and a blank `KEY` alike.
- Errors name the key and `KEY_FILE`, never the file path or the secret value. That holds for `Error()`, every `fmt` verb, `slog` output and every error `errors.Unwrap` or `errors.As` reaches. It holds given an injected opener's errno values are genuine reason codes, as below.

  An operator can set `KEY_FILE` to the secret itself by mistake, and a path in the error would then put the secret in the log. For a refused open, stat, read or close, the message names the step and the reasons envx keeps. An example is `secret AUTH_TOKEN from AUTH_TOKEN_FILE: secret file could not be read: open: permission denied`. The message names `unrecognized reason` when envx keeps none.

Each way a present `KEY_FILE` can be unusable has its own error value, matched with `errors.Is`: `ErrBlankSecretFilePath`, `ErrSecretFilePathRejected`, `ErrSecretFileTooLarge`, `ErrSecretFileGrew`, `ErrSecretFileUnreadable` and `ErrBlankSecretFile`. A caller can report why the file failed without matching error text.

`ErrSecretFileUnreadable` keeps the operating system's reason reachable with `errors.Is`. That reason is the first `syscall.Errno` in the failed call's error, and each of `fs.ErrNotExist`, `fs.ErrPermission`, `fs.ErrExist`, `fs.ErrInvalid`, `fs.ErrClosed` and `os.ErrDeadlineExceeded` it matches. Nothing else of that error is kept, not its text, its fields or its type. So `errors.As` finds no `*fs.PathError` and no other error type an injected opener returned.

What stays observable is the class, the standard reasons and each `syscall.Errno` value as it was returned. `errors.As` finds the `Errno`, and one the platform does not name shows as its number in the message. An injected opener must therefore return genuine reason codes, never one derived from the path or the content. For a FIFO, a directory or a device the message reads `not a regular file (mode ...)`.

`SecretWithSource` also returns the channel that answered, `SecretSourceFile`, `SecretSourceEnv` or `SecretSourceNone`. It returns `keySet` too, which is true when `KEY` is present in the environment, as `os.LookupEnv` reports it, even when empty. It reports both on the error paths too. So a caller can warn that a `KEY` it also set was ignored in favor of `KEY_FILE` without reading the environment again.

`SecretFilePath` returns the path `KEY_FILE` names, for an app that reads the file itself, such as on every use to follow a rotated secret. It applies the blank and path checks above with the same errors, opens nothing, and returns `("", false, nil)` when `KEY_FILE` is absent.

## Outbound proxy

`Proxy(build)` reads the outbound proxy settings once: `http_proxy`, `https_proxy` and `no_proxy`. Each falls back to its uppercase form (`HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY`) when the lowercase one is empty or unset. That is the order `golang.org/x/net/http/httpproxy` reads them in from x/net v0.58.0 ([golang/go#79656](https://go.dev/issue/79656)). Go 1.27's `net/http` still reads uppercase first.

`Proxy` passes the three values to `build`, an unset one as an empty string, and when `build` succeeds returns what it returns. The envx package parses no proxy URL. Pass `httpclient.ProxyFunc`, which validates the values and returns the chooser `http.Transport.Proxy` takes. So an app's wiring is `proxy, err := envx.Proxy(httpclient.ProxyFunc)`.

A refusal from `build` names the key behind it. `Proxy` calls `build` again with one value at a time, in the order above, and the first value refused alone gives `environment variable https_proxy: <reason>`. So `build` must have no side effects, as `httpclient.ProxyFunc` has none.

A refusal no single value causes names every key that supplied a value (`environment variable http_proxy, NO_PROXY: <reason>`), and one with no key set reads `outbound proxy settings: <reason>`. It never shows `build`'s error text, since a proxy URL can carry a password and a parser's text can echo it in any spelling. `<reason>` is what `build`'s error answers through a `ProxyReason() string` method, copied unchanged. The method is found with `errors.As` through wrapped and joined errors. An error with no such method, or an empty answer, reads `not a valid proxy setting`.

A parser's `ProxyReason` must answer a fixed text that holds no setting, as `httpclient.ProxyError`'s does, since envx shows it as it is. The refusal wraps nothing, and `Proxy` returns the zero value with it: log the refusal or return it as it is. `Source.Proxy` reads through the injected `Lookup`, so a test passes a map.

## Injected environment

`Source{Lookup: lookupenv}` carries every getter, the strict getters, `Require` and the secret calls as methods over the lookup you inject. An example is the `lookupenv` of a `run(os.Args, os.LookupEnv)` main. `os.LookupEnv` fits `Lookup` as it is, and a map fits as `func(k string) (string, bool) { v, ok := m[k]; return v, ok }`. `Lookup` reports presence, which the secret calls need to tell an absent `KEY_FILE` from a blank one.

`Lookup` must keep `os.LookupEnv`'s contract. A value reported with `ok` false panics on first use, naming the variable and never the value. Reading it as absent would let a configured `KEY_FILE` fall through to `KEY`.

A secret call reads `KEY` and `KEY_FILE` once each, both before it opens anything. So `Lookup` must answer from one stable environment while the call runs. The process environment is stable unless the app calls `os.Setenv` at the same time.

`Open` replaces the opener the secret calls use, such as with a test's in-memory files. A nil `Open` opens the file read-only without waiting. It returns a file or an error, as `fs.FS.Open` does. A `Source` with a `Lookup` never reads the process environment, and one with an `Open` never opens a file any other way.

envx recovers no panic from `Lookup`, `Open` or the file `Open` returned, so a panic there reaches the caller.

envx reads their errors with `errors.Is` and `errors.As`. So a typed nil pointer error, such as a nil `*fs.PathError`, panics when its `Is` or `Unwrap` method dereferences it. An error whose `Unwrap` loops back on itself does not return. Both happen as anywhere else those functions meet such an error.

The zero `Source` reads the process environment and opens files through the operating system. The package-level functions are the zero `Source`'s methods, so both forms run the same parsers, trim rules, warnings and key checks.

## Log events

envx logs one event, through `slog.Default()`. Its message is the event name, and an alert or a log query can key on it.

| Event | Level | Fields | When |
| --- | --- | --- | --- |
| `envx.value.malformed` | WARN | `key`, `reason`, `fallback` | `Bool`, `Int` or `Duration` read a malformed value and returned the default |

## State

envx keeps no state, starts no goroutines and reads nothing when it is imported. It reads the process environment only when a getter is called.
