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
- Transport: `SafeTransport` with the options `WithAllowedPorts`, `WithAddressPolicy`, `WithResolver`, `WithDialer` and `WithLogger`, and the `TransportOption`, `AddressPolicy` and `Resolver` types.
- Proxy: the transport options `WithProxy`, `WithProxyTLS` and `WithFixedHosts`, the `CheckProxyURL` function, and the `ProxyError` type with its `ProxyReason` constants.
- Redirects: `SafeRedirectPolicy` and `URLPolicy.RedirectPolicy`, which check every hop and stop after 10.
- Errors: `Error`, with its `Kind` and `Msg` fields, its `Host()`, `Value()` and `Unwrap()` accessors and the `NewError` constructor for a caller's own typed refusal, the three operands behind the accessors so no default rendering of the error carries them, and the `ErrorKind` constants, whose `String` is the `reason` label the redirect, address-policy and Protocols refusal log lines carry. The transport's structural refusals and its disallowed-port refusal log finer labels of their own.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/ssrf/v2).

## Validation reads the name, the transport checks the address

`ValidateURL`, `IsPublicHost` and `URLPolicy.Validate` do no DNS lookup. They judge the host as written, so a public-looking name that resolves to an internal address passes them. The host check accepts `localhost.localdomain`, `a.localhost` and `metadata.google.internal`, and all three resolve privately. Use the validation functions with `SafeTransport`, which checks the resolved address and the connected address.

The host check accepts two kinds of host and refuses every other string, most with `KindInvalidHost`. One is an IP address without a zone suffix such as `%eth0`, which names a network interface. The other is an ASCII DNS name with at least two labels, such as `api.example.com`.

ssrf refuses a non-ASCII host instead of converting it, so convert an internationalized name to its `xn--` form first. The C library's resolver reads `0177.0.0.1`, `0x7f.0.0.1` and `127.1` as 127.0.0.1, so the check refuses any name whose last label is a number, with `KindNonPublicIP`. Pass a bare host without brackets. `ValidateURL` already does this with `url.Hostname()`.

[Host validation](docs/host-validation.md) has the full grammar and the reasons for it, and [Blocked address ranges](docs/blocked-ranges.md) lists every refused range.

## Ports, redirects and logging

`SafeTransport` connects to port 443 only, unless you list other ports with `WithAllowedPorts`. The list replaces the default, and a call with no ports keeps 443. No option allows every port. If you learn the port only at run time, validate the destination first, then build a transport that allows that one port.

The redirect policies refuse a hop with the hop's own `Kind`, such as `KindBadScheme`. The transport reads no proxy settings: without `WithProxy` it ignores `HTTP_PROXY` and `HTTPS_PROXY` and connects to the destination itself.

A transport whose `Protocols` enable unencrypted HTTP/2 without HTTP/1 refuses every connection with `KindProtocolsRefused`, with or without `WithProxy`. `net/http` then pools `http://` and `https://` connections by host and port alone, so an `https://` request could reuse a plaintext connection. The transport's dials read its `Protocols`, and under `WithProxy` its TLS settings, at each connection, so a field you set on the returned transport takes effect. `Clone` is unsupported, because a clone keeps dialing with the original transport's settings: call `SafeTransport` again with the same options to get a second one.

The validation functions log nothing. Each transport or redirect refusal logs one `Warn` line carrying a bounded `reason` attribute and counts, and no text the caller or the peer supplied. Transport lines go to the logger you pass with `WithLogger`, and redirect lines to the one you pass with `URLPolicy.WithLogger`, or each to `slog`'s default logger. [The transport](docs/transport.md) covers the options, defaults and log lines.

## Outbound proxy

`WithProxy` sends the transport's connections through an HTTP, HTTPS or SOCKS5 proxy and keeps the address check on the destination. Build the proxy function from the app's `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY` settings with [envx](https://github.com/cplieger/go/tree/main/envx) and [httpclient](https://github.com/cplieger/go/tree/main/httpclient):

```go
proxy, err := envx.Proxy(httpclient.ProxyFunc)
if err != nil {
    return err
}
transport := ssrf.SafeTransport(ssrf.WithProxy(proxy))
```

`httpclient.ProxyFunc` accepts `http://` and `https://` proxies only. For a SOCKS5 proxy, pass your own function that returns a `socks5://` URL.

The transport resolves the destination with its own resolver and checks every address, exactly as on a direct connection. It then connects to the proxy and asks it for a tunnel to a checked IP address, `CONNECT <address>:<port>` for an HTTP or HTTPS proxy and a SOCKS5 request carrying the IPv4 or IPv6 address for a SOCKS5 proxy. The proxy resolves no host outside `WithFixedHosts`. TLS to the destination still runs inside the tunnel and still verifies the destination's host name. A destination the check refuses fails before any byte reaches the proxy. Every proxied connection is a tunnel, plain `http://` destinations included, so the proxy must allow `CONNECT` to every port you allow, not only 443 as Squid's default configuration does.

- The proxy URL may be `http://`, `https://` or `socks5://`, with a host, an optional port and no path, query or fragment. Its username and password go to the proxy as `Proxy-Authorization: Basic` or as a SOCKS5 username and password. Every other scheme fails with `ProxySchemeRefused`. That includes `socks5h://`, which asks the proxy to resolve the name and so skips the check: use `socks5://`.
- To refuse a bad proxy setting at startup, pass its parsed URL to `ssrf.CheckProxyURL`. It runs the same URL checks as `WithProxy`, makes no network call and logs nothing. It returns nil when those checks pass, or the same `*ssrf.ProxyError` a dial through that URL would return before connecting. The username and password are optional, for a proxy that asks for none.
- An `https://` proxy's certificate is verified against the system roots, or against the configuration you pass with `WithProxyTLS`, for example a pool holding your private CA.
- The proxy's own address is the one address the transport's address policy does not judge, so a proxy on a private address works. The destination's port must still be in `WithAllowedPorts`.
- A host that the function sends direct, such as a `NO_PROXY` host, is dialed directly with the usual check. Allow a LAN destination with `WithAddressPolicy`.
- The function is asked once per new connection, about a request with that connection's scheme, host and port, such as `https://api.example.com:8443/`. Setting only `HTTPS_PROXY` therefore proxies HTTPS on every port and leaves HTTP direct. The function must depend on the URL alone, and a changed answer applies to new connections only.
- The transport runs TLS to the destination itself, through its `DialTLSContext`, with its `TLSClientConfig` as it stands at each connection. ALPN follows the transport's `Protocols`: HTTP/2 is offered by default and never on a transport set to HTTP/1 only. `net/http` cannot tell that dial that a request needs HTTP/1.1, so a request with an `Upgrade` header, such as a WebSocket handshake, can fail against an HTTP/2 server. Set `Protocols` to HTTP/1 only for such a client.
- A failed TLS handshake with the destination returns fixed text, `dial: origin TLS certificate verification failed` or `dial: origin TLS handshake failed`, never a certificate's host names, and `errors.As` still finds the `crypto/tls` and `crypto/x509` errors. Because the handshake runs inside `DialTLSContext`, an `httptrace.ClientTrace` sees `TLSHandshakeStart` and `TLSHandshakeDone` only after a handshake succeeded, and neither for one that failed.
- A plain `http://` request through a tunnel trusts the proxy for the response's integrity, as any plaintext hop does. `net/http` parses that response itself, and its parse errors can quote the bytes it read, so log `httpclient.CauseOf(err)` rather than the error's text for such a client.
- A proxy failure is a `*ssrf.ProxyError` whose `Reason` you can switch on. A proxy that failed on its side, usually because it could not reach the destination, with a 5xx answer to `CONNECT` or a SOCKS5 reply such as host unreachable, fails with `ProxyUnavailable`. A proxy that asks for credentials fails with `ProxyAuthRequired`, and any other refusal, such as a 403, with `ProxyRefused`. The message names the proxy's host and port and a fixed reason. No error or log line carries the proxy URL, its username, its password, or the status code or reply the proxy sent.

A proxy that allows destinations by name sees only addresses in these tunnels. `WithFixedHosts` lists host names your own code reaches, such as a library's API host, and the tunnel to a listed host names the host instead of an address, so that proxy can allow it. A listed host is neither resolved nor checked by the transport, so the list must be fixed in code, never filled from a setting, a request or an upstream answer. An entry with a leading dot, such as `.notify.windows.com`, lists every host under that suffix, never the suffix itself, and the tunnel names the requested host. Every other host, a redirect off the list included, still takes a checked address. A name-allowing proxy in front of destinations your users supply must allow by the TLS server name (SNI) or by address range instead.

## Unsupported by design

ssrf has no IP allow or deny lists beyond `WithAddressPolicy`, no hostname allowlist, no Happy Eyeballs fast connect and no response size limit. It also has no blanket `2001::/23` block, no ISATAP unwrapping, no built-in DNS-over-HTTPS resolver and no allow-every-port option. [Unsupported by design](docs/non-goals.md) gives the reason for each and what to use instead.

## Credits

The socket-time check uses a `net.Dialer` `ControlContext` hook the way [safedialer](https://github.com/mccutchen/safedialer) and [safeurl](https://github.com/doyensec/safeurl) do. safedialer adapts Andrew Ayer's 2019 post on preventing SSRF in Go. The typed error kinds and the port allowlist with no allow-all setting also follow safeurl.

## Documentation

- [Host validation](docs/host-validation.md) defines which hosts pass and why.
- [The transport and redirect policies](docs/transport.md) covers both checks, the options, the proxy path, the defaults and the log lines.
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
