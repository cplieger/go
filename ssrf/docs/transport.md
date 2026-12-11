# The transport and redirect policies

This page describes how `SafeTransport` and the redirect policies check outbound connections, what their options change and what they log, for a developer wiring them into an `http.Client`.

## Two checks on every connection

`SafeTransport` checks each connection's address twice.

1. When it dials a name, it resolves the name once, checks every returned address and fails if any one is refused. It then connects to a checked address as a literal IP. The name cannot switch to an internal address between the check and the connection, which is the attack called DNS rebinding.
2. A `net.Dialer.ControlContext` hook checks the address the socket actually connects to, after the operating system has the address and before the TCP handshake. The hook accepts only `tcp4` and `tcp6` connections.

Both checks also enforce the allowed ports. The DNS lookup has a 5-second timeout. When a name resolves to more than eight addresses, all of them are checked and only the first eight are dialed, which bounds the time a hostile resolver can cost you. The addresses are dialed in order and share the dial's time as `net.Dialer` shares it for a name: each gets the time left divided by the addresses left, at least 2 seconds, so a blackholed first address, such as a stale IPv6 route, leaves time for the next one.

Every connection, TLS and HTTP/2 included, goes through this dial path. The transport's `Proxy` field stays nil, so it ignores `HTTP_PROXY` and `HTTPS_PROXY`. It connects to the destination itself, or through the proxy you name with `WithProxy`, as [Through a proxy](#through-a-proxy) describes.

Each dial first reads the transport's `Protocols`. While they enable unencrypted HTTP/2 (`SetUnencryptedHTTP2`) and not HTTP/1, every dial, direct or through a proxy, is refused with `KindProtocolsRefused` before the port check and before a `WithProxy` function is asked. Under that set, Go 1.27.5's HTTP/2 pool keys connections by host and port alone, whatever the scheme. An `https://` request would reuse a prior-knowledge `h2c` connection dialed for `http://` and travel unencrypted, without a TLS dial. Turn HTTP/1 on or unencrypted HTTP/2 off.

## Options

| Option | Effect |
| --- | --- |
| `WithAllowedPorts(...uint16)` | Replaces the allowed ports, 443 by default. Calling it with no ports keeps the default, and a later call replaces an earlier one |
| `WithAddressPolicy(AddressPolicy)` | Replaces `IsPublicAddr` with your own allow or deny function, called on each address after IPv4-mapped IPv6 addresses are unwrapped |
| `WithResolver(Resolver)` | Replaces `net.DefaultResolver`, for example with a test resolver or a DNS-over-HTTPS client |
| `WithDialer(*net.Dialer)` | Replaces the dialer, so you can set its timeout and keep-alive |
| `WithLogger(*slog.Logger)` | Sends the transport's refusal lines to this logger instead of `log/slog`'s default |
| `WithProxy(func(*http.Request) (*url.URL, error))` | Sends each new connection through the proxy the function names, or directly when it answers nil, and sets `DialTLSContext` |
| `WithProxyTLS(*tls.Config)` | Replaces the TLS configuration for an `https://` proxy, copied when the option is applied |
| `WithFixedHosts(...string)` | Lists the hosts a proxy tunnel names instead of a checked address, an entry with a leading dot naming every host under it. A later call replaces an earlier one |

A nil policy, resolver, dialer, logger, proxy function or proxy TLS configuration is ignored, and the default stays. A refusal by your own address policy reports `KindPolicyDenied`, and a refusal by the default policy reports `KindNonPublicIP`. A resolver answer that is a zero `netip.Addr` or carries an IPv6 zone such as `%eth0` is refused with `KindNonPublicIP` before any policy sees it, because a zone drops out of every range check and out of the address a SOCKS5 proxy is sent.

`SafeTransport` copies the dialer you passed to `WithDialer` when it builds the transport, so ssrf never changes yours, and a change you make to it afterwards reaches no dial, direct or through a proxy. On the copy it always installs its own `ControlContext` hook, in place of yours, and clears `Control`, which `net.Dialer` ignores once `ControlContext` is set.

## Through a proxy

With `WithProxy`, each new connection asks the function where to go. `httpclient.ProxyFunc` checks a proxy URL with the same rules as `CheckProxyURL`, except that it accepts `socks5h://` and a zoned IPv6 address, which this transport refuses, so use `socks5://` for a SOCKS5 proxy. A nil answer, such as for a `NO_PROXY` host, dials directly with both checks, as above. Allow a LAN destination with `WithAddressPolicy`. A proxy URL takes this path:

1. The destination's port must be in the allowed set, and the proxy URL must be `http://`, `https://` or `socks5://` with a host, an optional port (80, 443 and 1080 by default) and no path, query or fragment. `socks5h://` and every other scheme fail with `ProxySchemeRefused` and are never dialed, because a proxy that resolves the name would skip the check. `CheckProxyURL` runs this URL check alone, with no network call and no log line, so you can refuse a bad proxy setting at startup with the reason a dial would give.
2. The destination is resolved with the transport's resolver and every address is checked under the address policy, exactly as on a direct dial. A refusal is the same `*ssrf.Error`, returned before the proxy is dialed.
3. The transport connects to the proxy. Its address is resolved once per connection with the same resolver and is not judged by the address policy, so a proxy on a private address works. The transport dials that address as an IP literal and runs no `Control` or `ControlContext` hook on it, neither its own nor yours.
4. An `https://` proxy gets a TLS handshake first, verified against the system roots or the configuration from `WithProxyTLS`. An empty `ServerName` takes the proxy URL's host, and no client certificate is sent unless the configuration sets one.
5. The transport opens a tunnel to a checked address. An HTTP or HTTPS proxy receives `CONNECT <address>:<port> HTTP/1.1`, with IPv6 addresses in brackets, the same authority as `Host`, and `Proxy-Authorization: Basic` from the URL's username and password, which are optional for a proxy that asks for none. Its answer is read up to 16 KiB, a status line that is not HTTP/1.0 or HTTP/1.1 fails as malformed, and any status but 2xx fails. A 407 fails with `ProxyAuthRequired`, a 5xx with `ProxyUnavailable` and any other status with `ProxyRefused`. A SOCKS5 proxy gets the RFC 1928 handshake, with the RFC 1929 username and password when the URL has them, and a CONNECT naming the IPv4 or IPv6 address. A SOCKS5 failure reply fails with `ProxyUnavailable` for general failure, network or host unreachable, connection refused and TTL expired, and with `ProxyRefused` for any other.
6. Like a direct dial, the first eight checked addresses are tried in order, each through its own tunnel, and a `tcp4` or `tcp6` dial keeps the addresses of its family. A refusal, an unavailable answer, a close or a timeout after the proxy received the whole tunnel request moves on to the next address. Any other failure ends the attempt, because every next address goes through the same proxy and would meet it again: a failed lookup or dial of the proxy, a 407, a malformed answer, a close or a timeout during the https proxy's TLS handshake or the SOCKS5 login, and a write of the tunnel request that fails before all of it is sent, included. The addresses share the dial's deadline as on a direct dial: the dialer's timeout from the start of the attempts, its `Deadline` or the context's deadline, whichever comes first, so the dialer's timeout applies under `net/http`, whose dial context has no deadline. The proxy's own addresses share each attempt's part the same way. Each attempt's proxy dial and tunnel handshake together are bounded by its share, and the handshake also by 10 seconds, so a single address gets the dialer's whole timeout for both. A dial on a network other than `tcp`, `tcp4` or `tcp6` is refused as on a direct dial.

Every proxied connection is a tunnel, plain `http://` destinations included, so the proxy must allow `CONNECT` to every port you allow, not only 443 as Squid's default configuration does. An `http://` request is sent over the tunnel as over a plain connection. For an `https://` request the transport runs the TLS handshake itself, in its `DialTLSContext`, with its `TLSClientConfig` as it stands at that dial, `ServerName` defaulting to the destination's host, and `TLSHandshakeTimeout`, whose expiry fails the dial with an i/o timeout error, never `context.DeadlineExceeded`. ALPN follows the transport's `Protocols`: `h2` is offered only when the transport runs HTTP/2, which it does by default, so HTTP/2 works as on a direct dial and an HTTP/1-only transport stays on HTTP/1.1. `net/http` cannot tell this dial that a request needs HTTP/1.1, so a request with an `Upgrade` header, such as a WebSocket handshake, can fail against an HTTP/2 server. Set `Protocols` to HTTP/1 only for such a client. A failed handshake returns fixed text, `dial: origin TLS certificate verification failed` or `dial: origin TLS handshake failed`, so no certificate host name reaches the message. `Unwrap` keeps the `crypto/tls` error, so `errors.As` finds `*tls.CertificateVerificationError`, `x509.HostnameError` and the rest, and a plain-HTTP answer still matches `http.ErrSchemeMismatch`. `net/http` calls the `httptrace` TLS hooks around a custom `DialTLSContext` only after it returns a connection, so a trace sees `TLSHandshakeStart` and `TLSHandshakeDone` only once the handshake succeeded, and neither for a failed one. `Clone` is unsupported, as [Defaults](#defaults) says.

An `http://` request through a tunnel trusts the proxy for the response's integrity, as any plaintext hop does: bytes the proxy writes after its tunnel answer reach `net/http`'s response parser. Errors from that parser are `net/http`'s own and can quote what it read, so they are outside ssrf's fixed-text errors. `httpclient.CauseOf` reduces such an error to a cause name you can log.

`net/http` calls `DialTLSContext` for `https://` requests and `DialContext` for `http://` ones, so each new connection asks the function once, about a `GET scheme://host:port/` request of its own scheme. Setting only `HTTPS_PROXY` therefore proxies HTTPS on every port and leaves HTTP direct. The function must depend on the URL alone. `net/http` pools idle connections by scheme, host and port, so a pooled connection matches the answer each of its requests would get, and a changed answer reaches new connections only. Call `CloseIdleConnections` after changing it. That pooling holds for HTTP/1.1 and for HTTP/2 over TLS, and the transport refuses the one `Protocols` set under which it does not, as [Two checks on every connection](#two-checks-on-every-connection) describes.

A proxy that allows destinations by name sees only addresses in these tunnels. `WithFixedHosts` lists host names fixed in your own code, such as a library's API host. A tunnel to a listed host names it, `CONNECT api.example.com:443` or a SOCKS5 domain-name request, and the transport neither resolves nor checks it, so a proxy that allows destinations by name can admit it. Entries match ignoring ASCII case and one trailing dot. An entry that is not a host name the host check accepts fails every proxied connection with `ProxyFixedHostInvalid`. Never fill the list from a setting, a request or an upstream answer. A redirect to an unlisted host takes a checked address, and a direct connection ignores the list. A name-allowing proxy in front of destinations your users supply must allow by the TLS server name (SNI) or by address range instead.

An entry with a leading dot, such as `.notify.windows.com`, lists every host with at least one label before that suffix: it admits `wns2-db5p.notify.windows.com` and refuses both `notify.windows.com` and `evilnotify.windows.com`, which take a checked address. The entry is checked without its dot, so `.`, `..` or an entry holding an empty label fails with `ProxyFixedHostInvalid`. A host under the suffix must pass the host check itself, and the tunnel names that host, lowercase and without a trailing dot, never the suffix: `CONNECT wns2-db5p.notify.windows.com:443`.

## Ports

No option allows every port. An empty set refuses every port. When your peer sits on a port you cannot know in advance, build the transport once the destination is known and pass that single port. Pinning a destination you have already validated is a stronger check than a standing policy that allows any port.

## Defaults

| Setting | Default |
| --- | --- |
| Dial timeout | 10 seconds |
| TCP keep-alive | 30 seconds |
| TLS handshake timeout | 10 seconds |
| Response header timeout | 15 seconds |
| Expect-continue timeout | 1 second |
| Idle connection timeout | 90 seconds |
| Idle connections | 100 in total, 4 per host |
| HTTP/2 | attempted |
| HTTP/2 PING (`HTTP2.SendPingTimeout`) | sent after 10 seconds with no frame read |
| HTTP/2 PING timeout (`HTTP2.PingTimeout`) | 3 seconds, then the connection closes |

`SafeTransport` returns a plain `*http.Transport`, so you can change any of these fields on the value it returns. Leave `DialContext`, and `DialTLSContext` under `WithProxy`, in place, because they carry both checks. A wrapper that calls them keeps the checks. Those dials read the transport they were built for, its `Protocols` and, under `WithProxy`, its TLS settings, so `Clone` is unsupported: a clone's dials keep reading the original transport. Call `SafeTransport` again with the same options instead. Under `WithProxy`, `DialTLSContext` runs the checked dial itself and never calls the transport's `DialContext`, so a wrapper around `DialContext` sees `http://` connections only: wrap `DialTLSContext` too to see `https://` ones.

The PING closes an HTTP/2 connection whose peer went silent at most 13 seconds after the last frame it read. That is below the 15-second response header timeout, so a request waiting on a silent connection fails with `http2: client connection lost` before its header timeout. A retry then dials a new connection. Only a request whose deadline is above 13 seconds gets that fast close. A request with a shorter `http.Client.Timeout` or context deadline times out on its own, and a request sent before the close can reuse the dead connection.

If you lower `ResponseHeaderTimeout`, lower both `HTTP2` timeouts with it so their sum stays below it.

Some servers answer a PING with `GOAWAY` and the code `ENHANCE_YOUR_CALM`, meaning too many pings. That ends the idle connection, and the next request, a `POST` included, opens a new one. A PING goes out only after 10 seconds with no frame read, so an idle connection takes at most 8 of them before the 90-second idle timeout closes it.

## Redirect policies

`SafeRedirectPolicy(next)` and `URLPolicy.RedirectPolicy(next)` are `CheckRedirect` functions. They check each hop's URL against the policy's schemes and the host rules on [Host validation](host-validation.md), and stop after 10 redirects with `KindTooManyRedirects`. `SafeRedirectPolicy` allows HTTPS only. If you passed a `next` function, they call it when a hop passes, so you can add your own redirect logic.

A hop the policy itself refuses returns an `*ssrf.Error` that carries the hop's own `Kind`, such as `KindBadScheme`. So `errors.As` on the client's error reports the real reason. A hop that `next` refuses returns `next`'s own error, such as httpclient's `*RedirectRefusedError`.

The redirect policies decide where a request may go, not what it carries. `net/http` drops `Authorization`, `Www-Authenticate`, `Cookie`, `Cookie2`, `Proxy-Authorization` and `Proxy-Authenticate` only once a redirect leaves the first request's host name and its subdomains, whatever the port. A 301, 302 or 303 sends the next request without a body, turning a `POST` into a `GET`. From that hop on it also drops `Content-Encoding`, `Content-Language`, `Content-Location` and `Content-Type`. It copies every other header you set, custom credential headers included, to the next hop.

A key in a custom header such as `X-Api-Key` therefore reaches any public host a redirect names. When the transport allows more than one port, a policy that keeps each hop on the same host still follows a hop to another port. That port can be another service, and it receives the credential headers you set: `Authorization`, `Cookie` and custom ones such as `X-Api-Key`. For a request that carries a credential, pass a `next` that follows only the first request's scheme, host and port, or refuse every redirect. [httpclient](https://github.com/cplieger/go/tree/main/httpclient#credentials-in-logs-and-redirects) provides one as `httpclient.RedirectPolicy(httpclient.WithSameOrigin(true))`.

Schemes are a `URLPolicy` setting and never a transport option. Use one `URLPolicy` for the first request and for its redirects, and the transport for the addresses and ports.

## Logging

The validation functions do not log. `ValidateURL`, `URLPolicy.Validate` and `IsPublicHost` return their verdict and nothing else. The returned `*Error` carries `Kind` and `Msg`, with the refused host, the refused value and the cause behind `Host()`, `Value()` and `Unwrap()`, so you already hold everything a log line could say, and you decide whether to record it, at your level, through your logger.

The transport logs, because you cannot see its refusals otherwise. The dial path, the `ControlContext` hook and the redirect policies run inside `net/http`, where a refusal can be retried or wrapped before it reaches you. Each refusal emits one `Warn` line, `ssrf dial blocked`, `ssrf control blocked` or `ssrf redirect blocked`. A proxy failure emits one `ssrf proxy failed` line carrying only its `reason`: `Debug` for `lookup_failed`, `dial_failed`, `timeout` and `closed`, which are network faults, and for `unavailable`, a failure on the proxy's side after which the next address is tried, and `Warn` for the rest. The line never carries the proxy URL, its username or its password. A dial that fails without a refusal, such as a failed DNS lookup or every address being unreachable, is not a block. It logs a `Debug` line, `ssrf dial failed`, and its error carries no `SSRF` prefix, since you receive it unchanged.

Each line has a bounded snake_case `reason` attribute such as `non_public_ip`, `bad_port` or `too_many_redirects`, which you can count on a dashboard.

Every dial, control and redirect line is logged with the context of the dial or the redirected request, so a handler can read a value such as a trace ID from it. The dial and control lines go to the logger you pass with `WithLogger`, so a program running one transport per peer can add the peer's name to every line. Without it they go to `log/slog`'s default logger at the time each line is written. A `URLPolicy`'s redirect lines go to the logger you give it with `URLPolicy.WithLogger`, and otherwise to the default logger. `SafeRedirectPolicy` always uses the default. Both `WithLogger` forms ignore a nil logger and keep the one set before.

Every untrusted value in those lines is sanitized and length-bounded first. A host, address or port is attacker-influenced by definition, and `slog`'s `JSONHandler` escapes what JSON requires and U+2028 and U+2029, nothing more. C1 control characters and Unicode bidirectional controls would otherwise reach your log pipeline intact. Each value is capped at the longest legal length for its kind, 253 bytes for a host with the `...` marking a cut counted inside, so a real host is never cut. The cap also stops one refusal from writing an attacker-sized record.

The lines leave out every operand, not only the ones a bound cannot make safe. A refused redirect's line carries its reason alone, not its URL and not its host: the peer chose that target, and a token in the path or query would survive `URL.Redacted`, which masks only a password. A refused address, an unparseable port's text and a dial cause's rendered text are all absent too. What a line does carry is the reason, the counts (`hops`, `resolved`, `dialing`, `ips_tried`), a refused port that parsed, the network, and a resolved address without its IPv6 zone. The refused host and value travel on the returned `*ssrf.Error`, behind `Host()` and `Value()`, for a caller that decides to look.

To record a refusal yourself, take its classification from the error. `Kind` is the package's own value and carries nothing a caller wrote, so it is safe in any sink:

```go
if err := ssrf.ValidateURL(raw); err != nil {
    var serr *ssrf.Error
    if errors.As(err, &serr) {
        slog.Warn("refused an outbound URL", "kind", serr.Kind)
    }
}
```

`serr.Host()` hands back the host under the same sanitize-and-bound policy the transport's own lines use, but it is the host your caller asked for: put it in a message that caller reads, and add it to a log record only where you know the value is not a secret.
