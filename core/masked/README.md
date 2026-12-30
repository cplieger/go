# masked

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/core/masked.svg)](https://pkg.go.dev/github.com/cplieger/go/core/masked) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=core%2Fgo.mod)](https://github.com/cplieger/go/blob/main/core/go.mod)

masked gives your Go app a `Secret` type for passwords, tokens and API keys. No log line, error message, JSON body or debug dump can show one. It supports Linux only.

It replaces the `string` field you would otherwise have to remember never to print. It uses only the standard library and is licensed under Apache-2.0.

## Why use it

masked is built for Go services that hold credentials in memory and log, encode or dump the structs that carry them.

- Every `fmt` verb that reaches its `Format` method writes `[redacted]`, or nothing for the zero value, and `%#v` and `%x` do too. So do `log/slog` in text and JSON, `encoding/json`, an encoder that reads `encoding.TextMarshaler` such as `encoding/xml`, and an API that takes a `fmt.Stringer`. `%p` prints an address or `fmt`'s bad-verb form and `%T` the type name, neither of them the text.
- A `Secret` holds no clear text. It holds an HMAC-SHA256 tag and the text encrypted with AES-256-CTR, under keys drawn at process start. The string you give `NewSecret` and the one `Reveal` returns are ordinary strings, and they stay in the memory of the process until Go reuses it. A printer that walks fields by reflection, such as go-cmp, go-spew or `%v` of a holder, finds only masked bytes or an address.
- `==` on a `Secret` does not compile. `Equal` compares two 32-byte tags in constant time. `Key()` returns the tag as a fixed-size map key, so a lookup by secret never handles the text.
- A `Secret` has no JSON decoder: it is not a wire or storage type, so a request body cannot fill one by accident. Wrap the decoded string with `NewSecret` where it enters. Call `Reveal` where the secret is sent. A database driver or encoder that falls back to `String` or `MarshalText`, such as pgx, writes `[redacted]` rather than failing.
- `IsCredentialName` says whether the name of a header, a variable or a query parameter names a credential, so that you keep a stranger's value out of a log too.
- The `maskedtest` package checks your own types and printers in tests. `Unmasked` lists every field of your configuration and client types that can carry text in clear. `SecretNamed` lists every field of your wire types that is named like a credential and holds text. `Leak` reports whether an output contains a secret's text or its HMAC pad forms, as a listed set of standard-library encoders writes them.

Consider a plain `string` with a custom `String` method if you only print through `fmt`. That fits when you never log, encode or dump the struct that holds it. masked adds a dependency and an encryption per value.

## Install

```sh
go get github.com/cplieger/go/core@latest
```

## Usage

Wrap the secret where it enters, and reveal it only where it is sent:

```go
type Config struct {
    APIToken masked.Secret
}

cfg := Config{APIToken: masked.NewSecret(os.Getenv("API_TOKEN"))}
slog.Info("config loaded", "config", cfg) // config={APIToken:[redacted]}

req.Header.Set("Authorization", "Bearer "+cfg.APIToken.Reveal())
```

fmt calls no method on an unexported field. So a struct that holds a `Secret` in an unexported field prints that field as masked bytes and an address, never as `[redacted]`. Because `Secret` is a `fmt.Stringer`, `go vet` refuses `%s`, `%q`, `%x` and `%X` on such a struct. Export the field, or give the holder its own `Format` and `LogValue`.

Key an in-memory map by `Key()`. The key is the per-process tag. Equal texts give equal keys within one process, and the key changes at every start. So it is an in-process map key only and is never stored or sent. Derive a durable identifier where the value is hashed or sealed, never by storing `Reveal()`.

```go
sessions := map[[32]byte]Session{}
sessions[token.Key()] = s
```

Keep the value of a header or a parameter out of a log line when its name says what it is:

```go
for name, value := range parameters {
    if masked.IsCredentialName(name) { // api_key, X-Gitlab-Token, torrent_pass
        value = "[redacted]"
    }
    log.Info("parameter", "name", name, "value", value)
}
```

A name does not always tell: a bare `key` counts as harmless, although some services take one under that name. Where you hold the secret yourself, a `Secret` is the stronger guard.

In your tests, check that no field of the types that hold your secrets carries one in clear and that a printer's output shows none:

```go
func TestNoPlainSecrets(t *testing.T) {
    allow := maskedtest.Allow{Types: []reflect.Type{reflect.TypeFor[time.Time]()}}
    if found := maskedtest.Unmasked(allow, reflect.TypeFor[Config]()); len(found) > 0 {
        t.Errorf("fields that can carry a secret in clear:\n%s", strings.Join(found, "\n"))
    }
    cfg := Config{APIToken: masked.NewSecret("the-test-token")}
    out := fmt.Sprintf("%+v", cfg)
    if maskedtest.Leak(out, "the-test-token") {
        t.Errorf("printed the token: %s", out)
    }
}
```

Run `Unmasked` over the types that hold secrets, never over wire types. Every title and path on the wire is text, so it would report them all. Check wire types by name instead.

`SecretNamed` reports every field that can hold text and whose JSON name contains `key`, `token`, `secret`, `password` or `passkey`. It leaves out a field you allow with a reason. Text is a string that is none of your enums, a `[]byte`, or an interface. Name an allowed field by its declaring type and its Go field name. Exclude your string enum types so a `token_state` enum field passes:

```go
func TestNoCredentialOnTheWire(t *testing.T) {
    allow := maskedtest.NameAllow{
        Fields: map[maskedtest.Field]string{
            {In: reflect.TypeFor[api.Release](), Name: "ReleaseKey"}: "a release's identity, not a credential",
        },
        Enums: []reflect.Type{reflect.TypeFor[api.TokenState]()},
    }
    if found := maskedtest.SecretNamed(allow, reflect.TypeFor[api.Release](), reflect.TypeFor[api.Session]()); len(found) > 0 {
        t.Errorf("credential-named wire fields:\n%s", strings.Join(found, "\n"))
    }
}
```

The package examples on pkg.go.dev show the common cases, and `go test` keeps them true.

## API

- `NewSecret` wraps a text, `Reveal` returns it, and `IsZero` reports the zero value, which `NewSecret("")` also gives.
- `Equal` compares two secrets in constant time. `Key` returns the 32-byte per-process tag for an in-memory map key, and 32 zero bytes for the zero value.
- `Format`, `String`, `LogValue`, `MarshalJSON`, `MarshalText` and `AppendText` write `[redacted]`, or nothing for the zero value. So a set secret never encodes the same as an unset one. There is no decoder.
- `maskedtest.Unmasked` walks a type graph and lists every field that can carry text. It leaves out a field that is a masked type or an entry of the `maskedtest.Allow` you pass. It reports an allow entry no root reaches, so none goes stale.

  An allowed field is a `maskedtest.Field`, its declaring type and its Go field name, such as `maskedtest.Field{In: reflect.TypeFor[app.User](), Name: "Email"}`. An entry matches by type identity, so it silences no other field, and a renamed field leaves it stale. A report line names a field by its type's import path, type name and field name, such as `example.com/app.User.Email`, for a person to read.
- `maskedtest.SecretNamed` follows `encoding/json`'s field names, tags and embedding through wire types. It lists every field whose JSON name contains `key`, `token`, `secret`, `password` or `passkey` and whose type can hold text. Text is a string that is not one of your enums, a `[]byte`, or an interface. A field the `maskedtest.NameAllow` you pass maps to a reason is not listed. A struct field is judged by its own fields, so a type with its own `MarshalJSON` or `MarshalText` needs its own test.

  It reports an entry with no reason, an entry no root reaches, and an enum that excludes no credential-named field a root reaches.
- `maskedtest.Leak` reports whether an output contains a text, or any of its HMAC pad forms that `maskedtest.KeyForms` returns. It checks them as these encoders write a `string` or `[]byte` holding the text:
  - `fmt` writes the string with `%s`, `%v`, `%q`, `%+q`, `%#q`, `%#v`, `%x` and `%X`. It writes the `[]byte` with `%v`, `%d`, `%#v`, `%x` and `%X`, which includes the decimal list `[104 105]`.
  - `strconv` quotes with `Quote`, `QuoteToASCII` and `QuoteToGraphic`, and the `log/slog` text handler quotes with them.
  - `encoding/json` escapes HTML in `json.Marshal` and leaves it in the `log/slog` JSON handler, and both forms are searched.
  - `encoding/hex` writes lower and upper case, and `encoding/base64` writes standard, URL, raw standard and raw URL base64 at any byte offset.
  - `net/url` escapes with `QueryEscape` and `PathEscape`, and `URL.String` escapes a path, a user name, a password and a fragment.
  - `html.EscapeString` escapes HTML text, and `html/template` escapes HTML text and a URL attribute.

  A quoted or bracketed form is also found without its quotes or brackets, inside a longer printed value. `Leak` checks these forms only. For any other encoding, call `Leak` with the encoded text, for example `Leak(out, base32.StdEncoding.EncodeToString([]byte(text)))`. The pad forms are what a printed `crypto/hmac` value shows. A key longer than the 64-byte SHA-256 block also gets the pads of its SHA-256 hash, which HMAC-SHA-256 uses in its place.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/core/masked).

## Documentation

- [Upgrading](docs/migrating.md) lists what each change asks you to edit.

## Contributing

Issues and pull requests are welcome. The [shared contributing rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) apply.

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](../LICENSE).
