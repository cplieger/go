# Behavior contract

This page lists the guarantees envx gives a caller, for a developer deciding how each getter treats a value. The package documentation on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/envx/v3) has the full text of each symbol.

## Keys

Every getter takes the variable as a `Key`, made by `envx.K("APP_LISTEN")` or by `envx.KeyOf`. See [`Key`](https://pkg.go.dev/github.com/cplieger/go/envx/v3#Key) for what your Go gate checks and what an error, panic or log line can then name. `Key.String` returns the name, for an app's own log line.

`envx.KeyOf(prefix, name)` takes a constant prefix and a name from configuration, such as one secret per configured provider, as in `envx.KeyOf("SECRET_", strings.ToUpper(provider))`. The name must be 1 to 32 bytes of `[A-Za-z0-9_]`, and the whole key a variable name. Otherwise `KeyOf` returns an error that holds neither the prefix nor the name.

`K` panics when its name is not an environment-variable name. The grammar is `[A-Za-z_][A-Za-z0-9_]*`, never empty. A key is usually a package variable, so the panic comes when the package loads. The panic message gives the name's length in bytes and the position of its first byte outside the grammar, counted from 1, and never the name itself, since a pasted credential is name-shaped too. An empty name has its own message. For the name `APP LISTEN`:

```text
panic: envx: a Key of 10 bytes is not an environment variable name: byte 4 breaks [A-Za-z_][A-Za-z0-9_]*
```

The grammar is narrower than what an operating system accepts, on purpose. A typo such as `APP LISTEN` or `app.listen` then fails where the key is made. Without the panic, it would read as a variable no deployment sets, and the getter would return its default forever. The zero `Key{}` panics in every getter, before anything is read.

The value of a variable never causes a panic. An injected `Source` can panic, as [Injected environment](#injected-environment) says.

## Values

- Empty equals unset, except in the secret calls. Compose files and CI matrices often write `KEY=` for a setting left blank, and every other getter treats that as absent. Use `os.LookupEnv` when the difference matters. A secret call reads only both variables unset as absent: a blank `KEY_FILE`, an empty `KEY` beside an unset `KEY_FILE` and a blank secret are errors, described under [Secrets](#secrets).
- `String` returns the value, empty when the variable is unset. It takes no default, so there is no argument order to get wrong. Compose the default with `cmp.Or(envx.String(envx.K("APP_NAME")), "default")`. It does not trim, because whitespace can matter in a free-form string, so a whitespace-only value counts as set.
- `Bool`, `Int` and `Duration` take a default whose type differs from the key's, so a swapped call does not compile.
- `Bool` accepts `true`, `1`, `yes`, `on`, `false`, `0`, `no` and `off`, in any letter case, after trimming surrounding whitespace.
- `Int` parses the trimmed value with `strconv.Atoi`.
- `Duration` parses the trimmed value with `time.ParseDuration`, so `30s`, `6h` and `1h30m` work. The only accepted unitless spellings are `0`, `+0` and `-0`, all zero. Any other bare number is rejected, because `30` means seconds in one tool and minutes in another.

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

`Secret` follows the Docker secrets convention, and this paragraph describes a call without `FileOnly()`. When `KEY_FILE` is present in the environment, even empty, the secret comes from the file that variable names, or the call fails, whatever `KEY` holds. Otherwise it returns `KEY`, or a `*MissingError` when `KEY` is unset too. A `KEY` set to the empty string is `ErrBlankSecret`, not absence: compose sets `AUTH_TOKEN: ${UNSET}` to the empty string when `UNSET` is undefined, and an app that reads absence as "feature off" would start with it off. It reads `KEY` and then `KEY_FILE`, once each, before it opens anything.

[Log events](#log-events) says when envx logs that a `KEY` present beside `KEY_FILE` was ignored.

The value comes back as a [`masked.Secret`](https://github.com/cplieger/go/tree/main/masked), never a `string`, so no `fmt` verb, `slog` handler or `encoding/json` shows it. Hold the `masked.Secret` and call `Reveal()` only where the value is sent, such as in an `Authorization` header. Every error path returns the zero `Secret`, so handle the error before the value. Only a `*MissingError` means the secret is absent, with `SecretSourceNone` from `SecretWithSource`. A zero `Secret` also comes back for a blank `KEY_FILE` or an unreadable file, so `IsZero()` alone never means absent.

- If the call reaches path validation, a `KEY_FILE` that is empty or only whitespace returns `ErrBlankSecretFilePath`, and no file is opened. Compose writes an empty value for an unset variable it interpolates, so `AUTH_TOKEN_FILE: ${TOKEN_PATH}` with `TOKEN_PATH` unset reaches the app as a blank `AUTH_TOKEN_FILE`. Reading `KEY` instead would start the app on a value the operator did not choose, or with no secret at all. That matters where a missing secret means an open endpoint.
- The file is opened once, without waiting, then checked and read through that handle, so replacing the path cannot redirect the read. The content is returned only after the file closes cleanly, so a failed close returns an error and no secret.
- Only a regular file is read. A symbolic link at the final component is refused as unreadable, and so are a FIFO, a directory and a device, at once, so a FIFO with no writer cannot hang startup. A link in a folder above the file still resolves, so the folders above the file must be writable only by trusted users. These open rules are the default opener's: an injected `Source.Open` owns its own link and FIFO handling. The largest file accepted is `MaxSecretFileBytes`, 1 MiB, and the read takes one byte more to see an overrun. A file that grows past the cap during the read is refused rather than cut short.
- Before any byte is read, and after the type and size checks, envx checks who can reach the file, on the handle it reads, with filesafe's [`CheckDataFile`](https://pkg.go.dev/github.com/cplieger/go/filesafe#CheckDataFile). A file that the app's user owns and nobody else can reach is read with no log line. Any other file is read with one `envx.secret.file_reachable` warning whose `reason` is fixed text: the reach in filesafe's words, `owned by another user`, or `reach unproven` when envx cannot tell, as for an injected opener's file that is not an `*os.File`. A 0644 file reads `file reachable by group bits, other bits` on a filesystem that keeps no access-control list, and names the list's classes, such as `owning group` and `everyone`, on one that does. [Owner-only files](#owner-only-files) refuses such a file instead.
- The path must already be clean and must have no `..` component, a rule from [pathinside](https://github.com/cplieger/go/tree/main/pathinside). Two dots inside a name, as in `/run/secrets/key..v2`, are allowed.
- A blank secret returns `ErrBlankSecret`, from either channel. A secret is blank when it is empty or when every character in it has Unicode's `White_Space` or `Default_Ignorable_Code_Point` property. White space covers spaces, tabs and line endings. Default-ignorable characters are those a renderer may ignore, such as a byte-order mark, a zero-width space, a variation selector or a Hangul filler. A character with neither property makes the secret non-blank. NUL is one, and so is U+0600 ARABIC NUMBER SIGN, a format character Unicode leaves out of `Default_Ignorable_Code_Point`.
- A secret that is not blank keeps its blank characters, so a caller's own check on edge whitespace still sees them. `KEY` comes back exactly as set. The file's content comes back with at most one trailing line ending removed, `\n` or `\r\n`. That is because `echo` or an editor writes one after the value.
- Edge spaces, tabs, non-breaking spaces and a second trailing newline are part of the secret and stay. So a secret that itself ends in a newline is written to the file with a second one. A secret that ends in a lone `\r` is written with no line ending after it, or with a full `\r\n`. A `\n` alone after it would make one `\r\n` that is removed whole. Written so, a credential gets the same answer from either channel.
- Errors name variables, never the file path or the secret value. That holds for `Error()`, every `fmt` verb, `slog` output and every error `errors.Unwrap` or `errors.As` reaches. It holds given an injected opener's errno values are genuine reason codes, as below.

  An operator can set `KEY_FILE` to the secret itself by mistake, and a path in the error would then put the secret in the log. For a refused open, stat, read or close, the message names the step and the reasons envx keeps. The message names `unrecognized reason` when envx keeps none.

Each error ends with its fix, naming the variables the operator changes and only the ones the read accepts:

| Failure | Error value | Message |
| --- | --- | --- |
| Neither variable set | `*MissingError` | `required environment variable is missing: KEY; set KEY or KEY_FILE` |
| `KEY_FILE` set to a blank path | `ErrBlankSecretFilePath` | `secret KEY from KEY_FILE: secret file path is blank; set KEY_FILE to the secret file's path, or unset it to use KEY` |
| Unclean path | `ErrSecretFilePathRejected` | `secret KEY from KEY_FILE: secret file path rejected (must be clean and contain no ".." path component); set KEY_FILE to a clean path` |
| Open, stat, read or close refused, or not a regular file | `ErrSecretFileUnreadable` | `secret KEY from KEY_FILE: secret file could not be read: open: permission denied; point KEY_FILE at a readable regular file` |
| A symbolic link at the final component | `ErrSecretFileUnreadable` | `secret KEY from KEY_FILE: secret file could not be read: a symbolic link; point KEY_FILE at the file itself` |
| Not private, under `OwnerOnlyFile()` | `ErrSecretFileNotPrivate` | `secret KEY from KEY_FILE: secret file is not private (file reachable by group bits, other bits); make the file owned by the app's user and reachable by no one else` |
| Over the cap | `ErrSecretFileTooLarge` | `secret KEY from KEY_FILE: secret file exceeds the 1048576 byte limit; point KEY_FILE at the secret's own file` |
| Grew past the cap | `ErrSecretFileGrew` | `secret KEY from KEY_FILE: secret file grew past the 1048576 byte limit during read; point KEY_FILE at a file nothing is writing to` |
| Blank file | `ErrBlankSecret` | `secret KEY from KEY_FILE: secret file is blank (empty or only white space and default-ignorable characters); point KEY_FILE at a file holding the secret` |
| Empty or blank `KEY`, `KEY_FILE` unset | `ErrBlankSecret` | `secret KEY: secret is blank (empty or only white space and default-ignorable characters); set KEY to the secret, or KEY_FILE to its file's path` |

So an app logs or returns the error as it is, with no remediation text of its own. Each error value is matched with `errors.Is`, so a caller can report why the secret failed without matching error text. `Require`'s `*MissingError` reads `required environment variable is missing: KEY`, with no fix.

`ErrSecretFileUnreadable` keeps the operating system's reason reachable with `errors.Is`. That reason is the first `syscall.Errno` in the failed call's error, and each of `fs.ErrNotExist`, `fs.ErrPermission`, `fs.ErrExist`, `fs.ErrInvalid`, `fs.ErrClosed` and `os.ErrDeadlineExceeded` it matches. Nothing else of that error is kept, not its text, its fields or its type. So `errors.As` finds no `*fs.PathError` and no other error type an injected opener returned.

What stays observable is the class, the standard reasons and each `syscall.Errno` value as it was returned. `errors.As` finds the `Errno`, and one the platform does not name shows as its number in the message. An injected opener must therefore return genuine reason codes, never one derived from the path or the content. For a FIFO, a directory or a device the message reads `not a regular file`, with no mode bits.

`SecretWithSource` also returns the channel that answered, `SecretSourceFile`, `SecretSourceEnv` or `SecretSourceNone`, on the error paths too.

### Optional secrets

`OptionalSecret(key)` returns `(masked.Secret, bool, error)` for a secret a deployment may leave out. `KEY` and `KEY_FILE` both unset is `(zero, false, nil)`. That is the only absence. Every other outcome is `Secret`'s, with `true` on success. So a `KEY_FILE` naming a missing or unreadable file is still an error, and a blank secret is `ErrBlankSecret`.

A blank `KEY_FILE` and an empty `KEY` with `KEY_FILE` unset are errors here, as in every read of a secret value ([Secrets](#secrets) lists them), while envx's other getters read an empty variable as unset. Compose sets `AUTH_PASSWORD_FILE: ${UNSET}` to the empty string when `UNSET` is undefined, and reading that as absent would start the app with the secret's feature turned off, such as authentication. `FileOnly()` reads the same absence, and [`FileOnly`](https://pkg.go.dev/github.com/cplieger/go/envx/v3#FileOnly) gives the order of its checks. To leave the secret out, unset both variables.

### File-only secrets

`Secret` and `OptionalSecret` and their `Source` forms take options after the key. `FileOnly()` reads the secret from `KEY_FILE` alone, for a secret that must not sit in the environment, where `docker inspect` and every child process see it:

```go
key, err := envx.Secret(envx.K("GITHUB_APP_PRIVATE_KEY"), envx.FileOnly())
```

[`FileOnly`](https://pkg.go.dev/github.com/cplieger/go/envx/v3#FileOnly) gives the order of its checks and what each case returns. Its messages:

- A non-empty `KEY`: `secret from KEY_FILE: KEY is set, but this secret is read from KEY_FILE only; unset KEY and use KEY_FILE`.
- Both variables unset, from `Secret`: `required environment variable is missing: KEY_FILE; set KEY_FILE`.
- An empty `KEY` beside an unset `KEY_FILE`: `secret from KEY_FILE: KEY is set but empty, and this secret is read from KEY_FILE only; unset KEY and use KEY_FILE`.
- Every other error names `KEY_FILE` alone. Its message opens `secret from KEY_FILE:`, and a blank `KEY_FILE`'s fix drops `or unset it to use KEY`.

The zero `SecretOption` changes nothing.

### Owner-only files

`OwnerOnlyFile()` is for an app that runs code of other users, such as a job runner. `Secret` and `OptionalSecret` and their `Source` forms take it; `SecretWithSource` takes no option. It refuses a secret file that is not private with `ErrSecretFileNotPrivate`, before any byte is read, and logs no `envx.secret.file_reachable` warning for it: a file another user owns, one other users can reach by mode bits or access-control list, or one whose reach envx cannot prove. It judges only a file, so pass `FileOnly()` too, or the secret can come from `KEY`:

```go
key, err := envx.Secret(envx.K("RUNNER_SIGNING_KEY"), envx.FileOnly(), envx.OwnerOnlyFile())
```

Keep the key's folder unwritable by the users whose code the app runs. A file such a user swaps in is refused by its owner, but a real key renamed into place keeps its owner and mode, and passes.

### Kubernetes and Docker secrets

A Docker secret is a regular file under `/run/secrets` and is read as it is. Swarm mounts it root-owned and 0444 unless the secret's `uid` and `mode` say otherwise, so an app that does not run as root logs `owned by another user`, and one that does logs the reach. Compose ignores `uid` and `mode` for a secret whose source is a file, which keeps the host file's owner and mode: set those on the host.

A Kubernetes Secret volume's key is a symbolic link through `..data`, which envx refuses. Mount the key as a regular file instead: a `subPath` mount, or an init container that copies it into an `emptyDir`. Neither follows a later rotation of the Secret, so after a rotation, recreate the Pods: restarting the container is not enough.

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

envx logs three events, through `slog.Default()`. Each message is the event name, and an alert or a log query can key on it. None carries a value or a path.

| Event | Level | Fields | When |
| --- | --- | --- | --- |
| `envx.value.malformed` | WARN | `key`, `reason` | `Bool`, `Int` or `Duration` read a malformed value and returned the default |
| `envx.secret.key_ignored` | WARN | `key`, `file_key` | Once per call, when both variables are present, empty values included, and the call reads from `KEY_FILE`. The warning comes before the path is checked, so it is logged even when no file is then opened |
| `envx.secret.file_reachable` | WARN | `key`, `file_key`, `reason` | Once per read of a file that passed the type and size checks and is not private, before its bytes are read; `reason` is the fixed text [Secrets](#secrets) lists. `OwnerOnlyFile()` refuses such a file instead, with no such warning |

## State

envx keeps no state, starts no goroutines and reads nothing when it is imported. It reads the process environment only when a getter is called.
