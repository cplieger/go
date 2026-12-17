# ssrf

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/ssrf/v2.svg)](https://pkg.go.dev/github.com/cplieger/go/ssrf/v2) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=ssrf%2Fgo.mod)](https://github.com/cplieger/go/blob/main/ssrf/go.mod)

ssrf keeps your Go service's outbound requests off private networks and cloud metadata endpoints, by checking URLs before you fetch and every address at connect time.

It replaces the URL checks and custom dialer you would otherwise write around `net/http`, and it hands back a plain `*http.Transport` and `CheckRedirect` function. At run time it uses the standard library and two dependencies by the same author: [textsafe](https://github.com/cplieger/go/tree/main/textsafe), to clean untrusted text in its log lines, and [urlform](https://github.com/cplieger/go/tree/main/urlform), for its ASCII-only case folding of schemes and hosts. It is licensed under Apache-2.0.

## Why use it

ssrf is built for Go code that fetches URLs a user or an upstream response supplies, such as webhooks and link previews.

- `ValidateURL` refuses a non-HTTPS URL, `localhost`, a name with no dot, and private, loopback, link-local, carrier-grade NAT and reserved addresses.
- `SafeTransport` stops DNS rebinding, where a checked name later resolves to an internal address. It looks up each name once, refuses it when any address is not public, and connects only to a checked address. It checks the connected address again before the TCP handshake.
- It also checks the IPv4 address inside a 6to4, NAT64 or Teredo IPv6 address.
- The transport connects to port 443 only unless you list other ports.
- Every refusal is an `*ssrf.Error` whose `Kind` you can switch on.

Consider [Smokescreen](https://github.com/stripe/smokescreen) if you want a separate egress proxy instead of a library. It authenticates clients over mTLS and applies a hostname allowlist per client.

## Install

```sh
go get github.com/cplieger/go/ssrf/v2@latest
```

## Usage

Check a URL, then fetch it through a client that checks every address and every redirect:

```go
import "github.com/cplieger/go/ssrf/v2"

if err := ssrf.ValidateURL("https://example.com/data.json"); err != nil {
    return err
}

client := &http.Client{
    Timeout:       30 * time.Second,
    Transport:     ssrf.SafeTransport(),
    CheckRedirect: ssrf.SafeRedirectPolicy(nil),
}
```

To allow plain HTTP as well, set the schemes on a `URLPolicy` and the ports on the transport. The policy checks schemes on the first request and on every redirect, and the transport checks addresses and ports at dial time:

```go
policy := ssrf.NewURLPolicy("https", "http")
client := &http.Client{
    Transport:     ssrf.SafeTransport(ssrf.WithAllowedPorts(443, 80)),
    CheckRedirect: policy.RedirectPolicy(nil),
}
if err := policy.Validate("http://example.com/data.json"); err != nil {
    return err
}
```

Check an address you already resolved:

```go
if ssrf.IsPublicAddr(netip.MustParseAddr("8.8.8.8")) {
    // safe to connect
}
```

[Error kinds](docs/errors.md) shows how to switch on a refusal's `Kind`. The `Example` functions on pkg.go.dev are runnable, and `go test` keeps them true.

## API

- Validation: `ValidateURL`, `IsPublicHost`, `IsPublicAddr`, and `URLPolicy` with `NewURLPolicy` and its `Validate` and `WithLogger` methods.
- Transport: `SafeTransport` and `SafeRoundTripper` with the options `WithAllowedPorts`, `WithAddressPolicy`, `WithResolver`, `WithDialer`, `WithLogger` and `WithURLPolicy`, and the `TransportOption`, `AddressPolicy` and `Resolver` types.
- Proxy: the transport options `WithProxy`, `WithProxyTLS` and `WithFixedHosts`, the `CheckProxyURL` function, and the `ProxyError` type with its `ProxyReason` constants.
- Redirects: `SafeRedirectPolicy` and `URLPolicy.RedirectPolicy`, which check every hop, again after your `next` function, send it without a `Referer` header and refuse the 10th redirect.
- Errors: `Error`, with its `Kind` and `Msg` fields, its `Host()`, `Value()` and `Unwrap()` accessors and the `NewError` constructor, and the `ErrorKind` constants, whose `String` is a log line's `reason` label.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/ssrf/v2).

## Validation reads the name, the transport checks the address

`ValidateURL`, `IsPublicHost` and `URLPolicy.Validate` do no DNS lookup. They judge the host as written, so a public-looking name that resolves to an internal address, such as `metadata.google.internal`, passes them. Use them with `SafeTransport`, which checks the resolved address and the connected address.

The host check accepts an IP address without a zone suffix such as `%eth0`, or an ASCII DNS name with at least two labels, such as `api.example.com`. It refuses every other string. Convert an internationalized name to its `xn--` form first, and pass a bare host without brackets, as `ValidateURL` does with `url.Hostname()`. [Host validation](docs/host-validation.md) has the full grammar and the reasons for it, and [Blocked address ranges](docs/blocked-ranges.md) lists every refused range.

## Ports, redirects and logging

`SafeTransport` connects to port 443 only, unless you list other ports with `WithAllowedPorts`, which replaces the default. No option allows every port. The transport reads no proxy settings, so without `WithProxy` it ignores `HTTP_PROXY` and `HTTPS_PROXY`. The redirect policies refuse a hop with the hop's own `Kind`, such as `KindBadScheme`, check it again after your `next` function, and delete the `Referer` header net/http sets on it, which holds the previous URL. `WithURLPolicy(policy)` makes the transport check the URL of every `http` and `https` request against the policy, the first request and a request that reuses an HTTP/2 connection included, before a proxy is asked or a connection opened. On `SafeTransport` net/http refuses any other unregistered scheme with its own error, and a protocol registered for a scheme gets its requests unchecked. `SafeRoundTripper` takes the same options and, with `WithURLPolicy`, refuses every scheme the policy does not allow with `KindBadScheme`, because it checks the request before net/http sees it.

A transport whose `Protocols` enable unencrypted HTTP/2 without HTTP/1 refuses every connection with `KindProtocolsRefused`. `Clone` is unsupported, so call `SafeTransport` again with the same options to get a second transport.

The validation functions log nothing. Each transport or redirect refusal logs one `Warn` line with a bounded `reason` attribute and no text the caller or the peer supplied. It goes to the logger you pass with `WithLogger` or `URLPolicy.WithLogger`, or to `slog`'s default logger. [The transport](docs/transport.md) covers the options, ports, defaults and log lines.

## Outbound proxy

`WithProxy` sends the transport's connections through an HTTP, HTTPS or SOCKS5 proxy and keeps the address check on the destination. Build the proxy function from the app's `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY` settings with [envx](https://github.com/cplieger/go/tree/main/envx) and [httpclient](https://github.com/cplieger/go/tree/main/httpclient):

```go
proxy, err := envx.Proxy(httpclient.ProxyFunc)
if err != nil {
    return err
}
transport := ssrf.SafeTransport(ssrf.WithProxy(proxy))
```

The transport checks the destination as on a direct connection, then asks the proxy for a tunnel to a checked IP address, so a refused destination never reaches the proxy. Every proxied connection is a tunnel, plain `http://` included, so the proxy must allow `CONNECT` to every port you allow. Use `socks5://`, never `socks5h://`, and pass the proxy URL to `CheckProxyURL` to refuse a bad setting at startup. A proxy failure is a `*ssrf.ProxyError` whose `Reason` you can switch on, and no error or log line carries the proxy URL or its credentials.

`WithFixedHosts` lists host names fixed in your own code, and the tunnel names a listed host instead of an address, so a proxy that allows destinations by name can admit it. A listed host is not resolved, so no address check runs on it. Never fill the list from a setting, a request or an upstream answer. An entry with a leading dot, such as `.notify.windows.com`, lists each host under it that passes the host check, never the suffix itself. Every other host, a redirect off the list included, still takes a checked address.

[Connecting through a proxy](docs/proxy.md) covers the proxy URL, TLS, `NO_PROXY` hosts, the function's contract and the failure at each step.

## Unsupported by design

ssrf has no IP allow or deny lists beyond `WithAddressPolicy`, no hostname allowlist, no Happy Eyeballs fast connect and no response size limit. It also has no blanket `2001::/23` block, no ISATAP unwrapping, no built-in DNS-over-HTTPS resolver and no allow-every-port option. [Unsupported by design](docs/non-goals.md) gives the reason for each and what to use instead.

## Credits

The socket-time check uses a `net.Dialer` `ControlContext` hook the way [safedialer](https://github.com/mccutchen/safedialer) and [safeurl](https://github.com/doyensec/safeurl) do. safedialer adapts Andrew Ayer's 2019 post on preventing SSRF in Go. The typed error kinds and the port allowlist with no allow-all setting also follow safeurl.

## Documentation

- [Host validation](docs/host-validation.md) defines which hosts pass and why.
- [The transport and redirect policies](docs/transport.md) covers both checks, the options, the defaults and the log lines.
- [Connecting through a proxy](docs/proxy.md) covers `WithProxy` and `WithFixedHosts`.
- [Error kinds](docs/errors.md) lists every `Kind` and proxy `Reason` and the remedy each one asks for.
- [Blocked address ranges](docs/blocked-ranges.md) lists every refused IPv4 and IPv6 range.
- [Unsupported by design](docs/non-goals.md) lists the features left out on purpose, with the reasons.
- [Upgrading](docs/migrating.md) lists what each release asks you to change.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
