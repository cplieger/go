# envx

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/envx/v3.svg)](https://pkg.go.dev/github.com/cplieger/go/envx/v3) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=envx%2Fgo.mod)](https://github.com/cplieger/go/blob/main/envx/go.mod)

envx configures your Go app from environment variables and Docker secrets. Its typed getters fall back to your defaults and log a typo instead of hiding it. It supports Linux only.

It replaces the `os.Getenv`, `strconv` and `KEY_FILE` code a service otherwise writes at startup. envx depends only on [pathinside](https://github.com/cplieger/go/tree/main/pathinside), [masked](https://github.com/cplieger/go/tree/main/masked) and [filesafe](https://github.com/cplieger/go/tree/main/filesafe). Each uses only the standard library. It is licensed under Apache-2.0.

## Why use it

envx is built for Go services in containers, configured by compose or Kubernetes through variables and mounted secret files.

- `Bool`, `Int` and `Duration` return your default for an unset, empty or malformed value. A malformed one also logs a warning through `slog.Default()` naming the variable and the form it wants. It never names the value, which could be a secret set on the wrong variable.
- A key is made by `envx.K("APP_LISTEN")`, or by `envx.KeyOf` from a constant prefix and a configuration name. See [`Key`](https://pkg.go.dev/github.com/cplieger/go/envx/v3#Key) for what your build checks and what an error or log line can then name. `K` panics on a name no variable can have, such as `APP LISTEN`, so a typo fails where the key is made instead of returning the default forever.
- `Require` returns a typed error, so startup can report every missing variable at once.
- `Secret` reads the secret from the file `KEY_FILE` names, or from `KEY`. [Secrets](docs/behavior.md#secrets) says which one a call reads. It fails on a blank `KEY_FILE`, a symbolic link at the file's own name or a [blank](docs/behavior.md#secrets) secret, caps the file at 1 MiB, and warns when users other than the app's can reach the file. It returns the value as a `masked.Secret`, which no error, log line, JSON body or debug dump shows. Each error names the variable and the fix, never the file path.
- `OptionalSecret` reads a secret a deployment may leave out, `FileOnly()` reads one from `KEY_FILE` alone, refusing a non-empty `KEY`, and `OwnerOnlyFile()` refuses a secret file that is not private, for an app that runs other users' code.

Consider [caarlos0/env](https://github.com/caarlos0/env) if you want your whole config parsed into a tagged struct, with float, slice, map and custom-type parsers.

## Install

```sh
go get github.com/cplieger/go/envx/v3@latest
```

## Usage

Read each setting with its default:

```go
var (
	listenKey   = envx.K("APP_LISTEN")
	debugKey    = envx.K("APP_DEBUG")
	retriesKey  = envx.K("APP_RETRIES")
	intervalKey = envx.K("APP_INTERVAL")
)

addr := cmp.Or(envx.String(listenKey), ":8080")
debug := envx.Bool(debugKey, false)                 // true/1/yes/on · false/0/no/off
retries := envx.Int(retriesKey, 3)
interval := envx.Duration(intervalKey, 6*time.Hour) // Go duration syntax
```

Fail at startup on a missing variable, and read a Docker secret from `APP_API_KEY_FILE` when it is present, else from `APP_API_KEY`:

```go
token, err := envx.Require(envx.K("APP_TOKEN")) // *envx.MissingError when unset or empty
if err != nil {
	slog.Error("startup", "error", err)
	os.Exit(1)
}

// A blank APP_API_KEY_FILE fails with envx.ErrBlankSecretFilePath rather
// than fall back to APP_API_KEY.
apiKey, err := envx.Secret(envx.K("APP_API_KEY")) // a masked.Secret
if err != nil {
	slog.Error("startup", "error", err) // names APP_API_KEY_FILE and the fix, never its path
	os.Exit(1)
}
req.Header.Set("X-Api-Key", apiKey.Reveal()) // reveal it only where it is sent
```

Read a secret the deployment may omit, and one that must never sit in the environment:

```go
webhook, ok, err := envx.OptionalSecret(envx.K("APP_WEBHOOK")) // ok false when both variables are unset
if err != nil { // an unreadable APP_WEBHOOK_FILE is an error, never absence
	slog.Error("startup", "error", err)
	os.Exit(1)
}
// A non-empty APP_SIGNING_KEY fails, telling the operator to use APP_SIGNING_KEY_FILE.
signingKey, err := envx.Secret(envx.K("APP_SIGNING_KEY"), envx.FileOnly())
if err != nil {
	slog.Error("startup", "error", err)
	os.Exit(1)
}
```

Keep a `run(os.Args, os.LookupEnv)` test seam and still get the typed getters and secrets:

```go
func main() { os.Exit(run(os.Args, os.LookupEnv)) }

func run(args []string, lookupenv func(string) (string, bool)) int {
	env := envx.Source{Lookup: lookupenv}
	timeout := env.Duration(envx.K("DUMP_TIMEOUT"), 5*time.Minute)
	token, err := env.Secret(envx.K("AUTH_TOKEN")) // AUTH_TOKEN_FILE is read through the same lookup
	// ...
}
```

The runnable examples on pkg.go.dev show more cases, and `go test` keeps them true.

## API

- Keys: `Key`, made by `K` or `KeyOf`.
- Getters: `String`, `Bool`, `Int` and `Duration`.
- Strict getters that return a malformed value as an error and never log: `BoolStrict`, `IntStrict` and `DurationStrict`.
- Required values and secrets: `Require`, which returns a `string`, and `Secret`, `OptionalSecret` and `SecretWithSource`, which return a `masked.Secret`. The `FileOnly()` option for a secret read from `KEY_FILE` alone, and `OwnerOnlyFile()` for one whose file must be private. `SecretFilePath` for an app that reads the file itself. `MaxSecretFileBytes`, the file cap. `MissingError`, `ErrBlankSecret` and one error value for each way a secret file can fail.
- The outbound proxy: `Proxy`, which reads `http_proxy`, `https_proxy` and `no_proxy`, each falling back to its uppercase form. It hands them to a parser such as `httpclient.ProxyFunc`.
- An injected environment: `Source`, which carries every getter and secret call as a method over an injected lookup and file opener.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/envx/v3).

## Behavior contract

- Every getter treats an empty variable as unset. Use `os.LookupEnv` when the difference matters. The exceptions are the secret calls: a present but blank `KEY_FILE` fails rather than fall through to `KEY`, and an empty `KEY` with `KEY_FILE` unset is `ErrBlankSecret`, so `Secret`, `SecretWithSource` and `OptionalSecret` read only both variables unset as an absent secret.
- A value never causes a panic or an exit. Only a malformed name in `K` and the zero `Key` panic, and a `Lookup` that answers a value with `ok` false. A callback's panic is raised again as envx's own fixed text, never its payload.
- A tolerant getter and its strict variant share one parser, so they accept exactly the same values.
- `Bool`, `Int`, `Duration` and the strict getters trim surrounding whitespace. `String` returns the value as set.
- `Secret` reads `KEY` and then `KEY_FILE`, once each, before it opens the file. It returns `KEY` as set, and a file's content with at most one trailing line ending removed. A blank secret, empty or made only of characters Unicode marks `White_Space` or `Default_Ignorable_Code_Point`, is refused from either channel.
- No error or warning carries a value, a default or a proxy parser's text. A parse error or warning names the variable and the form it wants, and a secret error names the variable and its fix, never the file path.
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

## Documentation

- [Behavior contract](docs/behavior.md) explains how each getter treats unset, empty and malformed values, and how secrets are read.
- For a YAML config file whose values refer to environment variables, see the separate [yamlenv](https://github.com/cplieger/go/tree/main/yamlenv) module.
- [Non-goals](docs/non-goals.md) gives the reason each unsupported feature is left out.
- [Upgrading](docs/migrating.md) lists each change that asks an app for an edit, and the edit.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

## Disclaimer

This project is built with care and follows security best practices, but it is
intended for personal / self-hosted use. No guarantees of fitness for production
environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
