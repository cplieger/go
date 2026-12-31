# Behavior contract

This page lists the guarantees envx gives a caller, for a developer deciding how each getter treats a value. The package documentation on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/core/envx) has the full text of each symbol.

## Keys

Every getter takes the variable as a `Key`, made by `envx.K("APP_LISTEN")` or by `envx.KeyOf`. See [`Key`](https://pkg.go.dev/github.com/cplieger/go/core/envx#Key) for what your Go gate checks and what an error, panic or log line can then name. `Key.String` returns the name, for an app's own log line.

`envx.KeyOf(prefix, name)` takes a constant prefix and a name from configuration, such as one secret per configured provider, as in `envx.KeyOf("SECRET_", strings.ToUpper(provider))`. The name must be 1 to 32 bytes of `[A-Za-z0-9_]`, and the whole key a variable name. Otherwise `KeyOf` returns an error that holds neither the prefix nor the name.

`K` panics when its name is not an environment-variable name. The grammar is `[A-Za-z_][A-Za-z0-9_]*`, never empty. A key is usually a package variable, so the panic comes when the package loads. The panic message gives the name's length in bytes and the position of its first byte outside the grammar, counted from 1, and never the name itself, since a pasted credential is name-shaped too. An empty name has its own message. For the name `APP LISTEN`:

```text
panic: envx: a Key of 10 bytes is not an environment variable name: byte 4 breaks [A-Za-z_][A-Za-z0-9_]*
```

The grammar is narrower than what an operating system accepts, on purpose. A typo such as `APP LISTEN` or `app.listen` then fails where the key is made. Without the panic, it would read as a variable no deployment sets, and the getter would return its default forever. The zero `Key{}` panics in every getter, before anything is read.

The value of a variable never causes a panic. An injected `Source` can panic, as [Injected environment](#injected-environment) says.

## Values

- Empty equals unset, except in the secret calls. Compose files and CI matrices often write `KEY=` for a setting left blank, and every other getter treats that as absent. Use `os.LookupEnv` when the difference matters. A secret call reads only both variables unset as absent. A blank `KEY_FILE`, an empty `KEY` beside an unset `KEY_FILE` and a blank secret are errors, described in [Secrets](secrets.md).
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

`Require` returns the value, or a `*MissingError` carrying the `Key` when the variable is unset or empty. Detect it with `errors.As`. It never exits, so a caller can collect every missing variable and fail once. Its message reads `required environment variable is missing: KEY`, with no fix. A secret call's `*MissingError` adds one, as [Secrets](secrets.md#errors) shows.

## Secrets

`Secret`, `OptionalSecret` and `SecretWithSource` read a secret from the file `KEY_FILE` names when it is set, else from `KEY`. `SecretFilePath` checks and returns the path `KEY_FILE` names, for an app that reads the file itself. [Secrets](secrets.md) gives which variable supplies the secret, the file checks, the options and every error.

## Outbound proxy

`Proxy(build)` reads the outbound proxy settings once: `http_proxy`, `https_proxy` and `no_proxy`. Each falls back to its uppercase form (`HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY`) when the lowercase one is empty or unset. That is the order `golang.org/x/net/http/httpproxy` reads them in from x/net v0.58.0 ([golang/go#79656](https://go.dev/issue/79656)). Go 1.27's `net/http` still reads uppercase first.

`Proxy` passes the three values to `build`, an unset one as an empty string, and when `build` succeeds returns what it returns. The envx package parses no proxy URL. Pass `httpclient.HomeProxyFunc`, which validates the values and returns the chooser `http.Transport.Proxy` takes. It leaves addresses at home out of the proxy. So an app's wiring is `proxy, err := envx.Proxy(httpclient.HomeProxyFunc)`. Where a network at home is reached through the proxy alone, pass `httpclient.ProxyFunc`.

A refusal from `build` names the key behind it. `Proxy` calls `build` again with one value at a time, in the order above, and the first value refused alone gives `environment variable https_proxy: not a valid proxy setting`. So `build` must have no side effects, as both have none.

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
| `envx.secret.key_ignored` | WARN | `key`, `file_key` | Once per call in which both are present, even empty, before the path checks. `FileOnly()` refuses a non-empty `KEY` first, with no warning |
| `envx.secret.file_reachable` | WARN | `key`, `file_key`, `reason`, `detail` | Once per read of a file everybody can reach, or whose reach envx cannot tell, before its first byte, with a [fixed `reason`](secrets.md#secret-files) and the commands that close it. `OwnerOnlyFile()` refuses it instead, and a file a group or a named user can reach or another user owns |

## State

envx keeps no state, starts no goroutines and reads nothing when it is imported. It reads the process environment only when a getter is called.
