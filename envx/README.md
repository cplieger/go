# envx

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/envx/v2.svg)](https://pkg.go.dev/github.com/cplieger/go/envx/v2) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=envx%2Fgo.mod)](https://github.com/cplieger/go/blob/main/envx/go.mod)

envx configures your Go app from environment variables and Docker secrets, with typed getters that fall back to your defaults and log a typo instead of hiding it.

It replaces the `os.Getenv`, `strconv` and `KEY_FILE` code a service otherwise writes at startup. envx depends only on [pathinside](https://github.com/cplieger/go/tree/main/pathinside) and [masked](https://github.com/cplieger/go/tree/main/masked), which use only the standard library. It is licensed under Apache-2.0.

## Why use it

envx is built for Go services in containers, configured by compose or Kubernetes through variables and mounted secret files.

- `Bool`, `Int` and `Duration` return your default for an unset, empty or malformed value. A malformed one also logs a warning through `slog.Default()` naming the variable and quoting the value, capped at 64 bytes, so a short value is logged whole.
- A key name no variable can have, such as `APP LISTEN`, panics on first read. Otherwise the getter would return its default forever.
- `Require` returns a typed error, so startup can report every missing variable at once.
- `Secret` takes the file `KEY_FILE` names over `KEY` when both are set, refuses a blank `KEY_FILE`, caps the file at 1 MiB and returns the value as a `masked.Secret`, which no error, log line, JSON body or debug dump shows. Its errors name the variable, never the file path.

Consider [caarlos0/env](https://github.com/caarlos0/env) if you want your whole config parsed into a tagged struct, with float, slice, map and custom-type parsers.

## Install

```sh
go get github.com/cplieger/go/envx/v2@latest
```

## Usage

Read each setting with its default:

```go
addr := cmp.Or(envx.String("APP_LISTEN"), ":8080")
debug := envx.Bool("APP_DEBUG", false)                 // true/1/yes/on · false/0/no/off
retries := envx.Int("APP_RETRIES", 3)
interval := envx.Duration("APP_INTERVAL", 6*time.Hour) // Go duration syntax
```

Fail at startup on a missing variable, and read a Docker secret from `APP_API_KEY_FILE` when it is present, else from `APP_API_KEY`:

```go
token, err := envx.Require("APP_TOKEN") // *envx.MissingError when unset or empty
if err != nil {
	slog.Error("startup", "error", err)
	os.Exit(1)
}

// A blank APP_API_KEY_FILE fails with envx.ErrBlankSecretFilePath rather
// than fall back to APP_API_KEY.
apiKey, err := envx.Secret("APP_API_KEY") // a masked.Secret
if err != nil {
	slog.Error("startup", "error", err) // names APP_API_KEY_FILE, never its path
	os.Exit(1)
}
req.Header.Set("X-Api-Key", apiKey.Reveal()) // reveal it only where it is sent
```

Keep a `run(os.Args, os.LookupEnv)` test seam and still get the typed getters and secrets:

```go
func main() { os.Exit(run(os.Args, os.LookupEnv)) }

func run(args []string, lookupenv func(string) (string, bool)) int {
	env := envx.Source{Lookup: lookupenv}
	timeout := env.Duration("DUMP_TIMEOUT", 5*time.Minute)
	token, err := env.Secret("AUTH_TOKEN") // AUTH_TOKEN_FILE is read through the same lookup
	// ...
}
```

The runnable examples on pkg.go.dev show more cases, and `go test` keeps them true.

## API

- Getters: `String`, `Bool`, `Int` and `Duration`, which take the variable name as a `Key`.
- Strict getters that return a malformed value as an error and never log: `BoolStrict`, `IntStrict`, `DurationStrict` and `ParseError`.
- Required values and secrets: `Require`, `Secret` and `SecretWithSource` (which return a `masked.Secret`), `SecretFilePath` for an app that reads the file itself, `MissingError` and one error value for each way a secret file can fail.
- An injected environment: `Source`, which carries every getter and secret call as a method over an injected lookup and file opener.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/envx/v2).

## Behavior contract

- Every getter treats an empty variable as unset. Use `os.LookupEnv` when the difference matters. The one exception is `KEY_FILE`: present but blank, it fails rather than fall through to `KEY`.
- A value never causes a panic or an exit. The one panic of its own is a malformed key name, which comes from the code. An injected `Source` adds one: a `Lookup` that answers a value with `ok` false panics, and envx recovers no panic from `Lookup` or `Open`.
- A tolerant getter and its strict variant share one parser, so they accept exactly the same values.
- `Bool`, `Int`, `Duration` and the strict getters trim surrounding whitespace. `String` returns the value as set.
- `Secret` reads `KEY` and then `KEY_FILE`, once each, before it opens the file, and a present `KEY_FILE` wins. It returns `KEY` as set, and a file's content with at most one trailing line ending removed.
- A secret error names the variable, never the file path or the value.
- envx keeps no state, starts no goroutines and reads the environment only when a getter is called.

[Behavior contract](docs/behavior.md) has every rule, including the secret-file checks and the error values.

## Unsupported by design

These are deliberate non-goals:

- Struct tags or reflection-based config loading.
- Loading `.env` files.
- Float, slice and map getters.
- Prefix namespacing such as `WithPrefix("APP_")`.
- `MustX` variants that panic on a missing variable.
- Accepting a malformed key name with a warning.

[Non-goals](docs/non-goals.md) gives the reason for each.

## Moving from v1

- Change every import of `github.com/cplieger/go/envx` to `github.com/cplieger/go/envx/v2`.
- `Secret` and `SecretWithSource` return a `masked.Secret` from [masked](https://github.com/cplieger/go/tree/main/masked) where they returned a `string`. Hold the `masked.Secret` in your config and call `Reveal()` where the value is sent, such as in a header or a hash. Handle the error before the value: every error returns the zero `masked.Secret`, a blank `KEY_FILE` included, so an absent secret is a `*MissingError` (with `SecretSourceNone` from `SecretWithSource`), never `IsZero()` alone. Compare two with `Equal`, since `==` on a `masked.Secret` does not compile.
- `SecretWithSource` returns a fourth value, `keySet`, between the channel and the error. Use it in place of your own check that `KEY` was also set.
- Replace `envx.Source{Get: f}` with `envx.Source{Lookup: g}`, where `g` is `os.LookupEnv` or a map lookup such as `func(k string) (string, bool) { v, ok := m[k]; return v, ok }`.
- A `KEY_FILE` that is present but empty or only whitespace now fails with `ErrBlankSecretFilePath`, whatever `KEY` holds. Remove every `KEY_FILE` entry your deployment does not use, such as `AUTH_TOKEN_FILE: ${TOKEN_PATH}` with `TOKEN_PATH` unset, which reaches the app as an empty value.
- `IsBlankSecretFilePath` is removed. Delete the call, since the secret calls now refuse a blank `KEY_FILE` themselves.
- Secret errors no longer carry the `KEY_FILE` path, and `errors.As` no longer finds an `*fs.PathError` in them. Match the operating system's reason with `errors.Is(err, fs.ErrNotExist)` or `errors.Is(err, fs.ErrPermission)`, and delete any code that strips the path from the message.
- The `value` attribute of the `Bool`, `Int` and `Duration` warning is now the value quoted as a Go string and capped at 64 bytes, where it was the raw value. Update a log query or alert that matches the raw value.
- `ParseError.Error()` now reads `environment variable APP_PORT: malformed value "80a": invalid syntax`, where it was `environment variable APP_PORT: strconv.Atoi: parsing "80a": invalid syntax`: the value quoted and capped at 64 bytes, then a fixed reason, never the parser's text. Read `Value` and `Err` instead of parsing the message.

Everything else carries over from v1.1.0 unchanged.

## Documentation

- [Behavior contract](docs/behavior.md) explains how each getter treats unset, empty and malformed values, and how secrets are read.
- For a YAML config file whose values refer to environment variables, see the separate [yamlenv](https://github.com/cplieger/go/tree/main/yamlenv) module.
- [Non-goals](docs/non-goals.md) gives the reason each unsupported feature is left out.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

## Disclaimer

This project is built with care and follows security best practices, but it is
intended for personal / self-hosted use. No guarantees of fitness for production
environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
