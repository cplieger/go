# proxyrule

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/proxyrule.svg)](https://pkg.go.dev/github.com/cplieger/go/proxyrule) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=proxyrule%2Fgo.mod)](https://github.com/cplieger/go/blob/main/proxyrule/go.mod)

proxyrule tells your Go app whether a forward proxy URL, such as the value of `HTTPS_PROXY`, is one `net/http` can dial. A refusal names the broken rule with a fixed word and never quotes the value, so a password in the URL stays out of your logs. It also tells you which 5xx answer may change on a retry.

It replaces a hand-written check next to the code that reads a proxy setting. It uses only the standard library and is licensed under Apache-2.0.

## Why use it

- It applies one grammar to `http`, `https`, `socks5` and `socks5h` URLs. The host is an IPv4 address, an IPv6 address in brackets or a DNS name, the port is optional and 1 to 65535 when given, and the URL has no path but `/`.
- A refusal is an `*Error` whose `Reason` is one of ten fixed words, such as `no_scheme`. It holds no part of the value, so you can log it as it is.
- A URL your code builds must spell its scheme in lowercase, because `net/http` matches the scheme case-sensitively and would dial an `HTTPS` proxy without TLS. A setting such as `HTTPS://proxy:3128` is fine: `ParseURL` reads it with `url.Parse`, which lowercases the scheme.
- It refuses an `http` or `https` login that RFC 7617 forbids, and a `socks5` login SOCKS5 cannot send (RFC 1929).
- `RetryableConnectStatus` tells you whether a 5xx answer, a proxy's `CONNECT` answer included, may change on a retry.

Use `http.ProxyURL` alone if your proxy URL is a constant in your code.

## Install

```sh
go get github.com/cplieger/go/proxyrule@latest
```

## Usage

Check a setting before you build the transport, and leave an unset one to mean no proxy:

```go
if raw := os.Getenv("HTTPS_PROXY"); raw != "" {
	u, err := proxyrule.ParseURL(raw)
	if err != nil {
		// err reads "invalid proxy URL: <word>" and never holds the value.
		return fmt.Errorf("HTTPS_PROXY: %w", err)
	}
	transport.Proxy = http.ProxyURL(u)
}
```

Switch on the reason to tell the user what to fix:

```go
if pe, ok := errors.AsType[*proxyrule.Error](err); ok && pe.Reason == proxyrule.NoScheme {
	// A bare host:port: the setting needs the proxy's scheme, such as "http://" or "socks5://", in front.
}
```

Check a URL your code builds, such as one with a login from a secret store. `CheckURL` only reads it:

```go
u := &url.URL{Scheme: "socks5", Host: "proxy.internal:1080", User: url.UserPassword(user, pass)}
if err := proxyrule.CheckURL(u); err != nil {
	return err
}
```

Classify a 5xx answer, such as the status a proxy gave to `CONNECT`:

```go
if proxyrule.RetryableConnectStatus(code) {
	// A retry may get another answer. Send the request again only if it is safe to repeat.
}
```

## API

- Check a proxy URL: `ParseURL(raw)` parses a setting's value and checks it, and `CheckURL(u)` checks a parsed or hand-built URL.
- Read a refusal: `*Error` has one field, `Reason`, a fixed word such as `no_scheme`. `Error()` reads `invalid proxy URL: <word>`.
- Classify an answer: `RetryableConnectStatus(code)` reports whether a retry may get another answer than `code`.

The ten reasons and the order the rules are checked in are on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/proxyrule).

## Unsupported by design

proxyrule checks the URL's syntax only. It reads no environment variable and picks no proxy for a request: pair it with `http.ProxyURL`, or with `golang.org/x/net/http/httpproxy`, which also reads `NO_PROXY`. It does not judge the proxy's address or where requests go. Through either SOCKS scheme, `net/http` sends the target's name to the proxy. To keep requests off private networks, use the `ssrf` module of this repository.

## Contributing

Issues and pull requests are welcome. The [shared contributing rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) apply.

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
