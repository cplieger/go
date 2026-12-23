# Connecting through a proxy

This page describes how `SafeTransport` sends its connections through the HTTP, HTTPS or SOCKS5 proxy you name with `WithProxy`. It is for a developer who runs an `http.Client` behind an outbound proxy. [The transport](transport.md) covers the direct connection, the options and the log lines.

## Choosing the proxy for each connection

With `WithProxy`, each new connection asks the function where to go. `httpclient.ProxyFunc` checks a proxy URL with the same rules as `CheckProxyURL`, except that it accepts `socks5h://` and a zoned IPv6 address. This transport refuses both, so use `socks5://` for a SOCKS5 proxy. A nil answer, such as for a `NO_PROXY` host, dials directly with both checks [the transport describes](transport.md#two-checks-on-every-connection). Allow a LAN destination with `WithAddressPolicy`.

`net/http` calls `DialTLSContext` for `https://` requests and `DialContext` for `http://` ones. So each new connection asks the function once, about a `GET scheme://host:port/` request of its own scheme. Setting only `HTTPS_PROXY` therefore proxies HTTPS on every port and leaves HTTP direct.

The function must depend on the URL alone. `net/http` pools idle connections by scheme, host and port, so a pooled connection matches the answer each of its requests would get. A changed answer reaches new connections only, so call `CloseIdleConnections` after changing it. That pooling holds for HTTP/1.1 and for HTTP/2 over TLS. The transport refuses the one `Protocols` set under which it does not, as [Two checks on every connection](transport.md#two-checks-on-every-connection) describes.

## The path of a proxied connection

A proxy URL takes this path:

1. The destination's port must be in the allowed set. The proxy URL is checked with `CheckURL` from [proxyrule](../../proxyrule), the grammar httpclient's `ProxyFunc` uses too. The scheme must be `http`, `https`, `socks5` or `socks5h` in lowercase. A URL from `url.Parse` already is; one you build in code must write it that way. The URL needs a host, and an IPv6 host goes in brackets. It has no path other than `/`, no query and no fragment. Its port is optional and defaults to 80, 443 or 1080. Any other scheme fails with `ProxySchemeRefused`, and any other broken rule with `ProxyInvalidURL`.
2. A URL that passes the grammar meets two more rules, in this order. A `socks5h://` URL fails with `ProxySchemeRefused`, because its proxy resolves the destination's name itself and would skip the address check. Any other URL whose host has a zone, such as `[fe80::1%25eth0]`, fails with `ProxyInvalidURL`, because a zone names an interface of this host. Neither is dialed. `CheckProxyURL` runs this URL check alone, with no network call and no log line. You can call it at startup to refuse a bad proxy setting with the reason a dial would give.
3. The destination is resolved with the transport's resolver and every address is checked under the address policy, exactly as on a direct dial. A refusal is the same `*ssrf.Error`, returned before the proxy is dialed.
4. The transport connects to the proxy. Its address is resolved once per connection with the same resolver. The address policy does not judge it, so a proxy on a private address works. The transport dials that address as an IP literal and runs no `Control` or `ControlContext` hook on it, neither its own nor yours.
5. An `https://` proxy gets a TLS handshake first, verified against the system roots or the configuration from `WithProxyTLS`. An empty `ServerName` takes the proxy URL's host, and no client certificate is sent unless the configuration sets one.
6. The transport opens a tunnel to a checked address. An HTTP or HTTPS proxy receives `CONNECT <address>:<port> HTTP/1.1`, with IPv6 addresses in brackets and the same authority as `Host`. It also receives `Proxy-Authorization: Basic` from the URL's username and password, which are optional for a proxy that asks for none.
7. The proxy's answer is read up to 16 KiB. A longer answer fails as malformed. A status line that is not HTTP/1.0 or HTTP/1.1 fails the same way. So does a 2xx answer that arrives with more bytes after it in the same read. Any status but 2xx fails. A 407 fails with `ProxyAuthRequired`. A 5xx fails with `ProxyUnavailable`, except a 501, 505, 506, 508, 510 or 511, whose definition says a retry gets the same answer. Those and any other status fail with `ProxyRefused`.
8. A SOCKS5 proxy gets the RFC 1928 handshake instead, with the RFC 1929 username and password when the URL has them. Its CONNECT names the IPv4 or IPv6 address. A failure reply of general failure, network or host unreachable, connection refused or TTL expired fails with `ProxyUnavailable`. Any other failure reply fails with `ProxyRefused`.

A dial on a network other than `tcp`, `tcp4` or `tcp6` is refused as on a direct dial.

## Trying each address

Like a direct dial, the first eight checked addresses are tried in order, each through its own tunnel. A `tcp4` or `tcp6` dial keeps the addresses of its family. A refusal, an unavailable answer, a close or a timeout after the proxy received the whole tunnel request moves on to the next address.

Any other failure ends the attempt, because every next address goes through the same proxy and would meet it again. These failures end it:

- a failed lookup or dial of the proxy
- a failed TLS handshake with an `https://` proxy, a refused certificate included
- a failure in the SOCKS5 greeting or login, a refused login included
- a write of the tunnel request that fails before all of it is sent
- a 407 or a malformed answer

The addresses share the dial's deadline as on a direct dial. That deadline is the earliest of the dialer's timeout from the start of the attempts, its `Deadline` and the context's deadline. So the dialer's timeout applies under `net/http`, whose dial context has no deadline. The proxy's own addresses share each attempt's part the same way.

Each attempt's proxy dial and tunnel handshake together are bounded by its share. The handshake is also bounded by 10 seconds. So a single address gets the dialer's whole timeout for both.

## Requests through the tunnel

Every proxied connection is a tunnel, plain `http://` destinations included. So the proxy must allow `CONNECT` to every port you allow, not only 443 as Squid's default configuration does. An `http://` request is sent over the tunnel as over a plain connection.

For an `https://` request the transport runs the TLS handshake itself, in its `DialTLSContext`. It uses its `TLSClientConfig` as it stands at that dial, with `ServerName` defaulting to the destination's host. `TLSHandshakeTimeout` bounds the handshake, and its expiry fails the dial with an i/o timeout error, never `context.DeadlineExceeded`.

ALPN follows the transport's `Protocols`. `h2` is offered only when the transport runs HTTP/2, which it does by default. So HTTP/2 works as on a direct dial, and an HTTP/1-only transport stays on HTTP/1.1. `net/http` cannot tell this dial that a request needs HTTP/1.1. A request with an `Upgrade` header, such as a WebSocket handshake, can then fail against an HTTP/2 server. Set `Protocols` to HTTP/1 only for such a client, on the transport `SafeTransport` returns.

A failed handshake returns fixed text, `dial: origin TLS certificate verification failed` or `dial: origin TLS handshake failed`, so no certificate host name reaches the message. `Unwrap` keeps the `crypto/tls` error, so `errors.As` finds `*tls.CertificateVerificationError`, `x509.HostnameError` and the rest. A plain-HTTP answer still matches `http.ErrSchemeMismatch`.

`net/http` calls the `httptrace` TLS hooks around a custom `DialTLSContext` only after it returns a connection. A trace therefore sees `TLSHandshakeStart` and `TLSHandshakeDone` only once the handshake succeeded, and neither for a failed one. `Clone` is unsupported, as [Defaults](transport.md#defaults) says.

An `http://` request through a tunnel trusts the proxy for the response's integrity, as any plaintext hop does. Bytes the proxy writes after its tunnel answer reach `net/http`'s response parser. Errors from that parser are `net/http`'s own and can quote what it read, so they are outside ssrf's fixed-text errors. `httpclient.CauseOf` reduces such an error to a cause name you can log.

## Proxies that allow destinations by name

A proxy that allows destinations by name sees only addresses in these tunnels. `WithFixedHosts` lists host names fixed in your own code, such as a library's API host. A tunnel to a listed host names it, as `CONNECT api.example.com:443` or a SOCKS5 domain-name request. The transport does not resolve a listed host, and no address check runs on it. So a proxy that allows destinations by name can admit it. A host under an entry with a leading dot must still pass the host check.

Entries match ignoring ASCII case and one trailing dot. An entry that is not a host name the host check accepts fails every proxied connection with `ProxyFixedHostInvalid`. Never fill the list from a setting, a request or an upstream answer. A redirect to an unlisted host takes a checked address, and a direct connection ignores the list. A name-allowing proxy in front of destinations your users supply must allow by the TLS server name (SNI) or by address range instead.

An entry with a leading dot, such as `.notify.windows.com`, lists every host with at least one label before that suffix. It admits `wns2-db5p.notify.windows.com` and refuses both `notify.windows.com` and `evilnotify.windows.com`, which take a checked address. The entry is checked without its dot, so `.`, `..` or an entry holding an empty label fails with `ProxyFixedHostInvalid`. A host under the suffix must pass the host check itself. The tunnel names that host, lowercase and without a trailing dot, never the suffix, as in `CONNECT wns2-db5p.notify.windows.com:443`.
