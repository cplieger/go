# The transport and redirect policies

This page describes how `SafeTransport`, `SafeRoundTripper` and the redirect policies check outbound connections, what their options change and what they log. It is for a developer wiring them into an `http.Client`.

## Two checks on every connection

`SafeTransport` checks each connection's address twice.

1. When it dials a name, it resolves the name once, checks every returned address and fails if any one is refused. It then connects to a checked address as a literal IP. The name cannot switch to an internal address between the check and the connection, which is the attack called DNS rebinding.
2. A `net.Dialer.ControlContext` hook checks the address the socket actually connects to, after the operating system has the address and before the TCP handshake. The hook accepts only `tcp4` and `tcp6` connections.

Both checks also enforce the allowed ports. The DNS lookup has a 5-second timeout. When a name resolves to more than eight addresses, all of them are checked and only the first eight are dialed. That bounds the time a hostile resolver can cost you.

The addresses are dialed in order and share the dial's time as `net.Dialer` shares it for a name. Each gets the time left divided by the addresses left, and at least 2 seconds while that much is left. So a blackholed first address, such as a stale IPv6 route, leaves time for the next one.

Every connection, TLS and HTTP/2 included, goes through this dial path. The transport reads no proxy settings, so it ignores `HTTP_PROXY` and `HTTPS_PROXY`: its `Proxy` field is nil, or under `WithURLPolicy` holds that option's check, which names no proxy. It connects to the destination itself, or through the proxy you name with `WithProxy`, as [Connecting through a proxy](proxy.md) describes.

Each dial first reads the transport's `Protocols`. While they enable unencrypted HTTP/2 (`SetUnencryptedHTTP2`) and not HTTP/1, every dial is refused with `KindProtocolsRefused`. That holds for a direct dial and a proxied one, and the refusal comes before the port check and before a `WithProxy` function is asked. Under that set, Go 1.27.5's HTTP/2 pool keys connections by host and port alone, whatever the scheme. An `https://` request would reuse a prior-knowledge `h2c` connection dialed for `http://` and travel unencrypted, without a TLS dial. Turn HTTP/1 on or unencrypted HTTP/2 off.

## Options

| Option | Effect |
| --- | --- |
| `WithAllowedPorts(...uint16)` | Replaces the allowed ports, 443 by default. Calling it with no ports keeps the default, and a later call replaces an earlier one |
| `WithAddressPolicy(AddressPolicy)` | Replaces `IsPublicAddr` with your own allow or deny function, called on each address after IPv4-mapped IPv6 addresses are unwrapped |
| `WithResolver(Resolver)` | Replaces `net.DefaultResolver`, for example with a test resolver or a DNS-over-HTTPS client |
| `WithDialer(*net.Dialer)` | Replaces the dialer, so you can set its timeout and keep-alive |
| `WithLogger(*slog.Logger)` | Sends the transport's log lines, proxy lines included, to this logger instead of `log/slog`'s default |
| `WithProxy(func(*http.Request) (*url.URL, error))` | Sends each new connection through the proxy the function names, or directly when it answers nil, and sets `DialTLSContext` |
| `WithProxyTLS(*tls.Config)` | Replaces the TLS configuration for an `https://` proxy, copied when the option is applied |
| `WithFixedHosts(...string)` | Lists hosts a proxy tunnel names instead of a checked address, `.example.com` covering every host under it. A later call replaces the list |
| `WithURLPolicy(URLPolicy)` | Checks the URL of every `http` and `https` request against the policy, the first request, each redirect hop and each reused connection included, before a connection is chosen or opened. Under `SafeRoundTripper` it checks every request, whatever the scheme. A later call replaces the policy |

A nil policy, resolver, dialer, logger, proxy function or proxy TLS configuration is ignored, and the default stays. A refusal by your own address policy reports `KindPolicyDenied`, and a refusal by the default policy reports `KindNonPublicIP`.

A resolver answer that is a zero `netip.Addr` or carries an IPv6 zone such as `%eth0` is refused with `KindNonPublicIP` before any policy sees it. That is because a zone would drop out of every range check and out of the address a SOCKS5 proxy is sent.

`SafeTransport` copies the dialer you passed to `WithDialer` when it builds the transport, so ssrf never changes yours. A change you make to it afterwards reaches no dial, direct or through a proxy. On the copy it always installs its own `ControlContext` hook, in place of yours, and clears `Control`, which `net.Dialer` ignores once `ControlContext` is set.

## Checking every request's URL

The address checks run when a connection is dialed, so on their own they let a request with a refused scheme, `localhost` or a bare name reach the dial, and a request that reuses a pooled connection skips them. `WithURLPolicy(policy)` checks each `http` and `https` request's URL with the rules of `policy.Validate` first. The option registers the check as the transport's `http` and `https` protocol, which `RoundTrip` asks before it looks for a cached HTTP/2 connection, takes a pooled connection or dials, so a request that reuses an HTTP/2 connection is checked too. It also sets the check as the transport's `Proxy` field, which net/http calls for a request that must use HTTP/1 and for `NewClientConn`. So a refused URL opens no connection and never reaches a `WithProxy` function or a proxy. `NewClientConn` checks the address it connects to, and the requests you then send on that `ClientConn` go to that address without a check.

On the transport `SafeTransport` returns, a URL whose scheme is neither `http` nor `https` never reaches the check. net/http refuses it with its own `unsupported protocol scheme` error, not an `*ssrf.Error`, and opens no connection, or hands it to a protocol you registered for that scheme. An `https` URL with an empty host is refused with `KindEmptyHost`. An `http` one gets `KindBadScheme` under the HTTPS-only default, because the scheme is judged before the host, and `KindEmptyHost` when the policy allows `http`.

A refusal is an `*ssrf.Error` with the `Kind` that `policy.Validate` gives the URL, such as `KindBadScheme`, and a `Msg` that starts with `request blocked (SSRF):`. It is logged as `ssrf.request.blocked` on the transport's `WithLogger` logger, not on the policy's. Leave `Proxy` and the registered protocols in place on the transport `SafeTransport` returns, because they hold the check, and name a proxy with `WithProxy`. `RegisterProtocol` for `http` or `https` panics on that transport, because the check already holds both schemes. Use the same `URLPolicy` for the transport and the client's `CheckRedirect`.

`SafeRoundTripper(opts...)` takes the same options and puts the check in front of the transport, so it judges every request before net/http sees it. So a scheme the policy does not allow, such as `ftp`, gets `KindBadScheme`, and an allowed one still needs an allowed host. Nothing can reach that transport to change a field, register a protocol or clone it around the check. Use `SafeTransport` when you need to set a field, such as `Protocols` or `TLSClientConfig`. `SafeRoundTripper` passes `CloseIdleConnections` on, so `http.Client.CloseIdleConnections` still reaches that transport. Without `WithURLPolicy` it returns the transport `SafeTransport` returns, with nothing in front.

## Through a proxy

`WithProxy` sends each new connection through an HTTP, HTTPS or SOCKS5 proxy. The transport checks the destination as on a direct dial and asks the proxy for a tunnel to a checked address. So a refused destination never reaches the proxy. Only a host you list with `WithFixedHosts` is sent by name, unresolved. [Connecting through a proxy](proxy.md) covers the proxy URL, the tunnel, TLS to the destination, retries across addresses, `WithFixedHosts` and the failure at each step.

## Ports

No option allows every port. When your peer sits on a port you cannot know in advance, build the transport once the destination is known and pass that single port. Pinning a destination you have already validated is a stronger check than a standing policy that allows any port.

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

`SafeTransport` returns a plain `*http.Transport`, so you can change any of these fields on the value it returns. Leave `DialContext`, `DialTLSContext` under `WithProxy`, and `Proxy` and the `http` and `https` protocols under `WithURLPolicy` in place, because they carry the checks. A wrapper that calls them keeps the checks. An `http/2` protocol you register, such as `golang.org/x/net/http2` with a connection pool of its own, takes `https` requests before the `WithURLPolicy` check.

Those dials read the transport they were built for, its `Protocols` and, under `WithProxy`, its TLS settings. A clone's dials would keep reading the original transport, and a clone gets no registered protocols, so under `WithURLPolicy` it skips the check on a reused HTTP/2 connection. `Clone` is unsupported. Call `SafeTransport` again with the same options instead.

Under `WithProxy`, `DialTLSContext` runs the checked dial itself and never calls the transport's `DialContext`. A wrapper around `DialContext` therefore sees `http://` connections only. Wrap `DialTLSContext` too to see `https://` ones.

The PING closes an HTTP/2 connection whose peer went silent at most 13 seconds after the last frame it read. That is below the 15-second response header timeout, so a request waiting on a silent connection fails with `http2: client connection lost` before its header timeout. A retry then dials a new connection. Only a request whose deadline is above 13 seconds gets that fast close. A request with a shorter `http.Client.Timeout` or context deadline times out on its own. A request sent before the close can reuse the dead connection.

If you lower `ResponseHeaderTimeout`, lower both `HTTP2` timeouts with it so their sum stays below it.

Some servers answer a PING with `GOAWAY` and the code `ENHANCE_YOUR_CALM`, meaning too many pings. That ends the idle connection, and the next request, a `POST` included, opens a new one. A PING goes out only after 10 seconds with no frame read. So an idle connection takes at most 8 of them before the 90-second idle timeout closes it.

## Redirect policies

`SafeRedirectPolicy(next)` and `URLPolicy.RedirectPolicy(next)` are `CheckRedirect` functions. They check each hop's URL against the policy's schemes and the host rules on [Host validation](host-validation.md), and follow 9 redirects, refusing the 10th with `KindTooManyRedirects`, as net/http's own default does. `SafeRedirectPolicy` allows HTTPS only. If you passed a `next` function, they call it when a hop passes, so you can add your own redirect logic. When `next` answers nil they check the hop again, because `next` can rewrite `req.URL`, and refuse a rewritten target with the same `*ssrf.Error` the first check gives. A `next` that leaves `req.URL` nil gets `KindInvalidURL`.

net/http gives each hop a `Referer` header holding the previous URL, path and query included, or keeps the one you set. Both policies delete it from each hop they follow, before `next` runs and again after it, so `next` neither sees it nor puts it back.

The stop at the 10th redirect is ssrf's own. A `next` with a hop cap of its own, such as httpclient's `RedirectPolicy`, counts the same hops, so the lower cap stops the chain.

A hop the policy itself refuses returns an `*ssrf.Error` that carries the hop's own `Kind`, such as `KindBadScheme`. So `errors.As` on the client's error reports the real reason. A hop that `next` refuses returns `next`'s own error, such as httpclient's `*RedirectRefusedError`.

The redirect policies decide where a request may go, not what it carries. `net/http` drops `Authorization`, `Www-Authenticate`, `Cookie`, `Cookie2`, `Proxy-Authorization` and `Proxy-Authenticate` only once a redirect leaves the first request's host name and its subdomains, whatever the port. A 301, 302 or 303 sends the next request without a body, turning a `POST` into a `GET`. From that hop on it also drops `Content-Encoding`, `Content-Language`, `Content-Location` and `Content-Type`. It copies every other header you set, custom credential headers included, to the next hop.

A key in a custom header such as `X-Api-Key` therefore reaches any public host a redirect names. When the transport allows more than one port, a policy that keeps each hop on the same host still follows a hop to another port. That port can be another service, and it receives the credential headers you set, such as `Authorization`, `Cookie` and `X-Api-Key`. For a request that carries a credential, pass a `next` that follows only the first request's scheme, host and port, or refuse every redirect. [httpclient](https://github.com/cplieger/go/tree/main/httpclient#credentials-in-logs-and-redirects) provides one as `httpclient.RedirectPolicy(httpclient.WithSameOrigin(true))`.

Schemes are a `URLPolicy` setting and never a transport option. Use one `URLPolicy` for the first request and for its redirects, and the transport for the addresses and ports.

## Logging

The validation functions do not log. `ValidateURL`, `URLPolicy.Validate` and `IsPublicHost` return their verdict and nothing else. The returned `*Error` carries `Kind` and `Msg`, with the refused host, the refused value and the cause behind `Host()`, `Value()` and `Unwrap()`. So you already hold everything a log line could say, and you decide whether to record it, at your level, through your logger.

The transport logs, because you cannot see its refusals otherwise. The dial path, the `ControlContext` hook and the redirect policies run inside `net/http`, where a refusal can be retried or wrapped before it reaches you. Each refusal emits one `Warn` line, `ssrf.dial.blocked`, `ssrf.control.blocked`, `ssrf.request.blocked` (under `WithURLPolicy`) or `ssrf.redirect.blocked`.

A proxy failure emits one `ssrf.proxy.failed` line. It is `Debug` for `lookup_failed`, `dial_failed`, `timeout` and `closed`, which are network faults. It is also `Debug` for `unavailable`, a failure on the proxy's side after which the next address is tried. Every other proxy reason logs at `Warn`.

A dial that fails without a refusal, such as a failed DNS lookup or every address being unreachable, is not a block. It logs a `Debug` line, `ssrf.dial.failed`, and its error carries no `SSRF` prefix, since you receive it unchanged. When a name resolves to more than eight addresses, a `Warn` line, `ssrf.dial.capped`, records the cut.

A direct dial logs a `Debug` line, `ssrf.dial.aborted`, when its context is already done as it moves on to the next address. A context that ends during the lookup logs `ssrf.dial.failed` with the reason `dns_failed` instead. One that ends during the last or only connect logs it with `all_addresses_failed`. Through a proxy, a context that ends during the proxy's lookup or a failed tunnel attempt logs `ssrf.dial.aborted`.

That context is the dial's own. Under `net/http` it has no deadline, and a request's timeout or cancellation does not end it, because the dial goes on for a later request. Only `CloseIdleConnections` ends it, once no request waits on that dial.

Every line but `ssrf.dial.capped` has a bounded snake_case `reason` attribute such as `non_public_ip`, `bad_port` or `too_many_redirects`, which you can count on a dashboard.

Every line is logged with the context of the dial or the redirected request. A handler can read a value such as a trace ID from it. The transport's lines go to the logger you pass with `WithLogger`, so a program running one transport per peer can name the peer on every line. Without it they go to `log/slog`'s default logger at the time each line is written.

A `URLPolicy`'s redirect lines go to the logger you give it with `URLPolicy.WithLogger`, and otherwise to the default logger. `SafeRedirectPolicy` always uses the default. Both `WithLogger` forms ignore a nil logger and keep the one set before.

The lines carry no text the caller or the peer supplied. Each line but `ssrf.dial.capped` holds its `reason`, and some lines add a count. The count is `hops` when a redirect chain is too long, `resolved` and `dialing` on `ssrf.dial.capped`, and `ips_tried` when every address failed. No host, URL, address, port, network, proxy URL, proxy credential or cause text appears.

A refused redirect's line leaves out its URL and its host, because the peer chose that target. A token in the path or query would survive `URL.Redacted`, which masks only a password.

The refused host and value travel on the returned `*ssrf.Error`, behind `Host()` and `Value()`, for a caller that decides to look. Both arrive sanitized to one line and capped, as [Error kinds](errors.md) describes. Without the sanitizing, C1 control characters and Unicode bidirectional controls would reach whatever displays the value, such as a message to the caller.

To record a refusal yourself, take its classification from the error. `Kind` is the package's own value and carries nothing a caller wrote, so it is safe in any sink:

```go
if err := ssrf.ValidateURL(raw); err != nil {
    var serr *ssrf.Error
    if errors.As(err, &serr) {
        slog.Warn("refused an outbound URL", "kind", serr.Kind)
    }
}
```

`serr.Host()` hands back the host your caller asked for, sanitized and bounded. Put it in a message that caller reads, and keep it out of log records.
