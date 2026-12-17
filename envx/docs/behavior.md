# Behavior contract

This page lists the guarantees envx gives a caller, for a developer deciding how each getter treats a value. The package documentation on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/envx/v3) has the full text of each symbol.

## Keys

Every getter takes the variable as a `Key`, and a `Key` names something a developer wrote. `envx.K("APP_LISTEN")` takes only a Go constant. Its parameter type is unexported, so a `string` variable does not convert to it in a direct call. A generic adapter or reflection can still pass one, so the constant-only rule for `K` and `KeyOf` holds where your Go gate checks that each is a direct call with a constant first argument. `Key.String` returns the name, for an app's own log line.

`envx.KeyOf(prefix, name)` takes a constant prefix and a name from configuration, such as one secret per configured provider, as in `envx.KeyOf("SECRET_", strings.ToUpper(provider))`. The name must be 1 to 32 bytes of `[A-Za-z0-9_]`, and the whole key a variable name. Otherwise `KeyOf` returns an error that holds neither the prefix nor the name. With the gate check above, every error, panic and log line then names code or a short, bounded configuration name, never a value read at run time.

`K` panics when its name is not an environment-variable name. The grammar is `[A-Za-z_][A-Za-z0-9_]*`, never empty. A key is usually a package variable, so the panic comes when the package loads. The panic message gives the name's length in bytes and the position of its first byte outside the grammar, counted from 1, and never the name itself, since a pasted credential is name-shaped too. An empty name has its own message. For the name `APP LISTEN`:

```text
panic: envx: a Key of 10 bytes is not an environment variable name: byte 4 breaks [A-Za-z_][A-Za-z0-9_]*
```

The grammar is narrower than what an operating system accepts, on purpose. A typo such as `APP LISTEN` or `app.listen` then fails where the key is made. Without the panic, it would read as a variable no deployment sets, and the getter would return its default forever. The zero `Key{}` panics in every getter, before anything is read.

The value of a variable never causes a panic. Only a `K` name can, and that name is a constant. An injected `Source` can panic too, as [Injected environment](#injected-environment) says.

## Values

- Empty equals unset, except in the secret calls. Compose files and CI matrices often write `KEY=` for a setting left blank, and every other getter treats that as absent. Use `os.LookupEnv` when the difference matters. A secret call reads only both variables unset as absent: a blank `KEY_FILE`, an empty `KEY` beside an unset `KEY_FILE` and a secret with no visible character are errors, described under [Secrets](#secrets).
- `String` returns the value, empty when the variable is unset. It takes no default, so there is no argument order to get wrong. Compose the default with `cmp.Or(envx.String(envx.K("APP_NAME")), "default")`. It does not trim, because whitespace can matter in a free-form string, so a whitespace-only value counts as set.
- `Bool`, `Int` and `Duration` take a default whose type differs from the key's, so a swapped call does not compile.
- `Bool` accepts `true`, `1`, `yes`, `on`, `false`, `0`, `no` and `off`, in any letter case, after trimming surrounding whitespace.
- `Int` parses the trimmed value with `strconv.Atoi`.
- `Duration` parses the trimmed value with `time.ParseDuration`, so `30s`, `6h` and `1h30m` work. A bare number without a unit is rejected, because `30` means seconds in one tool and minutes in another; `0`, `+0` and `-0` are accepted as zero, as `time.ParseDuration` accepts them.

## Malformed values

No warning or error carries a malformed value, or any part of one. An operator can set a token on the wrong variable, and envx cannot tell a secret from a setting. So it names the variable and the form it wants, in fixed words. The operator reads the value where it is set.

A tolerant getter returns its default for a malformed value and logs one warning through `slog.Default()`, the event `envx.value.malformed` listed under [Log events](#log-events). The warning carries the `key` and the `reason`, so a deployment typo shows in the logs instead of silently changing behavior. It does not carry the default, which an app can build from data. The app's own docs list its defaults. A malformed value never stops the program. `Secret` never goes through this warning.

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

`Secret` follows the Docker secrets convention. When `KEY_FILE` is present in the environment, even empty, the secret comes from the file that variable names, or the call fails, whatever `KEY` holds. Otherwise it returns `KEY`, or a `*MissingError` when `KEY` is unset too. A `KEY` set to the empty string is `ErrBlankSecret`, not absence: compose sets `AUTH_TOKEN: ${UNSET}` to the empty string when `UNSET` is undefined, and an app that reads absence as "feature off" would start with it off. It reads `KEY` and then `KEY_FILE`, once each, before it opens anything.

When `KEY` and `KEY_FILE` are both present in the environment, empty values included, `KEY` is ignored, and each call logs `envx.secret.key_ignored` once at WARN, naming both variables and never a value. A `FileOnly()` read refuses a non-empty `KEY` before that, as [File-only secrets](#file-only-secrets) says. The warning comes before the path is checked or the file read, so it is logged even when the file then fails. The event is listed under [Log events](#log-events).

The value comes back as a [`masked.Secret`](https://github.com/cplieger/go/tree/main/masked), never a `string`, so no `fmt` verb, `slog` handler or `encoding/json` shows it. Hold the `masked.Secret` and call `Reveal()` only where the value is sent, such as in an `Authorization` header. Every error path returns the zero `Secret`, so handle the error before the value. Only a `*MissingError` means the secret is absent, with `SecretSourceNone` from `SecretWithSource`. A zero `Secret` also comes back for a blank `KEY_FILE` or an unreadable file, so `IsZero()` alone never means absent.

- A `KEY_FILE` that is present but empty or only whitespace returns `ErrBlankSecretFilePath`, whatever `KEY` holds, and no file is opened. Compose writes an empty value for an unset variable it interpolates, so `AUTH_TOKEN_FILE: ${TOKEN_PATH}` with `TOKEN_PATH` unset reaches the app as a blank `AUTH_TOKEN_FILE`. Reading `KEY` instead would start the app on a value the operator did not choose, or with no secret at all. That matters where a missing secret means an open endpoint.
- The file is opened once, without waiting, then checked and read through that handle, so replacing the path cannot redirect the read. The content is returned only after the file closes cleanly, so a failed close returns an error and no secret.
- Only a regular file is read. A FIFO, a directory or a device is refused at once as unreadable, so a FIFO with no writer cannot hang startup. Symlinks are followed, so a Kubernetes secret's link reaches its file. The read is capped at `MaxSecretFileBytes`, 1 MiB. A file that grows past the cap during the read is refused rather than cut short.
- The path must already be clean and must have no `..` component, a rule from [pathinside](https://github.com/cplieger/go/tree/main/pathinside). Two dots inside a name, as in `/run/secrets/key..v2`, are allowed.
- A secret with no visible character returns `ErrBlankSecret`, from either channel. Such a value holds only whitespace, format characters such as a byte-order mark or a zero-width space, and variation selectors. It is a broken mount or a paste nobody can type, not a secret. A blank `KEY` is refused too, so `KEY="   "` no longer starts the app.
- A secret with a visible character comes back verbatim, padding and invisible characters included, so a caller's own check on edge whitespace still sees them. `KEY` comes back exactly as set. The file's content comes back with at most one trailing line ending removed, `\n` or `\r\n`. That is because `echo` or an editor writes one after the value.
- Edge spaces, tabs, non-breaking spaces and a second trailing newline are part of the secret and stay. So a secret that itself ends in a newline is written to the file with a second one. A secret that ends in a lone `\r` is written with no line ending after it, or with a full `\r\n`. A `\n` alone after it would make one `\r\n` that is removed whole. Written so, a credential gets the same answer from either channel.
- Errors name variables, never the file path or the secret value. That holds for `Error()`, every `fmt` verb, `slog` output and every error `errors.Unwrap` or `errors.As` reaches. It holds given an injected opener's errno values are genuine reason codes, as below.

  An operator can set `KEY_FILE` to the secret itself by mistake, and a path in the error would then put the secret in the log. For a refused open, stat, read or close, the message names the step and the reasons envx keeps. The message names `unrecognized reason` when envx keeps none.

Each error ends with its fix, naming the variables the operator changes and only the ones the read accepts:

| Failure | Error value | Message |
| --- | --- | --- |
| Neither variable set | `*MissingError` | `required environment variable is missing: KEY; set KEY or KEY_FILE` |
| Empty `KEY`, `KEY_FILE` unset | `ErrBlankSecret` | `secret KEY: secret is blank (no visible character); set KEY to the secret, or KEY_FILE to its file's path` |
| Blank `KEY_FILE` | `ErrBlankSecretFilePath` | `secret KEY from KEY_FILE: secret file path is blank; set KEY_FILE to the secret file's path, or unset it to use KEY` |
| Unclean path | `ErrSecretFilePathRejected` | `secret KEY from KEY_FILE: secret file path rejected (must be clean and contain no ".." path component); set KEY_FILE to a clean path` |
| Open, stat, read or close refused, or not a regular file | `ErrSecretFileUnreadable` | `secret KEY from KEY_FILE: secret file could not be read: open: permission denied; point KEY_FILE at a readable regular file` |
| Over the cap | `ErrSecretFileTooLarge` | `secret KEY from KEY_FILE: secret file exceeds the 1048576 byte limit; point KEY_FILE at the secret's own file` |
| Grew past the cap | `ErrSecretFileGrew` | `secret KEY from KEY_FILE: secret file grew past the 1048576 byte limit during read; point KEY_FILE at a file nothing is writing to` |
| Blank file | `ErrBlankSecret` | `secret KEY from KEY_FILE: secret file is blank (no visible character); point KEY_FILE at a file holding the secret` |
| Blank `KEY` | `ErrBlankSecret` | `secret KEY: secret is blank (no visible character); set KEY to the secret, or KEY_FILE to its file's path` |

So an app logs or returns the error as it is, with no remediation text of its own. Each error value is matched with `errors.Is`, so a caller can report why the secret failed without matching error text. `Require`'s `*MissingError` reads `required environment variable is missing: KEY`, with no fix.

`ErrSecretFileUnreadable` keeps the operating system's reason reachable with `errors.Is`. That reason is the first `syscall.Errno` in the failed call's error, and each of `fs.ErrNotExist`, `fs.ErrPermission`, `fs.ErrExist`, `fs.ErrInvalid`, `fs.ErrClosed` and `os.ErrDeadlineExceeded` it matches. Nothing else of that error is kept, not its text, its fields or its type. So `errors.As` finds no `*fs.PathError` and no other error type an injected opener returned.

What stays observable is the class, the standard reasons and each `syscall.Errno` value as it was returned. `errors.As` finds the `Errno`, and one the platform does not name shows as its number in the message. An injected opener must therefore return genuine reason codes, never one derived from the path or the content. For a FIFO, a directory or a device the message reads `not a regular file`, with no mode bits.

`SecretWithSource` also returns the channel that answered, `SecretSourceFile`, `SecretSourceEnv` or `SecretSourceNone`, on the error paths too.

### Optional secrets

`OptionalSecret(key)` returns `(masked.Secret, bool, error)` for a secret a deployment may leave out. `KEY` and `KEY_FILE` both unset is `(zero, false, nil)`; that is the only absence. Every other outcome is `Secret`'s, with `true` on success. So a `KEY_FILE` naming a missing or unreadable file is still an error, and a secret with no visible character is `ErrBlankSecret`.

A variable that is set but empty is an error here, as in every secret call, while envx's other getters read an empty variable as unset. Compose sets `AUTH_PASSWORD_FILE: ${UNSET}` to the empty string when `UNSET` is undefined, and reading that as absent would start the app with the secret's feature turned off, such as authentication. So an empty or whitespace-only `KEY_FILE` is `ErrBlankSecretFilePath`, and an empty `KEY` with `KEY_FILE` unset is `ErrBlankSecret`; a set `KEY_FILE` still wins over an empty `KEY`, with or without `FileOnly()`. `FileOnly()` reads the same absence, so an empty `KEY` beside an unset `KEY_FILE` fails there too, but an empty `KEY` beside a set `KEY_FILE` is ignored (see [File-only secrets](#file-only-secrets)). To leave the secret out, unset both variables.

### File-only secrets

`Secret` and `OptionalSecret` and their `Source` forms take options after the key. `FileOnly()` reads the secret from `KEY_FILE` alone, for a secret that must not sit in the environment, where `docker inspect` and every child process see it:

```go
key, err := envx.Secret(envx.K("GITHUB_APP_PRIVATE_KEY"), envx.FileOnly())
```

The checks run in this order. A non-empty `KEY` fails the call before anything is opened, since an operator who set it believes it is in effect: `secret from KEY_FILE: KEY is set, but this secret is read from KEY_FILE only; unset KEY and use KEY_FILE`. Then a set `KEY_FILE` decides, so an empty `KEY` beside it is ignored, with the `envx.secret.key_ignored` warning. Both variables unset is a `*MissingError` whose `Key` is `KEY_FILE` (`required environment variable is missing: KEY_FILE; set KEY_FILE`), and `OptionalSecret` answers `(zero, false, nil)` for it. An empty `KEY_FILE` is `ErrBlankSecretFilePath`, and an empty `KEY` beside an unset `KEY_FILE` is `ErrBlankSecret` (`secret from KEY_FILE: KEY is set but empty, and this secret is read from KEY_FILE only; unset KEY and use KEY_FILE`). Every other error names `KEY_FILE` alone: its message opens `secret from KEY_FILE:`, and a blank `KEY_FILE`'s fix drops `or unset it to use KEY`. The zero `SecretOption` changes nothing.

`SecretFilePath` returns the path `KEY_FILE` names, for an app that reads the file itself, such as on every use to follow a rotated secret. It applies the blank and path checks above with the same error values, opens nothing, and returns `("", false, nil)` when `KEY_FILE` is absent. It reads `KEY_FILE` alone, so its errors name `KEY_FILE` alone, as a file-only read's do.

## Outbound proxy

`Proxy(build)` reads the outbound proxy settings once: `http_proxy`, `https_proxy` and `no_proxy`. Each falls back to its uppercase form (`HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY`) when the lowercase one is empty or unset. That is the order `golang.org/x/net/http/httpproxy` reads them in from x/net v0.58.0 ([golang/go#79656](https://go.dev/issue/79656)). Go 1.27's `net/http` still reads uppercase first.

`Proxy` passes the three values to `build`, an unset one as an empty string, and when `build` succeeds returns what it returns. The envx package parses no proxy URL. Pass `httpclient.ProxyFunc`, which validates the values and returns the chooser `http.Transport.Proxy` takes. So an app's wiring is `proxy, err := envx.Proxy(httpclient.ProxyFunc)`.

A refusal from `build` names the key behind it. `Proxy` calls `build` again with one value at a time, in the order above, and the first value refused alone gives `environment variable https_proxy: not a valid proxy setting`. So `build` must have no side effects, as `httpclient.ProxyFunc` has none.

A refusal no single value causes names every key that supplied a value (`environment variable http_proxy, NO_PROXY: not a valid proxy setting`), and one with no key set reads `outbound proxy settings: not a valid proxy setting`. `Proxy` never reads `build`'s error, neither its text nor any reason it declares, since a proxy URL can carry a password and a parser can echo it in any spelling. Call the parser directly for its own reason, such as `httpclient.ProxyError`'s `Reason`.

The refusal wraps nothing, and `Proxy` returns the zero value with it: log the refusal or return it as it is. A panic in `build` is raised again as `envx: Proxy's build panicked`. `Source.Proxy` reads through the injected `Lookup`, so a test passes a map.

## Injected environment

`Source{Lookup: lookupenv}` carries every getter, the strict getters, `Require` and the secret calls, `OptionalSecret` included, as methods over the lookup you inject. An example is the `lookupenv` of a `run(os.Args, os.LookupEnv)` main. `os.LookupEnv` fits `Lookup` as it is, and a map fits as `func(k string) (string, bool) { v, ok := m[k]; return v, ok }`. `Lookup` reports presence, which the secret calls need to tell an absent `KEY_FILE` from a blank one.

`Lookup` must keep `os.LookupEnv`'s contract. A value reported with `ok` false panics whenever envx reads it so, naming the variable and never the value. Reading it as absent would let a configured `KEY_FILE` fall through to `KEY`.

A secret call reads `KEY` and `KEY_FILE` once each, both before it opens anything. So `Lookup` must answer from one stable environment while the call runs. The process environment is stable unless the app calls `os.Setenv` at the same time.

`Open` replaces the opener the secret calls use, such as with a test's in-memory files. A nil `Open` opens the file read-only without waiting. It returns a file or an error, as `fs.FS.Open` does. A `Source` with a `Lookup` never reads the process environment, and one with an `Open` never opens a file any other way.

envx recovers a panic in `Lookup` or `Open`, in a method of the file or `FileInfo` they return, or in an `Is`, `As` or `Unwrap` method of their errors. It raises it again as its own fixed text naming the callback, such as `envx: Source.Open panicked`. A panic payload is app data that can hold a value, so neither it nor a `[recovered]` chain holding it is printed. The crash output then lacks the callback's own stack. Reproduce the panic in the callback's own test to see it.

envx reads the callbacks' errors with `errors.Is` and `errors.As`. So a typed nil pointer error, such as a nil `*fs.PathError`, panics when its `Is`, `As` or `Unwrap` method dereferences it, and envx raises `envx: an error's Is, As or Unwrap panicked`. An error whose `Unwrap` loops back on itself does not return, as anywhere else those functions meet such an error.

The zero `Source` reads the process environment and opens files through the operating system. The package-level getters, secret calls and `Proxy` are the zero `Source`'s methods, so both forms run the same parsers, trim rules, warnings and key checks.

## Log events

envx logs two events, through `slog.Default()`. Each message is the event name, and an alert or a log query can key on it. Neither carries a value.

| Event | Level | Fields | When |
| --- | --- | --- | --- |
| `envx.value.malformed` | WARN | `key`, `reason` | `Bool`, `Int` or `Duration` read a malformed value and returned the default |
| `envx.secret.key_ignored` | WARN | `key`, `file_key` | A secret call found `KEY` and `KEY_FILE` both set, empty values included, and reads the file instead, once per call, before the file is checked. Under `FileOnly` a non-empty `KEY` is refused first, so only an empty one gets here |

## State

envx keeps no state, starts no goroutines and reads nothing when it is imported. It reads the process environment only when a getter is called.
