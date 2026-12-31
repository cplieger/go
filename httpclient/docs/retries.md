# Retries

This page is for a developer choosing between the three ways httpclient retries a call and tuning one of them. It covers the options, which failures each one retries, how waits are computed, what happens when attempts run out, what gets logged, and how to observe each attempt.

## Three ways to retry

Each has a different owner for the request, the body and the response. All three run one retry loop, with the same attempt budget and backoff, and differ in how they judge an attempt and where an explicit wait comes from (see [Waits and Retry-After](#waits-and-retry-after)).

| Call | You give it | It returns | Use it when |
| --- | --- | --- | --- |
| `Do[T]` | a function returning `(T, error)` | the typed result | you build the request and decode the response yourself |
| `GetBytes` | a client and a URL | the body bytes, capped | you want a GET whose body comes back as `[]byte` |
| `NewRetryRoundTripper` | a base transport and a `TransportConfig` | an `http.RoundTripper` | code you do not control already takes an `*http.Client` |

`NewRetry(base, policy, cfg)` builds an `*http.Client` from a `RetryRoundTripper` and the redirect policy you pass. The policy is required and a nil one panics, because a nil `CheckRedirect` means net/http follows redirects to any host. The client sets no `Client.Timeout`, for the reason in [Timeouts and deadlines](timeouts.md).

`New(timeout)` is a plain client with that timeout, `DefaultRedirectPolicy` installed and a transport of its own that dials direct unless you pass `WithProxy`. It does not retry by itself, so it is the client to hand to `GetBytes`.

`ContextWithDefaultTimeout(ctx, def)` bounds `ctx` by `def` only when the caller set no deadline. A caller's deadline is never shortened or extended, a `def` of zero or less means no default, and the returned cancel function is never nil.

## Options for `Do` and `GetBytes`

`Do` and `GetBytes` take functional options. They are typed, so passing a `Do` option to `GetBytes`, or the reverse, does not compile.

| Option | Accepted by | Default | Effect |
| --- | --- | --- | --- |
| `WithMaxAttempts(n)` | both | 3 | Total attempts, the first included. A value below 1 means exactly one attempt |
| `WithBaseDelay(d)` | both | 1s | First backoff delay. A value of zero or less takes the default |
| `WithLogger(l)` | both | `slog.Default()` | Logger for the retry lines. A nil logger takes the default |
| `WithExhaustedLevel(level)` | both | see [Logging](#logging) | Level of the final line, `httpclient.request.exhausted` |
| `WithObserver(o)` | both | none | Reports each attempt and the call's outcome, see [Observing calls](#observing-calls) |
| `WithLabel(s)` | both | none | Operation name written to each log line as its `operation` attribute |
| `WithAttemptTimeout(d)` | `Do` | none | Bounds each attempt and makes its expiry retryable |
| `WithRateLimitRetry(maxWait)` | `Do` | off | Retries a 429 `*StatusError` as well as transient errors |
| `WithRateLimitOnly(maxWait)` | `Do` | off | Retries a 429 `*StatusError` and nothing else |
| `WithHeaders(fn)` | `GetBytes` | none | Called to set headers on each request |
| `WithMaxBodyBytes(n)` | `GetBytes` | 10 MB | Body cap. A value of zero or less takes the default |

`WithRateLimitRetry` and `WithRateLimitOnly` set one mode, so when you pass both the later one wins, with its `maxWait`.

## Options for the transport

`TransportConfig{}` is ready to use. It gives three attempts, a one-second base delay and the default retry policy.

| Field | Effect |
| --- | --- |
| `MaxAttempts` | Total attempts. Zero means 3, and a negative value means exactly one attempt |
| `BaseDelay` | First backoff delay. Zero or less means 1s |
| `CheckRetry` | Replaces the retry policy, `func(ctx, resp, err) (bool, error)`. A returned error stops the loop |
| `Observer` | Reports each attempt and the call's outcome, see [Observing calls](#observing-calls) |
| `OnRetry` | Called before each retry, with a 1-based attempt number, the request and the failed attempt's response or error |
| `PrepareRetry` | Changes the cloned request before each retry, for example to set a fresh token |
| `MaxElapsedTime` | Ceiling on total time across retries, honored `Retry-After` waits included. Checked between attempts; a stop returns `ErrMaxElapsed`. Zero means none |
| `RetryNonIdempotent` | Also retries every other request, POST, PUT, PATCH and DELETE among them, with or without an `Idempotency-Key` |

The transport never changes your request. It clones it for each attempt. By default it retries GET, HEAD, OPTIONS and TRACE, the safe methods of RFC 9110 section 9.2.1.

It also retries a request of any method that carries a non-empty `Idempotency-Key` header, as the [Idempotency-Key draft](https://datatracker.ietf.org/doc/draft-ietf-httpapi-idempotency-key-header/) describes. Your server must store the key with the write and answer a repeat from that record, so a retried POST changes state once. Every attempt sends the same key, because each attempt clones your request. An empty header value counts as no key.

net/http copies the key onto a 307 or 308 hop, so the redirect target is retried under it too. `DefaultRedirectPolicy` follows a hop to another port on the same host, which can be another service. Unless every redirect target dedups the key, give a keyed client `RefuseAllRedirects`, or `RedirectPolicy(WithSameOrigin(true))` to stay on the original origin.

A server that follows the draft answers 409 while the first attempt is still running. The default policy returns that 409 as final, because many servers send 409 for a real conflict. To wait it out, set `CheckRetry` to also retry a 409 whose `resp.Request` carries the key.

Whatever the method, a request with a body is retried only when it has a `GetBody` function to replay the body.

Each `RoundTrip` keeps its own backoff, so one `RetryRoundTripper` is safe to share between goroutines.

## What each one retries

One status rule, `IsRetryableStatus`, decides for all three: 408, 429 and every status from 500 to 599 are worth another attempt, except the six whose answer repeats. Every other status is a settled answer.

- 501 and 505 say the server does not support the method or the HTTP version (RFC 9110 sections 15.6.2 and 15.6.6).
- 506 and 508 report a server configuration error and a loop (RFC 2295, RFC 5842).
- 510 and 511 wait on the client to add an extension or sign in to the network (RFC 2774, RFC 6585).

A 5xx code no RFC registers is retried like a 500, as RFC 9110 section 15 asks. A status of 600 or more is not a valid status, so it is not retried, though `ErrServerError` still matches it as a server error.

| Failure | `Do` over `CheckStatus` | `GetBytes` | Transport |
| --- | --- | --- | --- |
| Transient network error | yes | yes | yes |
| 408 | yes | yes | yes |
| 429 | only with a rate-limit option | yes | yes |
| 500 to 599, except 501, 505, 506, 508, 510, 511 | yes | yes | yes |
| 501, 505, 506, 508, 510, 511, and 600 or more | no | no | no |
| Other 4xx | no | no | no |

`Do` sees only the error your function returns, and `IsTransient` decides whether it is worth another attempt. When your function returns the error from `CheckStatus`, its `*StatusError` reports itself transient exactly when `IsRetryableStatus` accepts its code, except a 429, which only a rate-limit option retries. A transient error is a network timeout, a connection reset, refused or broken pipe, a host or network with no route to it, a server that closed the connection before it answered, an unexpected end of body or a DNS failure.

A proxy's `CONNECT` answer with a 5xx that `IsRetryableStatus` accepts, a SOCKS5 proxy's reply 01, 03, 04, 05 or 06 for a failure on its side, and an error whose `IsTransient()` method says so are transient too.

`IsTransient` never accepts an error marked by `Permanent`, a `*StatusError` whose code `IsRetryableStatus` rejects or a 429, or an expired or canceled caller context unless an `AttemptTimeout` mark is on the error too. Nor does it accept any other proxy `CONNECT` answer, or a SOCKS5 proxy's refused login or refused target.

Each of these is read over the whole error, so one in any branch of a join refuses the retry, whichever branch comes first, and an error httpclient cannot read whole, more than 128 slots in its tree or one that holds a cycle, is not retried either. A `Transient` verdict stands over the error it wraps, and a false verdict in a join wins over anything beside it: a true verdict, an `AttemptTimeout` mark or a proxy failing on its side.

Under a rate-limit option an error holding a 429 is eligible for another attempt whatever verdict it carries, as [Rate limits](#rate-limits) describes, unless it holds a `Permanent` mark, a status `IsRetryableStatus` rejects or a proxy's refusal, or is too large to read whole; the attempt limit and your context still end the loop.

The transport's default policy retries an error `IsTransient` accepts and a status `IsRetryableStatus` accepts. `GetBytes` judges each attempt the same way, its body included. An answer cut off halfway is fetched again from the start, and a body over `WithMaxBodyBytes` is not. The transport hands you the body unread, so your code handles a cut in it. Set `TransportConfig.CheckRetry` to retry a different set; an error the transport cannot read whole is still never retried.

`Do` never sees the request, so whether repeating it is safe is your decision. Around a POST or another non-idempotent request, `Do` repeats what `IsTransient` accepts, and a server that failed after reading the request may already have applied it (RFC 9110 section 9.2.2). Return `Permanent(err)` for a failure you must not repeat, or send the request through the transport, which checks the method and the `Idempotency-Key` header.

## Did a failed write ever leave?

A write that failed may have run: the server can have read it and then lost the connection. `Unsent(err)` answers true when the error proves that no server can have run it, so that you can send the write again without running it twice:

```go
if err != nil && !httpclient.Unsent(err) {
	return fmt.Errorf("the change may have been made: %w", err)
}
```

It is true where no connection came about, such as a name that does not resolve, a refused connection or a certificate you do not trust, and where a connection broke before the first header was written. False means only that the write may have left.

- The retrying transport gives each of its errors that answer. Over several tries it is true only when none of them left.
- For a client without retries, wrap its transport in `WitnessSend`. Set no `Timeout` on the `http.Client` above it and bound the context of the request, because the error of that `Timeout` carries no proof. If a round tripper of yours sends a request more than once, put a second `WitnessSend` around yours too, since the error speaks for the last try alone otherwise.
- Only net/http's own `*http.Transport` can be watched, also under `StallTimeout`. If a round tripper of yours stands between it and the retries, put `WitnessSend` right around the transport. Yours must then send everything through it, and with the context of the request it was given, because a request that goes another way is not seen. If yours sends more than once, the answer is true only when none of them left.
- After a redirect the answer is false, since a server has answered the first request. An `http.Client` returns the error of your own `CheckRedirect` or `GetBody` as it is. When yours can return the error of another call, that error speaks for the other call, so give the hook to `RedirectPolicy` with `WithNext`, which takes the proof away.
- When your context ended while the request had a connection, the answer is false too. HTTP/2 may still be sending the request at that moment. `http.Client.Timeout` ends a context as well, and its own error proves nothing.
- `Do` and `GetBytes` return the error of the last try, so there the answer speaks for that try alone. Ask about the error of one call, not about two errors joined into one.

When a context was ended with a cause (`context.WithCancelCause`, an `errgroup`), the call's error is `context.Canceled`, or `context.DeadlineExceeded` after `context.WithTimeoutCause`, and not that cause, since the cause is often the error of the call beside it. Read it with `context.Cause(ctx)`.

## Waits and Retry-After

The wait before the next attempt is a random time between half and all of the current delay, which starts at `BaseDelay` and doubles after each retry. This is equal jitter, the only strategy httpclient provides.

`GetBytes` and the transport replace that wait with the response's `Retry-After` header when it has one, capped at 60 seconds. The transport honors it on any response it retries.

In `Do`, a transient error that implements `RetryAfterHint` with a positive duration replaces the wait instead, the longest one when the error holds several; a 429 under a rate-limit option waits as [Rate limits](#rate-limits) describes. httpclient does not cap that value, so the type that returns it must. The doubling delay keeps advancing underneath either override.

`ParseRetryAfter` reads a header value in seconds or as an HTTP date and caps it at `RetryAfterCap`, 60 seconds. `ParseRetryAfterResponse` reads it from a response and does not cap it. A missing, malformed or past value is zero.

## Rate limits

`Do` does not retry a 429 `*StatusError` by default, so a generic operation never re-fires a rate-limited call on its own.

- `WithRateLimitRetry(maxWait)` adds rate limits to the retryable set. Before a rate-limit retry, `Do` waits the error's `Retry-After` when it has one, the longest of its 429s', but never longer than `maxWait`. Without a hint it waits `maxWait`.
- `WithRateLimitOnly(maxWait)` retries rate limits with the same waits and returns every other error at once, transient ones included. Its final log line is `httpclient.request.exhausted`, with the limit's `status`. The error of the last attempt is returned even when the context was already canceled.

A `maxWait` of zero or less becomes 60 seconds, so the wait between attempts is never zero.

## Marking errors

- `Permanent(err)` makes `IsTransient` reject `err`, so `Do` and the default transport policy never retry it. It also stops a 429 under either rate-limit option. It is the same idea as cenkalti/backoff. `IsPermanent` tests for it, and `errors.Is` and `errors.As` reach the error it wraps.
- `MarkTransient(err)` tells `Do` to retry an error the shared rules would not, such as a server fault inside a 200 envelope. It overrides a non-transient verdict already on the error. It cannot override `Permanent`, a `*StatusError` whose code `IsRetryableStatus` rejects or a 429, a proxy's refusal, or a caller context error. For a rate limit, name a wait budget with `WithRateLimitRetry` instead.
- `AttemptTimeout(err)` marks a timeout as the end of one attempt, so it is retried. `IsAttemptTimeout` tests for it. [Timeouts and deadlines](timeouts.md) explains when to use it.
- Your own error type can implement `Transient`, an `error` with `IsTransient() bool`, or `RetryAfterHint`, an `error` with `RetryAfterHint() time.Duration`. Both embed `error`, so `errors.AsType[httpclient.Transient](err)` compiles.

## When attempts run out

`Do` returns the last error, or `ctx.Err()` when the context ended after a failed attempt.

The tries are also used up when your context's deadline comes before the next one could start. A service that is off is then told as `refused` right away, and not as a deadline after some seconds of waiting. A `Retry-After` has the same effect when the wait it asks for, after the cap, is longer than what is left. A `MaxElapsedTime` that ends the call at the same point is still told as `ErrMaxElapsed`.

`GetBytes` returns a nil body and an error reading `retries exhausted after <elapsed>: <last error>`, which `errors.Is` and `errors.As` can unwrap within its own 32-error view: the exhaustion error takes one of those slots, so they reach what fits of the last attempt's error after it. A body over the cap is a `*ResponseTooLargeError`, which reads `response body exceeds its limit` and answers the cap from `Limit()`, and returns no body. When the last attempt carried a `Retry-After`, the error also implements `RetryAfterHint` with that capped wait. It adds no `Transient` verdict of its own, so `IsTransient` reads the wrapped failure: an exhausted 408 or retryable 5xx is transient to an enclosing `Do`, and a 401, 403 or 429 is not.

The transport returns the last response with a nil error, even when that response is a retryable 503. A caller that checks only `err != nil` treats an exhausted 503 as success, so check `resp.StatusCode` and close the body.

A `MaxElapsedTime` stop reads `max elapsed time exceeded` and nothing else, so it renders neither the request URL nor the ceiling you set. It matches `ErrMaxElapsed`, and when an attempt failed before the stop it wraps that attempt's error as `LogSafeError` reduces it, so `errors.Is` and `errors.As` reach `ErrMaxElapsed` and the causes the stop's own 32-error view admits, of which the stop and `ErrMaxElapsed` take two slots, while no `*url.Error` or path is left in its text or its reduced chain (a value of yours that `errors.As` hands out is yours, as the security model says). A body rewind, `PrepareRetry` or `CheckRetry` failure reads `httpclient: rewind request body`, `httpclient: prepare retry` or `httpclient: check retry` and wraps the error your function returned the same way.

## Running GetBytes inside your own retry loop

A 3-attempt `GetBytes` inside a 3-attempt `Do` makes up to 9 requests. Run it with `WithMaxAttempts(1)` and return its error unchanged:

```go
body, err := httpclient.Do(ctx, func(ctx context.Context) ([]byte, error) {
    return httpclient.GetBytes(ctx, client, url, httpclient.WithMaxAttempts(1))
}, httpclient.WithRateLimitRetry(30*time.Second))
```

`Do` retries a 408, a retryable 5xx or a transient network error by itself, because `IsTransient` reads the `*StatusError` or the network error inside the exhaustion error. A 429 is retried only because of `WithRateLimitRetry`, which waits the response's `Retry-After` but never longer than `maxWait`. Without that option a 429 ends the loop, like a 401, a 403 or any settled status. For the other retried failures, when the last attempt carried a `Retry-After`, the exhaustion error keeps it as a hint, so `Do` waits what the server asked for, capped at 60 seconds, instead of its own backoff. With no hint, `Do` keeps its backoff.

## Logging

`Do` and `GetBytes` log through `log/slog`, to `WithLogger` or `slog.Default()`. Each message is a name that never changes with the case. Both write a `WithLabel` value to each line about a call or an attempt as its `operation` attribute and never into the message, so the label is not a place for a secret. The drain line carries no attributes, a label included.

A line about a failed attempt names it by two attributes: `cause`, the `CauseOf` name of the attempt's error, and `status`, the code of a `*StatusError` in that error, 0 when there is none. For `Do` both come from your function's error. For `GetBytes` an observer's `Attempt` reads its `Status` from the response itself, so a response that arrived with an error other than a `*StatusError`, such as a redirect your hook refused, keeps its 3xx there and reads 0 in a line. `GetBytes` writes these lines when it schedules a retry and when the last attempt of a call that ran out of attempts fails, so a refusal that is not retryable ends the call with no line. No line renders the error's text or a wait, because your `Do` function's error and the far end's answer can carry text httpclient cannot vouch for, and a `Retry-After` is a number the far end chose. Log your own error where your code has the context to word it.

| Line | Level | When |
| --- | --- | --- |
| `httpclient.request.retrying` | Debug | An attempt failed, and the next one follows |
| `httpclient.request.recovered` | Debug | `Do` succeeded after a retry |
| `httpclient.request.exhausted` | Warn, Debug under `WithMaxAttempts(1)` | The attempts ran out |
| `httpclient.response.slow` | Warn | A `GetBytes` attempt succeeded after more than 10 seconds |
| `httpclient.body.drain_failed` | Debug | The rest of an answer could not be read, so its connection is not used again |

With a single attempt nothing was retried, so the loop around the call owns the warning. `WithExhaustedLevel(level)` sets the level of the final line for any attempt count, and it is the only way to raise it above Warn. Use it to demote the line when your own failure log carries more context, without losing the Debug lines a discard logger would also drop.

The slow-response timer runs per attempt, so backoff sleeps never count as upstream latency. The transport logs nothing, so observe it through `Observer` or `OnRetry`; `OnRetry` hands you the request, so redacting its URL is up to you. A `GetBytes` line's `url` attribute is the request's scheme and host alone, as [Redirects, TLS and redaction](security-model.md) describes.

## Observing calls

An `Observer` receives one `Attempt` per try and then one `Outcome` per call, from all three doors: `WithObserver(o)` for `Do` and `GetBytes`, `TransportConfig.Observer` for the transport, where a request it sends only once is observed too. Use it to count calls, time them and record why they failed, per upstream.

| `Attempt` field | Meaning |
| --- | --- |
| `Number` | 1 for the first try |
| `Start`, `Duration` | When the try began, and the time from then to its answer or error. `Do` starts at your function's call. `GetBytes` and the transport start at the send, so `GetBytes`'s `WithHeaders` and the transport's body rewind and `PrepareRetry` do not count, and a try that failed before its send starts when it began. `GetBytes` includes the body read; the transport stops at the response headers |
| `Err` | The try's error as `LogSafeError` renders it, nil when the try succeeded: your function's error for `Do` (with the `AttemptTimeout` mark when `WithAttemptTimeout`'s bound expired), the request or read error for `GetBytes`, whose `*StatusError` reads `HTTP <code>` with the request's origin behind `RequestOrigin()`, the base round trip's error for the transport. For the transport, a response of any status is a success |
| `Status` | The HTTP status, 0 when no response arrived. A redirect the client refused still arrived, so it keeps its 3xx. `Do` reads it from your function's error before the redaction: of its `*StatusError`s, the one that decides the retry (a status the client would not retry alone, then a 429, then the rest; the lowest code among equals, the longer `Retry-After` for one code) |
| `RetryAfter` | The response's `Retry-After`, capped at 60 seconds, 0 when none. `Do` reads it from your function's error before the redaction: the longest `RetryAfterHint` when it is positive, else the `Retry-After` of the `*StatusError` `Status` names |
| `Wait` | The sleep the door starts before the next try (the backoff, a `Retry-After` or a rate-limit wait), 0 when no wait is scheduled after this try. A context that has ended when the sleep is over stops the call, so that try keeps its `Wait` with no try after it |
| `Cause` | `CauseOf(Err)` |

`Outcome` holds the error the door returned, as `LogSafeError` renders it (nil for a transport call that returned a response of any status), the time from the call's start to its return with every try and wait included, and the number of attempts. A context that has ended when a wait is over, a zero wait included, stops the call: that attempt keeps its `Wait`, no attempt follows, and the outcome carries the context's error. When a `CheckRetry` error or the end of the context stops the call, the attempt keeps its own result and the outcome carries the stop.

Neither record holds a URL or a host. Every error passes through `LogSafeError` on its way in, so neither a `*url.Error`'s URL nor any text an error's own type wrote reaches the observer. `Do` still returns your function's own error unchanged, and `GetBytes` and the retry round tripper return the reduced one. A dial failure, a DNS failure and a TLS fault read as a fixed class, such as `connection refused` or `transport failure`, never an address or a host. Give each upstream its own observer, and read what you need from `Err` programmatically. `CauseOf` answers the class, `IsTransient` and `IsPermanent` the verdict, and a `*StatusError`'s `Code` the status. `RequestOrigin()` answers the origin of the URL `GetBytes` was given. The redaction keeps this package's marks (`Permanent`, `MarkTransient`, `AttemptTimeout`), the transport's retry steps, every branch of a join, and a wrapper of your own by its type and by its `IsTransient` and `RetryAfterHint` answers, so a `Do` function that wraps a transport error in its own `Transient` type is observed with its verdict.

The observer runs on the calling goroutine, outside any lock, so concurrent calls on one door, or on one shared `RetryRoundTripper`, call it concurrently. Its functions must return quickly and must not call back into the door. A nil function is skipped, so a caller that only counts calls sets `Outcome` alone, and an `Observer` with neither function is the same as none: the door records nothing.

## Backoff building blocks

A loop of your own keeps a `Backoff`, a wait that doubles from `Floor` to `Cap` while something keeps failing:

```go
backoff := httpclient.Backoff{Floor: time.Second, Cap: 5 * time.Minute}
for {
	wait := interval
	if err := poll(ctx); err != nil {
		wait = backoff.Next()
	} else {
		backoff.Reset()
	}
	if err := httpclient.SleepCtx(ctx, wait); err != nil {
		return err
	}
}
```

`Next` returns a random wait between half and all of the step, so that clients which failed together do not come back together. The zero value of `Backoff` goes from a second to a minute. In a test, set `Spread` to a function that returns the step, and each wait is exact.

The parts it is made of:

- `JitteredBackoff(d)` returns a random duration in `[d/2, d]`.
- `SafeDouble(d)` doubles `d` and stops at the largest duration instead of overflowing.
- `SleepCtx(ctx, d)` sleeps for `d`, or less when the context ends first, and returns `ctx.Err()`, so a context that has ended by then is always reported. A `d` of zero or less is not slept, and an ended context is still reported.
