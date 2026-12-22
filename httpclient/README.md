# httpclient

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/httpclient/v2.svg)](https://pkg.go.dev/github.com/cplieger/go/httpclient/v2) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=httpclient%2Fgo.mod)](https://github.com/cplieger/go/blob/main/httpclient/go.mod)

httpclient makes your Go HTTP calls survive flaky servers, with retries, backoff and Retry-After built in. It supports Linux only.

It replaces the retry loop, status check and redirect policy you would otherwise write around `net/http`, and it hands back a plain `*http.Client`. At run time it uses the standard library, `golang.org/x/net` and, through it, `golang.org/x/text`, and this repository's [filesafe](https://github.com/cplieger/go/tree/main/filesafe). It is licensed under Apache-2.0.

## Why use it

httpclient is built for Go code that must keep working when a remote API fails for a moment.

- `Do` retries a typed operation, `GetBytes` fetches a capped body, and a retrying `http.RoundTripper` fits an existing `*http.Client`.
- Each decides which network errors and status codes to retry. `GetBytes` and the transport honor `Retry-After` up to 60 seconds.
- `GetBytes` logs carry only the URL's scheme and host, never its username, password, path or query, and its errors carry none of it.
- The default redirect policy keeps custom auth headers on the host you called. No shipped policy follows an `https` to `http` hop, and none sends a followed hop the `Referer` header that would carry the previous URL.
- `GetBytes` fails on a body over its 10 MB default cap instead of cutting it.

To serve repeated GETs from memory when the server answers `304 Not Modified`, add the [httpcache](https://github.com/cplieger/go/tree/main/httpcache) module's transport to the same client.

Consider [cenkalti/backoff](https://github.com/cenkalti/backoff) if you want to choose your own backoff policy, through its `WithBackOff` option. Consider [failsafe-go](https://github.com/failsafe-go/failsafe-go) if you need a circuit breaker, a rate limiter or a bulkhead, policies it wraps around any function.

## Install

```sh
go get github.com/cplieger/go/httpclient/v2@latest
```

## Usage

```go
// A client with a timeout that follows same-host redirects only.
client := httpclient.New(30 * time.Second)

// Three attempts with backoff, a body capped at 10 MB, the URL redacted in logs.
body, err := httpclient.GetBytes(ctx, client, "https://api.example.com/items")
```

For code that already works with `*http.Client`, put the retry in the transport:

```go
client := httpclient.NewRetry(nil, httpclient.DefaultRedirectPolicy, httpclient.TransportConfig{MaxAttempts: 4})
resp, err := client.Do(req)
```

`NewRetry` panics on a nil redirect policy, because a nil `CheckRedirect` means net/http follows redirects to any host. Pass `DefaultRedirectPolicy`, `RefuseAllRedirects` or a `RedirectPolicy` allowlist.

Retry any operation and keep its typed result:

```go
items, err := httpclient.Do(ctx, func(ctx context.Context) ([]Item, error) {
    return fetchItems(ctx)
}, httpclient.WithMaxAttempts(4), httpclient.WithLabel("fetch items"))
```

Turn a response status into an error. Only a 2xx returns nil:

```go
if err := httpclient.CheckStatus(resp); err != nil {
    if errors.Is(err, httpclient.ErrUnauthorized) {
        // 401: the credential is wrong or expired.
    }
    // Every non-2xx is a *StatusError with the code in Code.
}
```

`GetBytes` returns an error holding the same `*StatusError`, whose text names the scheme and host of the URL you passed. Find it with `errors.As` or match it with `errors.Is`: after retries run out it sits inside the exhaustion error.

`ExampleGetBytes` and `ExampleDo` on pkg.go.dev are runnable, and `go test` keeps them true.

## API

- Retry: `Do[T]`, `GetBytes`, `NewRetryRoundTripper` (the `RetryRoundTripper`), `NewRetry` and `New`, with their options (`Option`, `DoOption`, `GetOption`), `TransportConfig` with its `CheckRetry`, `OnRetry` and `PrepareRetry` hooks, `ErrMaxElapsed` and `ContextWithDefaultTimeout`.
- Observing calls: `Observer` with its `Attempt` and `Outcome` records, set through `WithObserver` or `TransportConfig.Observer`.
- Backoff and Retry-After: `JitteredBackoff`, `SafeDouble`, `SleepCtx`, `ParseRetryAfter` with its 60-second `RetryAfterCap`, and `ParseRetryAfterResponse`, which keeps the raw value.
- Classification: `IsTransient`, `Permanent` and `IsPermanent`, `MarkTransient`, `AttemptTimeout` and `IsAttemptTimeout`, `IsRetryableStatus`, `CauseOf` with its `Cause` names, the `Transient` and `RetryAfterHint` interfaces.
- Status and errors: `CheckStatus`, the `StatusError` type with its `ErrUnauthorized`, `ErrForbidden`, `ErrRateLimited` and `ErrServerError` sentinels, and the `ResponseTooLargeError` type.
- Redirects: `DefaultRedirectPolicy`, `RefuseAllRedirects` and `RedirectPolicy` with its `RedirectOption` options, `WithSchemes` and `WithNext` among them, the `CheckRedirect` shape they share, and the `RedirectRefusedError` every hard refusal returns, whose `RedirectReason` names the rule.
- Transports: `Transport` builds a transport with net/http's `DefaultTransport` settings for you to tune, and never reads `http.DefaultTransport`.
- TLS: `CATransport` pins a private CA and returns `ErrNoCertsInPEM` for PEM data holding no certificate. `CertPool` builds the same roots for the `RootCAs` of a `tls.Config` of your own. `ReadCAFile` reads the CA file a setting names, with errors that never show its path. The `certtest` package makes CA certificates for tests.
- Proxy and dialer: `WithProxy` and `WithDialContext`, the `TransportOption`s that `New`, `Transport` and `CATransport` take, and `ProxyFunc`, which builds its function and refuses a bad value with a `ProxyError` whose `ProxyInput` and `ProxyReason` name the setting and the rule. A failed tunnel returns a `ProxyConnectError`, whose `ProxyConnectReason` names how, and `ProxyConnectErrorOf` reads it from net/http's own error.
- Redaction: `LogSafeError`, `RedactSecret`, `RedactSecretString`, `RedactTransportError`.
- Bodies: `ReadLimitedBody`, `Drain`, `DrainClose`.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/httpclient/v2).

Coming from `v1`? [Upgrading](docs/migrating.md) lists every edit, the import path first.

## Retries and timeouts

`Do`, `GetBytes` and the retrying transport each count total attempts, three by default. Between attempts they wait a random time between half and all of a delay that starts at one second and doubles. In `GetBytes` and the transport, a `Retry-After` header replaces that wait, capped at 60 seconds.

All three entry points retry transient network errors and apply one status rule, `IsRetryableStatus`: 408, 429 and 500 to 599, except the 501, 505, 506, 508, 510 and 511 answers that repeat. `Do` treats a 429 `*StatusError`, from `CheckStatus` or `GetBytes`, as final unless you pass `WithRateLimitRetry`. The transport retries GET, HEAD, OPTIONS and TRACE, and a request of any method that carries a non-empty `Idempotency-Key` header. `RetryNonIdempotent` extends that to every request. Whatever the method, it retries a request with a body only when it has a `GetBody` function to replay the body. `Do` never sees the request, so around a non-idempotent one, return `Permanent(err)` for a failure you must not repeat.

When the transport runs out of attempts, it hands back the last response as a normal response, with a nil error, even when that response is a 503. So check `resp.StatusCode` and close the body.

A context deadline is the total budget and is never retried. A per-attempt timeout is retried, whether it is `WithAttemptTimeout` under `Do` or `ResponseHeaderTimeout` on the transport. Do not set `Client.Timeout` on a retrying client, because it caps the whole retry sequence.

[Retries](docs/retries.md) and [Timeouts and deadlines](docs/timeouts.md) have the full contract.

## Credentials in logs and redirects

Go forwards custom headers such as `X-Api-Key` across a redirect. `DefaultRedirectPolicy` follows same-host hops only, and every shipped policy refuses an `https` to `http` downgrade. Same host is not same origin: another port on that host can be another service. For a client whose key must reach only the service you configured, use `RedirectPolicy(WithSameOrigin(true))`, which follows only the original scheme, host and port. Host names match without regard to ASCII case; an IP address matches by value, and its IPv6 zone must match exactly. A `RedirectPolicy` allowlist follows the other hosts you name, never with a downgrade. `RefuseAllRedirects` follows none and hands the 3xx back to you, which `CheckStatus` reports as an error.

net/http also gives each hop a `Referer` header holding the previous URL, path and query included, so a token in that path or query would reach the next server. Every shipped policy deletes `Referer` from each hop it follows, same origin included, a header you set yourself as well. `WithSchemes("https")` limits the schemes a hop may use, and a hop to another scheme is refused with the `RedirectScheme` reason. `WithNext(hook)` runs your own `CheckRedirect` inside the policy and then judges the hop again, so a hook that rewrites the URL cannot send the request where the policy refuses. Only `WithMaxHops` changes the hop cap, 5 by default.

In its log lines and error messages, `GetBytes` renders a URL as its scheme and host alone, and `WithLabel` names the call. It reduces transport errors to their cause, so their text carries no raw URL. `RedactSecretString` takes the secret as the `Secret` type, so swapping the two arguments does not compile.

[Redirects, TLS and redaction](docs/security-model.md) covers each policy option, the pinned-CA transport and the order to redact in.

## Outbound proxy

`New`, `Transport` and `CATransport` build transports that dial every host direct, and so does a `NewRetry` or `NewRetryRoundTripper` given a `nil` base. httpclient never reads `HTTP_PROXY`, `HTTPS_PROXY` or `NO_PROXY`. Your app reads them once at start and passes the result:

```go
proxy, err := httpclient.ProxyFunc(cfg.HTTPProxy, cfg.HTTPSProxy, cfg.NoProxy)
if err != nil {
    return err // names the setting and the rule, never the value
}
client := httpclient.New(30*time.Second, httpclient.WithProxy(proxy))
```

A refusal is a `*ProxyError`. Its `ProxyReason()` method returns the rule alone, a fixed text such as `has_path`, for a config layer that names the setting itself. envx's `Proxy` reads the three variables and calls `ProxyFunc` in one line.

`ProxyFunc` matches hosts as net/http does for the same three variables: an `https` request takes the HTTPS proxy, an `http` request takes the HTTP proxy, a host `NO_PROXY` names dials direct, and `localhost` and loopback addresses are never proxied. Each proxy must be a full `http://`, `https://`, `socks5://` or `socks5h://` URL with a host, an optional port, no path other than `/`, no query and no fragment, an empty `#` aside: the four schemes net/http's transport dials. A bare `host:port` is refused rather than read as `http`, and any other scheme is refused as `unsupported_scheme`. The host is an IP address, a zoned IPv6 link-local one such as `[fe80::1%25eth0]` included, or an ASCII DNS name, an internationalized one in its `xn--` form. Its labels are 1 to 63 letters, digits, hyphens or underscores and neither start nor end with a hyphen, the name is at most 253 bytes, and its last label is not a number, which would make `127.1` or `proxy.123` an IPv4 address to a browser. Any other host is refused as `bad_host`.

Credentials in the URL are sent to the proxy, as `Proxy-Authorization` or as a SOCKS5 username and password, and no error renders them. `ProxyFunc` refuses as `bad_userinfo` a login the proxy's protocol cannot carry: an `http` or `https` user name holding a colon, written `%3A` ([RFC 7617 section 2](https://www.rfc-editor.org/rfc/rfc7617#section-2)), and a `socks5` or `socks5h` user name that is empty or over 255 bytes or a password over 255 bytes ([RFC 1929](https://www.rfc-editor.org/rfc/rfc1929)). These are the URL rules of ssrf's `CheckProxyURL`, except that `ProxyFunc` accepts `socks5h://` and a zoned IPv6 address, which `CheckProxyURL` refuses as part of its address checks. An empty value is unset, and three empty values give a function that never proxies.

net/http sends a SOCKS proxy the target's host name under either SOCKS scheme, so the proxy resolves it. A client with no SSRF guard checks no address, so it loses nothing to that. An SSRF-guarded client must not hand net/http a SOCKS proxy of either scheme, because the proxy would dial an address the guard never checked. Pass the proxy function to ssrf's `WithProxy` instead, which dials a `socks5://` proxy itself, sending the address it checked, and refuses `socks5h://`. Refusing it is ssrf's job, not `ProxyFunc`'s, which accepts the same four schemes for every client.

A failed tunnel is a `*ProxyConnectError`. Its text is a fixed reason, never the proxy's address, login or answer. Its `ProxyConnectReason()` method returns the reason as a `ProxyConnectReason` constant, whose `String()` is the label in the error's text:

| Reason | What failed | `IsTransient` |
| --- | --- | --- |
| `ProxyAuthRequired`, `proxy_auth_required` | the proxy answered `CONNECT` with 407, or a SOCKS5 proxy refused the login or accepted none of the client's methods | false |
| `ProxyRefused`, `proxy_refused` | the proxy answered `CONNECT` with a status other than 200, 407 or a 5xx that `IsRetryableStatus` accepts (so 501, 505, 506, 508, 510 and 511 are refused), or a SOCKS5 proxy refused the target with reply 02, 07 or 08 or failed in a way httpclient does not recognise | false |
| `ProxyUnavailable`, `proxy_unavailable` | the proxy answered `CONNECT` with a 5xx that `IsRetryableStatus` accepts, or a SOCKS5 proxy failed on its side with reply 01, 03, 04, 05 or 06 | true |
| `ProxyDialFailed`, `proxy_dial_failed` | the connection to the proxy failed, or the proxy closed it, reset it or did not answer before the tunnel was up | by its cause, as for a direct dial: true for a close (`CauseReset`) and a timeout (`CauseTimeout`) |
| `ProxyLookupFailed`, `proxy_lookup_failed` | the proxy's name did not resolve | true, as for any DNS failure |
| `ProxyTLSFailed`, `proxy_tls_failed` | an `https://` proxy refused the TLS handshake, such as an untrusted certificate or an alert | false, as for any TLS failure |

A handshake that stalls past the transport's `TLSHandshakeTimeout` is `proxy_dial_failed` with `CauseTimeout`. net/http opens a tunnel on a 200 alone, so a 204 or another 2xx is `proxy_refused`. `CauseOf` answers the cause of the last three, such as `CauseDNS` for `proxy_lookup_failed`. On the error you get back `errors.As` reaches net/http's `*net.OpError` and any `*net.DNSError` under it; on an error `LogSafeError` reduced, and so on what `GetBytes`, the retry round tripper and an observer give you, it reaches copies of them without their addresses and names. The `Timeout()` method reports a timeout anywhere in the error it holds, false for a `CONNECT` answer, so a `*url.Error` holding a timed-out proxy dial still reports `Timeout()`, and `Do` still retries it.

Only an `https://` target opens a `CONNECT` tunnel through an `http://` or `https://` proxy. net/http forwards a request for an `http://` target to an `http://` or `https://` proxy as it is, so the proxy's 407 or 503 for it arrives as an ordinary `*http.Response`. On a transport httpclient builds, an `http://` or `https://` proxy that closes or resets the connection after the `CONNECT` and before its answer is `proxy_dial_failed` with `CauseReset`. One that sends no answer within 59 seconds is `proxy_dial_failed` with `CauseTimeout`, a second before net/http's own one-minute bound, which returns a bare `context.DeadlineExceeded`. A failure after a 200 answer is the target's. On every transport, an `https://` proxy that closes the connection during its TLS handshake is `proxy_dial_failed` with `CauseReset`. Two `CONNECT` failures stay net/http's untyped error:

- an `https://` proxy that ends its TLS session with a close_notify before its answer returns `io.ErrUnexpectedEOF`, which `CauseOf` reads as `CauseReset`
- a malformed status line returns net/http's parse error, which `LogSafeError` renders as `transport failure`, and a malformed header line reads `malformed response header`

A caller's own deadline or cancellation during the `CONNECT` is the caller's: net/http returns the context's error, which `IsTransient` refuses as for any expired caller budget. That holds for a request deadline shorter than the 59-second bound, too: the request ends on a bare `context.DeadlineExceeded` that names no proxy. A `Client.Timeout` shorter than the bound ends on net/http's timeout error, which `errors.Is` reads as `context.DeadlineExceeded` but which is not that sentinel, so `IsTransient` accepts it as one attempt's bound. Neither is a `*ProxyConnectError`: net/http dials apart from the request's context, so the transport cannot see either bound, and httpclient does not type it. The transport sets the connection's deadline to the 59-second bound when it sends the `CONNECT` and clears it at the answer, so a deadline a dialer set once on the connection is replaced. To have a stall typed sooner, pass with `WithDialContext` a dialer whose connection caps every deadline set on it.

The typing works through the `DialContext`, `GetProxyConnectHeader` and `OnProxyConnectResponse` hooks the builders set. To dial with your own dialer, pass it with `WithDialContext`, which the builders wrap, or set a `DialContext` that wraps and calls the one the builder returned: both keep the typing. Replacing `DialContext` or `GetProxyConnectHeader` on a built transport returns a proxy's close or stall before its `CONNECT` answer untyped, with no 59-second bound. Replacing `OnProxyConnectResponse` turns off only the typing of a `CONNECT` answer. A `Clone` of a built transport sends the original's `ProxyConnectHeader`.

A SOCKS5 proxy's failure after the connection reaches net/http as a `*net.OpError` with `Op` `"socks connect"`, and its reason comes from net/http's text for the failure. The reply codes are RFC 1928's: 01 general failure, 02 not allowed by ruleset, 03 network unreachable, 04 host unreachable, 05 connection refused, 06 TTL expired, 07 command not supported and 08 address type not supported. A proxy that closes or resets the connection mid-handshake reads `proxy_dial_failed` with `CauseReset`, and a handshake that times out reads `proxy_dial_failed` with `CauseTimeout`. A text httpclient does not recognise, such as a reply code above 08 or a malformed answer, reads `proxy_refused`, so a wording a later Go release changes is never retried.

Every transport httpclient builds returns this error for a `CONNECT` answer, even to a `client.Do` on `New`'s client. A failure to reach the proxy, a proxy that closes or stalls before its `CONNECT` answer, or a SOCKS5 proxy's failure after the connection becomes one in `GetBytes`, the retry round tripper, `LogSafeError` and `Do`. `Do` types an attempt error that is the failure itself or a `*url.Error` directly over it. `New` returns a plain net/http `*http.Client`, so its own `Do` returns that failure as net/http's `*net.OpError` with `Op` `"proxyconnect"` or `"socks connect"`. `ProxyConnectErrorOf(err)` reads the reason from either form. A transport you build yourself, with no `OnProxyConnectResponse`, returns a `CONNECT` answer as net/http's untyped error, which carries the proxy's reason phrase. `LogSafeError`, `GetBytes` and the retry round tripper render it as `transport failure`, and `Do` returns it unchanged, as it returns every attempt error but a proxyconnect or socks connect `*net.OpError`. Build a retry round tripper's base with `Transport` or `CATransport`.

`New` builds its transport with net/http's `DefaultTransport` settings: pooling, 30-second dial and keep-alive timeouts, HTTP/2, and the idle and TLS handshake timeouts. It never reads `http.DefaultTransport`, so a package that replaces, wraps or changes the global, before httpclient is initialized or after, does not change its clients. A retry round tripper with a `nil` base sends through one shared transport built the same way, with no proxy. To proxy its requests, pass it a base built with `WithProxy`.

## Unsupported by design

httpclient has no circuit breaker, retry budget, alternative jitter strategies, exhaustion error handler, response body on error, idempotency-key injection or configurable Retry-After cap. [Unsupported by design](docs/non-goals.md) gives the reason for each and what to use instead.

## Documentation

- [Retries](docs/retries.md) covers the three ways to retry, their options, backoff, rate limits, exhaustion and logging.
- [Timeouts and deadlines](docs/timeouts.md) says which timeouts are retried and where to put each bound.
- [Status codes, errors and bodies](docs/responses.md) lists the status mapping, error types and body caps.
- [Redirects, TLS and redaction](docs/security-model.md) covers redirect policies, the pinned-CA transport and keeping secrets out of logs.
- [Unsupported by design](docs/non-goals.md) lists the features left out on purpose, with the reasons.
- [Upgrading](docs/migrating.md) lists what each release asks you to change.

## Contributing

Issues and pull requests are welcome. See [CONTRIBUTING.md](CONTRIBUTING.md).

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
