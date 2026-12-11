# Upgrading

This page lists, newest first, what each release of httpclient asks you to change. A release not listed here needs no change on your side.

## Upgrading to v2.0.0-dev.6

These changes ship in `httpclient/v2.0.0-dev.6`.

1. A failed tunnel through a `WithProxy` proxy is now a `*ProxyConnectError`, whose text is a fixed reason and whose `ProxyConnectReason()` names it: `proxy_auth_required`, `proxy_refused`, `proxy_unavailable`, `proxy_dial_failed`, `proxy_lookup_failed` or `proxy_tls_failed`. The README's [Outbound proxy](../README.md#outbound-proxy) section says when each applies. Code that matched the proxy's status line in a refused `CONNECT`'s error, `LogSafeError`'s old `proxyconnect: the proxy refused the tunnel`, or a `*net.OpError` with `Op` `"proxyconnect"` should call `httpclient.ProxyConnectErrorOf(err)` and switch on the reason. `errors.As` still reaches the `*net.OpError`, and any `*net.DNSError` under it.
2. A `CONNECT` answer is typed on every transport httpclient builds, a `client.Do` on `New`'s client included, since each sets `OnProxyConnectResponse`. A failure to reach the proxy is typed by `Do`, `GetBytes`, the retry round tripper and `LogSafeError`; `New`'s own `client.Do` still returns net/http's `*net.OpError`, which `ProxyConnectErrorOf` reads.
3. Verdicts moved with the type. `IsTransient` now accepts a 5xx `CONNECT` answer and refuses every other one, even under `MarkTransient`. A 2xx answer other than 200, which net/http refuses as a tunnel, reads `proxy_refused`. A TLS alert from an `https://` proxy now reads `CauseTLS` rather than `CauseUnknown`. `CauseOf` answers as before for the other dial failures, such as `CauseDNS` when the proxy's name did not resolve.
4. `ProxyFunc` checks a proxy URL with the rules of ssrf's `CheckProxyURL`, `socks5h://` and a zoned IPv6 address such as `[fe80::1%25eth0]` aside, both still accepted, and refuses at start what it accepted before:
    - as `bad_host`, the new `ProxyBadHost`: a label that is empty, over 63 bytes, starts or ends with a hyphen, or holds a byte other than a letter, digit, hyphen or underscore, so a non-ASCII or percent-encoded name and `*` are refused; a name over 253 bytes; and a name whose last label is a number, such as `127.1`, `2130706433`, `010.0.0.1`, `0x7f.1` or `proxy.123`. Write an internationalized name in its `xn--` form and an IPv4 address in dotted decimal.
    - as `bad_userinfo`, the new `ProxyBadUserinfo`: an `http` or `https` user name holding a colon (`%3A`), and a `socks5` or `socks5h` user name that is empty or over 255 bytes or a password over 255 bytes, which net/http used to refuse on every request instead.
    - It now accepts an empty fragment, `http://proxy:3128#`, which it refused as `has_fragment`.

    A `switch` over `ProxyReason` should add the two new reasons.

## Upgrading to v2.0.0-dev.5

These changes ship in `httpclient/v2.0.0-dev.5`.

1. `ProxyBadScheme` is now `ProxyUnsupportedScheme`, and its `ProxyReason()` text is `unsupported_scheme` rather than `bad_scheme`. Rename the constant in your code and the text in a log query or a test.
2. `ProxyFunc` accepts `socks5://` and `socks5h://` proxies as well as `http://` and `https://`, where it refused them before. An SSRF-guarded client must never hand net/http a SOCKS proxy through `ProxyFunc`, because the proxy resolves the target's name and dials an address the guard never checked: pass the proxy function to ssrf's `WithProxy` instead, as the README's [Outbound proxy](../README.md#outbound-proxy) section says.

## Upgrading to v2.0.0-dev.3

These changes ship in `httpclient/v2.0.0-dev.3`.

1. A client that relied on `HTTP_PROXY` or `HTTPS_PROXY` now dials direct: `New`, `CloneDefaultTransport`, `CATransport`, and `NewRetry` or `NewRetryRoundTripper` given a `nil` base no longer read the environment. Read the three values once in your app, build the proxy function with `httpclient.ProxyFunc(httpProxy, httpsProxy, noProxy)`, and pass it with `httpclient.WithProxy(proxy)` to the first three, or to a `CloneDefaultTransport` you pass as the retry base. `ProxyFunc` refuses a bare `host:port`, so write `http://host:port`.
2. `New` sets its own `Transport`, a clone of `http.DefaultTransport` taken when httpclient was initialized, instead of leaving it nil, and a retry round tripper with a `nil` base sends through one shared clone of the same snapshot instead of `http.DefaultTransport`. A later change to `http.DefaultTransport` no longer reaches either. Both panic if another package had replaced `http.DefaultTransport` with a type other than `*http.Transport` before httpclient was initialized: `New` and `NewRetryRoundTripper` when called, a zero `RetryRoundTripper` on its first request.
3. httpclient now requires `golang.org/x/net`.

## Upgrading to v2.0.0-dev.1

These changes ship first in `httpclient/v2.0.0-dev.1`, the first dev tag of the new major above the highest stable tag, `httpclient/v1.2.0`. The major is what removing an exported field costs: a number a peer or a caller chose renders itself in a `%#v`, a JSON log record or a value copy of the error that holds it, so every one of them is behind a method now. Work through the list in order.

1. The module path is now `github.com/cplieger/go/httpclient/v2`. Run `go get github.com/cplieger/go/httpclient/v2@latest`, then change every import from `httpclient` to `httpclient/v2`, the `certtest` package included. The module stays in the same directory of the repository, so no other path changes.
2. `StatusError.RetryAfter` is now the method `RetryAfter()`, with the same raw, uncapped value. Read `se.RetryAfter()`, and build an error of your own with `NewStatusError(code, retryAfter)` rather than a struct literal. `Code` stays an exported field.
3. `StatusError.Error()` renders `HTTP <code>` and nothing else: the host it used to name is the origin of the URL you passed, and `RequestOrigin()` answers it, empty for a `CheckStatus` answer. Match a status class with `errors.Is` against `ErrUnauthorized`, `ErrForbidden`, `ErrRateLimited` or `ErrServerError`, classify a transport failure with `CauseOf`, and name the call with `WithLabel` in its log lines. Update a test or log query that matched `HTTP <code> from <scheme>://<host>`.
4. `ResponseTooLargeError.Limit` is now the method `Limit()`, and the message is the fixed `response body exceeds its limit`. Build one with `NewResponseTooLargeError(limit)`.
5. `RedirectRefusedError.Origin` now holds an authority the peer itself named, and is empty when net/http resolved it from the request this package was given: `Location: /next` leaves it empty, `Location: https://other.example/next` fills it. `ResolvedOrigin()` answers the resolved origin either way. A policy you call with a request you built yourself carries no provenance, so it counts as inherited. A consumer that branches on `Origin` keeps working for a peer-named redirect and must read `ResolvedOrigin()` for the rest; one that logs `Origin` is logging text an upstream chose, as before.
6. An `ErrMaxElapsed` stop renders `max elapsed time exceeded` alone, with no `(<ceiling>)`: the ceiling is your own `MaxElapsedTime`. It still matches `ErrMaxElapsed` and, after a failed attempt, that attempt's error.
7. `RetryRoundTripper.RoundTrip`'s step errors render `httpclient: rewind request body`, `httpclient: prepare retry` or the new `httpclient: check retry` alone, never the cause's text. Each unwraps to the cause, so `errors.Is(err, original)` and `errors.As(err, &urlErr)` to `*url.Error` still match. A `CheckRetry` of yours that returned an error now comes back under that step rather than as itself.
8. A failed response-body read comes back as its class, such as `transport failure` or `file operation failed`, not as `read response: <cause>`. `errors.Is` and `errors.As` still reach the reader's own error.
9. Every error that enters from outside the package is classified where it enters, not only where it is logged: a `RoundTripper`, `GetBody`, `PrepareRetry`, `CheckRetry` or body reader of yours gets its text replaced in the error the door returns, not just in the line it writes. Read your own error with `errors.As`.
10. `LogSafeError` renders every error whose own text carries an operand as a fixed class, and any other text a round trip built as `transport failure`, whatever type the error has. The classes are listed in [the security model](security-model.md). Three rules changed with this release:
    - A mark (`Permanent`, `MarkTransient`, `AttemptTimeout`) is descended rather than trusted. `Permanent(errors.New("..."))` from a transport used to come back rendering its own text; the mark now sits over the class. `IsPermanent` and `IsTransient` answer as before, and `errors.Is` reaches the marked error, but the mark value you passed is not the one you get back.
    - An allowlisted rendering such as `EOF` is kept only from a value that can render nothing else. A foreign type whose `Error` says `EOF` while its `Format`, `GoString`, `LogValue` or marshal method, or an exported field under `%#v`, says more keeps the words in an error of this package's own.
    - A classified descendant is found through both unwrap signatures at every depth, so a `fmt.Errorf("read: %w", errors.Join(io.EOF, peerError))` renders the class rather than the join's text.
11. `WithLabel` returns an `Option` rather than a `DoOption`, so a function value typed `func(string) httpclient.DoOption` no longer compiles. Declare it as `func(string) httpclient.Option`.
12. `Do`'s log messages are fixed text: `httpclient: request failed, retrying`, `httpclient: request succeeded after retry`, `httpclient: retries exhausted` and `httpclient: rate limit retries exhausted`. `WithLabel`'s label goes to an `operation` attribute instead of the message, and an unlabelled call logs no `operation` attribute. Update a log query that matched the old messages.
13. `GetBytes`'s log lines (`http request failed, will retry`, `http retries exhausted` and `slow upstream response`) carry the request's scheme and host alone in their `url` attribute: the path, the query keys and the `REDACTED` markers are gone. Pass `WithLabel`, which `GetBytes` now accepts, to name the call in an `operation` attribute, and update a log query that matched on the path.
14. A log line's `url` attribute and `RedirectRefusedError.Origin` drop a default port: `https://host.example:443` reads `https://host.example`, and a non-default port is still shown. One serializer renders both.
15. `Cause.UnmarshalText` refuses unknown text with the new `ErrUnknownCause` and no longer quotes the text it refused, which is stored or transmitted state this package did not write. Match it with `errors.Is(err, httpclient.ErrUnknownCause)`.
16. The `ExampleWithObserver` shape changed: an observer reports whether the call failed and reads `CauseOf` for its class, instead of printing `Outcome.Err`.
17. A DNS failure's text no longer names the host it failed to resolve. It reads `transport failure`, the class for any other text a round trip built. `CauseOf` answers `CauseDNS` and `errors.As` to `*net.DNSError` reaches `Name`. Update a log query or a test that matched `lookup <host>: no such host`.
