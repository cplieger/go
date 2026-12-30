# Status codes, errors and bodies

This page is for a developer handling what comes back from a call. It covers how httpclient turns a status into an error, which error types to match, how to name a failure below HTTP, and how bodies are capped and drained. The [httpcache](https://github.com/cplieger/go/tree/main/httpcache) module covers conditional requests.

## Status checking

`CheckStatus(resp)` returns nil for a 2xx status, 200 to 299, and a `*StatusError` for every other one. `GetBytes` returns the same type for a status it does not retry, and for a retried status it sits inside the exhaustion error.

| Status | `errors.Is` matches | `IsTransient` |
| --- | --- | --- |
| 1xx, 3xx | no sentinel | false, even under `MarkTransient` |
| 401 | `ErrUnauthorized` | false, even under `MarkTransient` |
| 403 | `ErrForbidden` | false, even under `MarkTransient` |
| 408 | no sentinel | true |
| 429 | `ErrRateLimited` | false, even under `MarkTransient`; `Do` retries it only with a rate-limit option |
| other 4xx | no sentinel | false, even under `MarkTransient` |
| 500 to 599 | `ErrServerError` | true when `IsRetryableStatus` accepts the code, else false even under `MarkTransient` |
| 600 or more | `ErrServerError` | false, even under `MarkTransient` |

A 3xx reaches your code only when the client does not follow redirects. That happens under `RefuseAllRedirects`, or any `CheckRedirect` returning `http.ErrUseLastResponse`, and net/http then returns the 3xx response itself with a nil error. A followed redirect never surfaces a 3xx, so a client on `DefaultRedirectPolicy` or an allowlist sees no difference.

Treating that 3xx as an error matters for a client that carries a token and refuses redirects on purpose. Otherwise the unfollowed redirect would pass as a completed request. If one call site must accept a 3xx, check `resp.StatusCode` there.

A 3xx is an ordinary `*StatusError`, so the rest of the package handles it unchanged. `IsTransient` reports false, it matches no sentinel, and `LogSafeError` keeps it as it is, because its text is fixed. `CheckStatus` is the only status classifier in the package.

## Error types

- `*StatusError` for every non-2xx status, with the code in `Code`. It implements `Transient`, true when `IsRetryableStatus(Code)` is and the code is not 429: 408 and 500 to 599, except 501, 505, 506, 508, 510 and 511. [Retries](retries.md) gives the reason for each. `RetryAfter()` answers the response's raw, uncapped `Retry-After`, so bound it before sleeping on it; the rate-limit options of `Do` do.
- A `*StatusError` reads `HTTP <code>` from every door. `RequestOrigin()` answers `<scheme>://<host>` of the URL `GetBytes` was given, with no userinfo, path or query, and is empty for a `CheckStatus` answer.
- `NewStatusError(code, retryAfter)` builds one, for a test fixture or an error of your own.
- `*ResponseTooLargeError` means a body went over its cap. `Limit()` answers the cap it exceeded, and no body is returned with it.
- `*ProxyConnectError` means a tunnel through a `WithProxy` proxy failed. `ProxyConnectReason()` names how as a `ProxyConnectReason` constant, and `ProxyConnectErrorOf(err)` reads it from net/http's own error as well. The README's [Outbound proxy](../README.md#outbound-proxy) section lists the reasons and their `IsTransient` verdicts.
- `Permanent(err)` marks an error that must not be retried, and `IsPermanent` reports the mark. The mark unwraps to `err`, so `errors.Is` and `errors.As` still reach what it wraps.
- `ErrUnauthorized`, `ErrForbidden`, `ErrRateLimited` and `ErrServerError` are the sentinels a `*StatusError` matches with `errors.Is`, for 401, 403, 429 and any status of 500 or more.

## Why a request failed below HTTP

`CauseOf(err)` names what happened to the connection or the body, for a health line or a log field. Its `String()` and its text encoding are the name in this table, so a JSON log field or stored value carries the name, not a number.

| Cause | Name | What it means |
| --- | --- | --- |
| `CauseTooLarge` | `too_large` | A body went over its cap, a `*ResponseTooLargeError` or an `*http.MaxBytesError` |
| `CauseTLS` | `tls` | The handshake failed: an untrusted or invalid certificate, a fatal alert from the peer, or a plain-HTTP answer to an HTTPS request |
| `CauseDNS` | `dns` | The host name did not resolve, a `*net.DNSError` anywhere in the chain |
| `CauseRefused` | `refused` | Nothing accepted the connection |
| `CauseReset` | `reset` | The peer reset the connection, closed it before answering, or the body ended early |
| `CauseTimeout` | `timeout` | A deadline or timeout expired, the caller's or one attempt's |
| `CauseUnknown` | `unknown` | A nil error, a canceled context, a status answer, or anything else |

`CauseOf` tries the causes in the table's order and the first match wins, so a DNS lookup that timed out reads `dns`. A TLS handshake that stalled reads `timeout`, because net/http reports it as a timeout that carries no TLS error. A timeout is any error in the chain that reports one, so a `RoundTripper` of yours that wraps a timeout with `%w` reads `timeout` under net/http's `*url.Error`, whose own `Timeout()` reads only the error it holds. An `AttemptTimeout` mark reads `timeout` where no earlier cause matches, whatever error it wraps. `CauseOf` sees through `Permanent` and `MarkTransient`. `IsTransient` accepts the DNS, refused, reset and timeout causes and never a TLS failure or an oversized body, unless one of its earlier rules decides first: a mark, a status, the caller's own context or a proxy's answer, in the order its doc lists. A proxy's answer to `CONNECT` has no cause: `IsTransient` accepts a 5xx answer a retry can change and refuses every other one.

## One sentence for a person

`Describe(err)` says why a call failed in words a person understands, for a page or a log line:

```go
if err != nil {
	return fmt.Errorf("Sonarr did not answer our question. %s", httpclient.Describe(err))
}
// Sonarr did not answer our question. The server's certificate has expired, or is not valid yet.
```

- The sentence is fixed text. It never holds an address, a name, a key or a word of the other side. So the name of the server and a status code are yours to add.
- It says more than a cause. A name that leads nowhere reads differently from a name server that keeps silent, and an unknown certificate authority differently from an expired certificate. An alert keeps the name TLS gives it, such as "certificate required". An answer that breaks the rules of HTTP reads "The server's answer is not valid HTTP.", and a redirect to an address that nobody can read "The server points to an address that is not valid."
- A failure at the proxy is told as the proxy's, for a transport of httpclient or ssrf. An error of net/http's own transport no longer knows where a silence or a break came from.
- An error of [ssrf](../../ssrf) brings its own sentence, and so can one of yours. Give its type a method `Describe() string`, and `Describe` prefers it to everything below it. Keep names and addresses out of that sentence yourself. A type that keeps the error below it to itself can name the cause as well, with a method `Cause() httpclient.Cause`. Then `CauseOf` and `CauseWord` have the word for the log. It decides nothing about a second try.
- A call that you cancel reads "The call was stopped before it ended." net/http can hand back the reason you gave for the cancelling in its place, so look at `ctx.Err()` first.
- The words can get better in any version. Compare `CauseOf` or a reason, never a sentence.
- A log line keeps the short word for a search or an alert. `CauseWord(err)` is `refused`, `timeout` and so on, and empty when no cause is known. With [slogx](../../core/slogx) an app sets it once, and every line with an `error` gets its `cause`: `slogx.Setup(slogx.Options{Cause: httpclient.CauseWord})`.

`Cause`, `StatusError`, `RedirectReason` and `ProxyConnectReason` have the method too, for code that holds only the reason.

## Body helpers

| Helper | What it does |
| --- | --- |
| `ReadLimitedBody(body, limit)` | Reads up to `limit` bytes and closes the body. Returns `*ResponseTooLargeError` instead of a cut body when there is more |
| `Drain(body)` | Reads and discards up to 64 KB so the connection can be reused |
| `DrainClose(body)` | `Drain`, then `Close` |

`GetBytes` reads with the same cap-plus-one check as `ReadLimitedBody`, 10 MB unless you set another limit.

`Drain` still matters on Go 1.27, where an HTTP/1 response body drains itself on `Close`. The standard library does not do this for HTTP/2, which every transport httpclient builds attempts, and `Drain` also works on a body that is not an `*http.Response` body. Where both run they do not collide: `Drain` reads first, and a body that ends inside its 64 KB leaves nothing for the standard library to read.

The standard library's own drain on an HTTP/1 `Close` has its own budget: up to 256 KiB within 50 ms, only while unread content remains and only when the response's `ContentLength` is at most 256 KiB, an unknown length (-1) included. So a body `ReadLimitedBody` refused as over its limit costs no extra read when the response's `ContentLength` is more than 256 KiB. A chunked body, and one net/http decompressed for you, has an unknown length and passes that check, so after the cap it can cost up to 256 KiB more. `Close` returns before that drain, which runs on net/http's own read loop, so neither case adds latency to your call.

A drain waits for a second at most. A server that sends the first line of an error and then hangs would otherwise hold your call until its whole time is over. After the second the body is closed. On HTTP/1.1 that gives up the connection, unless the rest arrives in the short time net/http still reads. The `Close` of a body of your own has to end a `Read` that waits.

A failed drain only costs connection reuse. `Drain` logs one Debug line, `failed to drain response body`, with no attributes, not even a `WithLabel` `operation`, on `slog.Default()`; the bodies `GetBytes` drains log it on its `WithLogger`. It never logs the read error, because the far end writes that text and it can echo a credential from the request URL. [Redirects, TLS and redaction](security-model.md) explains the case.
