# Upgrading

This page lists, newest first, each change of httpclient that asks you to edit your code, and the edits. To find the steps between your pin and the new one, run `git diff httpclient/<your version>..httpclient/<new version> -- httpclient/docs/migrating.md` in a clone of cplieger/go, such as `git diff httpclient/v2.0.0-dev.12..httpclient/v2.0.0-dev.14 -- httpclient/docs/migrating.md`, and do the edits it adds oldest first. A release whose diff adds no step needs no change on your side.

## A deadline that comes before the next attempt gives the last failure

`Do`, `GetBytes` and the retrying client no longer sleep towards a deadline they cannot beat. They return the last failure at once, where they waited and returned `context.DeadlineExceeded`. The retrying client hands you the last response, such as the 503, with its body.

1. If a branch or a test of yours expects `context.DeadlineExceeded` after a failed attempt, let it expect that failure. A deadline that ends an attempt while it runs is told as before, and so is a context that somebody cancels.
2. If a loop of your own calls again as long as `IsTransient(err)` is true, give it a wait of its own: the `RetryAfterHint` of the error where the server asked for one, else `httpclient.Backoff`. The call used to spend the rest of your time by waiting, and now it hands that time back to you. End the loop when its next wait is longer than what is left.
3. With the retrying client, check `resp.StatusCode` before you read the body. In this case you now get the last response and no error, such as a 503 with its error page, where the deadline was an error. If a loop of yours calls again on such a status, give it a wait as in step 2, above all with an `http.Client.Timeout`, since each call then has a new deadline.
4. If you run such a call inside `Do` with `WithAttemptTimeout`, a 429 that asks for a longer wait now ends `Do`. The attempt's timeout used to hide it, and `Do` tried again. Add `WithRateLimitRetry` when you want that.
5. The line of `Do` and `GetBytes` about used up attempts is now written in this case too, and `attempts` is the number that was made.

## The message of a log line is a name

Each message was a sentence, or began with one. It is a name now, and what the sentence said beyond the name stands in the field `detail`. If a test, an alert or a log query of yours looks for an old message, look for the name. A test that wants an old message to be absent passes without proving anything, so change it too.

| Old message | Name |
| --- | --- |
| `failed to drain response body` | `httpclient.body.drain_failed` |
| `httpclient: rate limit retries exhausted` | `httpclient.request.exhausted` |
| `httpclient: retries exhausted` | `httpclient.request.exhausted` |
| `http retries exhausted` | `httpclient.request.exhausted` |
| `httpclient: request succeeded after retry` | `httpclient.request.recovered` |
| `httpclient: request failed, retrying` | `httpclient.request.retrying` |
| `http request failed, will retry` | `httpclient.request.retrying` |
| `slow upstream response` | `httpclient.response.slow` |

Where the attempts of a rate limit ran out, `status` is 429: the line has the same name as every other.

## httpclient takes no secret out of a text any more

`Secret`, `RedactSecret`, `RedactSecretString` and `RedactTransportError` are gone. [textsafe](https://github.com/cplieger/go/tree/main/core/textsafe) version 2 (`github.com/cplieger/go/textsafe/v2`) cleans a text, caps it and takes your secrets out of it in one step. It finds a secret as it stands and as JSON or a URL writes it, as `RedactSecretString` did.

1. Replace `RedactSecret(err, key)` and `RedactTransportError(err, "", key)` with `LogSafeError(err)`, which they returned.
2. Replace `RedactTransportError(err, prefix, key)` with `fmt.Errorf("%s: %w", prefix, httpclient.LogSafeError(err))`, where `err` is not nil: the old function gave back nil for nil, `fmt.Errorf` does not. If the prefix can hold the key, give it to `textsafe.SanitizeSingleLine(prefix, key)` first.
3. Replace `RedactSecretString(text, httpclient.Secret(key))` with the function of textsafe that cleans the text for the place it goes to, such as `textsafe.SanitizeSingleLineBounded(text, 300, key)` for a log line. Delete your second pass after the cleaning and your own cap. Where nothing else may change, use `textsafe.CapBytes(text, limit, key)`.
4. The mark is `[redacted]` where it was `REDACTED`. If a test, an alert or a log query looks for the old word, change it.

## A proxy function sees where a request goes and nothing else

A function you pass to `WithProxy` gets a request that holds the method, the context, and the scheme and host. It got the whole request, with the key in its headers, its query or its path.

1. If your function reads a path, a query or a header, put what it needs into the context of the request. `Host` is the one of the address, also where you set another on the request. `ProxyFunc`, `http.ProxyURL` and `http.ProxyFromEnvironment` need no change.
2. Delete code of yours that takes a key out of the address or the headers before your function sees them. The context is handed on as it is, so keep what guards a key in there.

## The error of an ended context carries a proof

`RoundTrip` of `WitnessSend` and of the retries marks the error of a context that ended before the request was sent, so that `Unsent` can tell.

1. If you call `RoundTrip` yourself and compare its error with `==`, use `errors.Is(err, context.Canceled)`. `Do`, `GetBytes` and an `http.Client` return what they did.

## An address that cannot be shown reads [url withheld]

The log lines of `GetBytes` and `StatusError.RequestOrigin` say `[url withheld]` where they said `[unparseable url]`, and also for an address that may hide a password in what reads as its path.

1. If a log query, an alert or a test looks for `[unparseable url]`, look for `[url withheld]`.

## A redirect that stays in place keeps the Host too

`WithSameOrigin(true)`, `WithSameHost(true)` and `DefaultRedirectPolicy` also compare the `Host` a hop would send with the one the original request sent, and a hook cannot change what they compare with.

1. If you set a `Host` on a request that differs from its URL's, a redirect to a full URL at the same address is now refused with `RedirectOtherOrigin`, because net/http drops your `Host` there. A relative `Location` is followed as before. If the server answers with full URLs, call it by its name, or, without `WithSameOrigin(true)`, list its address with `WithAllowedHosts`, which does not judge `Host`.
2. If your hook in `WithNext` sets `req.Host`, set the `Host` the original request sent. Another value is refused on a hop that only `WithSameOrigin(true)` or `WithSameHost(true)` allows. A hop with `req.URL.Opaque` set is always refused.
3. If your hook changes the URL or the `Host` of the original request, `via[0]`, change `req` instead. The hop is refused otherwise.
4. If your hook reads `Referer`, read `via[len(via)-1].URL` instead. It can hold a user name and password, which net/http leaves out of the `Referer` it writes, so do not log it whole. The header is deleted before your hook runs. Code that deleted it first can go.

## WithProxy refuses a proxy scheme net/http would dial without TLS

A function passed to `WithProxy` that returns a URL whose scheme is not lowercase `http`, `https`, `socks5` or `socks5h` now fails the request with a `*proxyrule.Error`. net/http talks to such a proxy unencrypted, one spelled `HTTPS` included, so the proxy's password left in clear. A URL from `ProxyFunc` needs no change. If your function builds the `url.URL` itself, write the scheme in lowercase; a URL parsed from text without a scheme, such as `//proxy.example:3128`, needs `http://` in front.

## Built transports ignore ProxyConnectHeader

While the getter the builder set is installed, a transport `Transport`, `CATransport` or `New` builds, and every `Clone` of it, sends a `CONNECT` with only net/http's own headers: `Host`, net/http's default `User-Agent`, and a Basic `Proxy-Authorization` when the proxy URL chosen for it has userinfo. `ProxyConnectHeader` is ignored with no error, so a header set there no longer reaches any proxy, the one a clone is pointed at included.

1. If you set `ProxyConnectHeader` to log in to a proxy with Basic credentials, remove it and put the login in the URL your proxy function returns for that proxy, such as `http://user:pass@proxy.example:3128`.
2. For any other `CONNECT` header, remove the assignment and install your own `GetProxyConnectHeader` that returns the header only for the proxy it is meant for. It replaces the builder's, so a proxy's close or stall before its `CONNECT` answer is no longer typed and has no 59-second bound. A `Proxy-Authorization` it returns needs a proxy URL without userinfo, since net/http replaces it with Basic credentials from the URL's.
3. A connection whose `SetDeadline` fails when the `CONNECT` is sent, or after a 200 answer, is now closed and fails as a `proxy_dial_failed` with no cause, where it kept no bound or a stale one; a refusal keeps its own reason. If a dialer you pass with `WithDialContext` returns such a connection, make its `SetDeadline` work.

## The proxy URL grammar and the retryable status rule come from proxyrule

`ProxyFunc` checks each setting with `proxyrule.ParseURL`, and `IsRetryableStatus` and a proxy's `CONNECT` answer use `proxyrule.RetryableConnectStatus` for 5xx codes, so httpclient and ssrf apply one grammar and one status rule.

1. `ProxyReason` and its ten constants are removed, and `ProxyError.Reason` is a `proxyrule.Reason`. Import `github.com/cplieger/go/proxyrule` and drop `Proxy` from each constant's name: `httpclient.ProxyNoScheme` becomes `proxyrule.NoScheme`, `httpclient.ProxyBadUserinfo` becomes `proxyrule.BadUserinfo`, and so on for the other eight. Use the names, not numbers: the two types order the reasons differently. The error's text and `ProxyReason()` keep the same words.
2. `ProxyFunc` now refuses an IPv6 address written without brackets, such as `socks5://::1:1080`, as `bad_host`, and an `http` or `https` user name or password that holds a control character, such as `%00`, as `bad_userinfo`. Write `socks5://[::1]:1080`, and remove the control character from the login.
3. Which statuses are retried does not change.

## httpclient builds for Linux only

httpclient supports Linux only: its code and tests for other systems are gone, and CI builds and tests it on Linux only. Build and deploy it for Linux; a program that must build for another system keeps its current pin. A Linux build needs no change.

## Each failed attempt is read once, and every answer comes from that read

The retry verdict, `IsTransient`, `CauseOf`, `LogSafeError`, `ProxyConnectErrorOf`, the observer and the log lines now read one record of each error, so they agree on what they saw.

Verdicts and marks:

1. An observer never changes how many attempts `Do` runs: the decision reads the same record with and without one.
2. An error httpclient cannot read whole, more than 128 slots or one that holds a cycle, is never retried: not by default, not under a rate-limit option, and not by the retry round tripper when a `TransportConfig.CheckRetry` of yours asks to retry it. A cycle used to read as nothing and could be retried.
3. A value met again in the same tree (the same pointer) spends a slot at each place it appears, and so does every value under it, so a tree that reuses a subtree reaches the 128-slot bound sooner. Values are merged by pointer identity only, never by `==`. Each `As` answer spends the slots its value's reading needs at each place its owner appears.
4. An error whose `As` hands out a `*net.OpError` holding `context.DeadlineExceeded`, beside a timeout that only matches the deadline, is retried as a timeout; it used to read as your own context's expiry.
5. `WithAttemptTimeout` marks an expired attempt only when your function's error is `context.DeadlineExceeded` itself, answers `Is(context.DeadlineExceeded)` by its own `Is` method, or is one `*url.Error` over such a value. A deadline found only deeper, under a `fmt.Errorf` `%w` wrapper or a `Transient` wrapper of yours, or in one branch of a join, no longer marks the error: return the deadline itself, give your error type an `Is` method, or mark a bound you own with `AttemptTimeout`. In a join, a branch whose `IsTransient()` reports false now wins in either order over an `AttemptTimeout` mark or a proxy failing on its side (`ProxyUnavailable`), as it does over a true verdict; a mark still stands over the error it wraps, that error's verdict included. The rate-limit options keep their order.
6. `GetBytes` no longer marks the error a redirect hook returned with `AttemptTimeout`.
7. `CauseOf` on an error too large to read whole can name a different cause.

Status, waits and your methods:

1. An error not read whole gives no status and no wait: `Attempt.Status`, `Attempt.RetryAfter` and the logged `status` are zero where they come from the error, and its reduction answers no `Transient` or `RetryAfterHint` for the whole. A response's own status code and `Retry-After` still count.
2. A response's `Retry-After` is read once, when the response arrives and before any hook runs, against one clock reading: `StatusError.RetryAfter()` has it raw, and the observer, the wait and `GetBytes`'s exhaustion hint have it capped at `RetryAfterCap`. A hook that edits the header no longer changes the wait.
3. Each method of your error types (`Timeout`, `IsTransient`, `RetryAfterHint`, `Is`, `As`, `Unwrap`) runs once per question per pointer in one read, and once per place for a value with no pointer identity. A method that panics answers nothing for its question, and no `As` answer stands in for it: an interface your type implements is never asked for through its `As`. A `*url.Error`'s or a `*net.OpError`'s `Timeout` is read from its cause's recorded answer.
4. `ProxyConnectErrorOf` asks your errors the classifiers' questions under their budget, so the methods it calls change.

Text and inspection of a reduced error:

1. `LogSafeError`'s text still stops at 32 errors, a stripped `*url.Error` counted, and now also counts a nil branch of a join and each place a shared value appears. `LogSafeError` of a reduced error returns the same value, marks, wrappers and a `*ProxyConnectError` included, where some came back as a new value with the same text. `GetBytes`'s error once its retries run out is one of httpclient's own errors, so `LogSafeError` and the observer's `Outcome.Err` keep its `retries exhausted after` text. That error and the transport's `ErrMaxElapsed` stop are reduced once, with their own 32-error view, in which the exhaustion error takes one slot and the stop with `ErrMaxElapsed` two before the last attempt's error. A reduced `*url.Error` still counts as one error when the reduction is read again, so `LogSafeError(&url.Error{Err: context.Canceled})` matches `context.Canceled` with `errors.Is` but is no longer `==` to it: compare with `errors.Is`. A sentinel or an errno given alone still comes back as itself.
2. A reduced error placed inside a new error is read again from its saved record, without calling your methods again, and keeps its own 32-error cutoff: `errors.Is` against that earlier reduced value no longer matches the new reduction.
3. `LogSafeError` of a `*StatusError` or a `*ProxyError` no longer returns that type itself, and neither does `GetBytes` for a status: replace a direct type assertion such as `err.(*httpclient.StatusError)` with `errors.As`. `errors.As` to `*StatusError`, `*RedirectRefusedError` or `*ProxyError` on a reduced error returns a fresh copy on each call, whose fields and methods answer as the original's did: a pointer comparison sees another value, and an edit of the copy or of the original reaches neither the other nor the reduction. `errors.Is` against your original value still matches. `*ResponseTooLargeError` is kept as it is. Reducing a `*StatusError` or a `*url.Error` allocates.
4. `errors.As` to `net.Error` on a reduced error answers the recorded `Timeout()` and `Temporary()` false, for a network error copy too.

Proxy failures:

1. `ProxyConnectErrorOf` reads the error once, under the classifiers' 128 slots, where each of its two searches had 128 of its own. It returns the first non-nil `*ProxyConnectError` the read reaches in `errors.As`'s order, one an `As` method hands out included, else one built from the first tunnel operation whose cause it read whole, else `(nil, false)`. A tunnel whose operation sits in the last slot, its cause past it, no longer answers. On an error not read whole the answer names what was read, and no retry reads it.
2. On a reduced error `ProxyConnectErrorOf` reads the original's record, a tunnel past the 32-error text cutoff included. A tunnel's reason is recorded once, so a reduced SOCKS5 failure read again through a wrapper whose `As` forwards to it keeps its reason: a `proxy_unavailable` one beside a retryable dial failure is retried in either order by `IsTransient`, `Do`, `GetBytes` and the retry round tripper, and with a 429 beside it both rate-limit modes take that 429's wait in either order.
3. The `*ProxyConnectError` that `ProxyConnectErrorOf` builds, and the one `Do` returns for a tunnel at the top of your function's error or under one `*url.Error`, reach a reduced copy of their cause: `errors.As` to `*net.OpError` gives a copy with `Op` and `Net` and no `Source` or `Addr`, a `*net.DNSError` under it is reached within the 32-error cutoff, no method of your error runs again, and `Timeout()` is the recorded answer. Read the operation's fields from that copy, not from the original.

## Every status the client would not retry alone refuses the retry, in any branch

1. `IsTransient`, `Do`, `GetBytes` and the retry round tripper refuse the retry for a `*StatusError` whose code `IsRetryableStatus` rejects, such as a 404, a 410 or a 501, wherever it sits in the error and under `MarkTransient` too, as they did for a 401 or a 403. A join of a 503 and a 404 was retried with the 503 first; it is retried in neither order. If your application retries one of those statuses on purpose, retry it in a bounded loop of your own and return the last attempt's error, as it came, when that loop gives up.
2. A `Transient` verdict stands over the error it wraps, as `MarkTransient` does, and beside another verdict in a join a false one wins in either order: a join of a `MarkTransient` error and an error whose `IsTransient()` reports false is not retried.
3. The wait a retry honors is the longest `RetryAfterHint` in the error, and under a rate-limit option the longest `Retry-After` of its 429s, where it was the first one found.
4. `Do`'s log lines and an `Attempt`'s `Status` name the `*StatusError` that decides the retry, where they named the first one: a status the client would not retry alone before a 429 before the rest, the lowest code among equals, the longer `Retry-After` for one code. `Attempt.RetryAfter` is the longest `RetryAfterHint` when it is positive, else that status's `Retry-After`. An alert or a dashboard keyed on the logged `status` of a join reads that one.
5. `ProxyConnectErrorOf` passes over a nil `*ProxyConnectError` and reads the first `*net.OpError` of a tunnel, where it answered `(nil, true)` for a nil one and read only the first `*net.OpError` of any kind: a join with a direct dial failure ahead of a proxy's failure now reads the proxy's. Each of its two searches reads at most 128 slots of the tree itself, the root and nil ones included, and takes an `As` answer of a slot it reads, so a cycle in an error's `Unwrap` chain no longer hangs it. The bound covers its own reads: an `As` or `Unwrap` method of yours that it calls must return, and the reason of the tunnel it finds is read by a bounded walk of its own. A nil check on its answer after `ok` can go.

## A refusal in any branch refuses the retry

1. `IsTransient`, `Do`, `GetBytes` and the retry round tripper judge the whole error: a `*StatusError` for 401, 403 or 429, or a proxy's refusal (`ProxyAuthRequired`, `ProxyRefused`), in any branch of a join refuses the retry, whichever branch comes first, and a proxy's refusal outranks an `AttemptTimeout` mark as a refusing status does. A join with a 503 or a failed proxy dial ahead of a 401 or a `CONNECT` 407 was retried; it is not. If your code retried such a failure on purpose, retry it in a bounded loop of your own and return the last attempt's error, as it came, when that loop gives up.
2. Under `WithRateLimitRetry` and `WithRateLimitOnly`, a 429 in any branch is retried after its `Retry-After`, unless a 401, a 403 or a proxy's refusal sits in another branch; without either option a 429 in any branch ends the loop.
3. An error too large to read whole, more than 128 errors in its tree, is not retried.
4. `Do` returns a tunnel failure as a `*ProxyConnectError` at the top of your function's error or under one `*url.Error`, and under two leaves net/http's `*net.OpError` as it is: read such a one with `ProxyConnectErrorOf`, not `errors.As`.

## A round trip's own header timeout carries the AttemptTimeout mark

1. While the call's context is live, an error the retry round tripper or `GetBytes` gets from one round trip that net/http's own bound ended (`ResponseHeaderTimeout` over HTTP/1.1 or HTTP/2, or the `Client.Timeout` of the client `GetBytes` was given) carries the `AttemptTimeout` mark: `IsAttemptTimeout` reports true over both protocols, and the error's text starts with `attempt timeout:`. Both were already retried. An alert or a test that matched the text without the prefix matches `IsAttemptTimeout` or `CauseOf` instead. Each keeps its own `errors.Is` answer for `context.DeadlineExceeded`: true over HTTP/1.1, false over HTTP/2.

## A reduced error keeps every kept sentinel and hands out fresh copies

1. `errors.Is` on a reduced error matches each sentinel the reduction keeps (`io.EOF`, `io.ErrUnexpectedEOF`, the context errors and the others docs/security-model.md lists) when a foreign error's own `Is` matched it; before, only the context errors were kept that way. A check you added after the reduction to recover such a match can go.
2. `errors.As` on a reduced error hands out a fresh copy of a `*net.OpError`, `*net.DNSError` or `*os.SyscallError` each time, so an edit of the copy's own fields no longer reaches the reduction or a later `errors.As`. The cause the copy holds is shared: an error of yours under it, such as a `*StatusError`, is still your value. Keep the copy you edit.
3. A join, or another error with an `Unwrap() []error`, left with no branch renders `request failed`, where it rendered `transport failure`. Match `request failed` for it.

## LogSafeError builds its text from types alone

1. An error from outside httpclient no longer renders its own words in `LogSafeError`'s result, in the error `GetBytes` or the retry round tripper returns, or in an observer's record. It renders the class its type names, its reduced causes, or `transport failure`. The classes `bad redirect location`, `unsupported protocol scheme`, `bad outgoing header`, `malformed HTTP response` and `tls: certificate is not parseable` are gone, `bad request url` now names only `net/url`'s escape and host errors (a URL net/http or `net/url` refuses in plain text reads `transport failure`), and so are the words of net/http's own plain-text errors, such as `net/http: request canceled` and the `Client.Timeout` combinations: each reads `transport failure`. An alert, a query or a test that matched one of those texts matches `transport failure`, or reads `CauseOf`.
2. `errors.As` no longer reaches a `*url.Error` or an `*fs.PathError` in the result. It reaches copies of a `*net.OpError`, a `*net.DNSError` and an `*os.SyscallError` in place of the originals: a `*net.OpError` keeps `Op` and `Net` and loses its addresses, and a `*net.DNSError` keeps its flags and loses `Name`, `Server` and `Err`. Code that read the host name from a `*net.DNSError` reads it from the request instead.
3. A foreign error's own `Is` alias or `As` answer is no longer asked on the result. `errors.Is` against an error value of yours still matches it by identity, and against a mark you built (a `MarkTransient(err)` kept as a variable) only through its cause: match the cause.
4. The retry round tripper's `RoundTrip` returns the reduced error, so a `*url.Error` that your base `RoundTripper`, `PrepareRetry` or `GetBody` returned is reduced too. A wrapper of your own keeps its type and its `IsTransient` and `RetryAfterHint` answers in the record and in what `GetBytes` returns.
5. The `net.Error` a reduced error hands out for a foreign `net.Error` reports `Temporary()` false. Read `IsTransient` instead. (Added later: this note was missing from v2.0.0-dev.20's list.)

## A wrapped timeout reads CauseTimeout, and log lines name a failure by its class

1. `CauseOf` reads a timeout anywhere in the error's chain. A timeout that a `RoundTripper` of yours wraps with `%w`, under net/http's `*url.Error`, now reads `CauseTimeout` where it read `CauseUnknown`, so `IsTransient` accepts it and the retry doors retry it. An error marked with `AttemptTimeout` reads `CauseTimeout` where no earlier cause matches it, and its `Timeout()` reports true. Code that passed an error through `LogSafeError` before `CauseOf` or `IsTransient` to reach such a timeout can drop that step.
2. `Do`'s and `GetBytes`'s lines about a failed attempt carry `cause`, the `CauseOf` name, and `status`, the HTTP status or 0, where they carried `error`. `Do`'s retry line no longer carries `delay`. An alert, a query or a test that read `error` or `delay` reads `cause` and `status` instead. The error still reaches your code, and an observer's `Attempt` still carries it with its `Wait`.
3. The bodies `GetBytes` drains report `failed to drain response body` on its `WithLogger`, where they used `slog.Default()`.
4. The `Timeout()` of every wrapper this package builds (`Permanent`, `MarkTransient`, the transport's steps, the `ErrMaxElapsed` stop, a `*ProxyConnectError` and a reduced error), and so of a `*url.Error` over one, reports true for a timeout anywhere under it. `IsTransient` still says false under `Permanent`. Code that called `Timeout()` itself to tell a direct timeout from a wrapped one reads `CauseOf` and `IsPermanent`.
5. The `Retry-After` wait `GetBytes` puts on its exhausted error sits behind a box, so a `%#v` of that error no longer prints it. Read it with `errors.As` to `RetryAfterHint`.

## A CONNECT 5xx that a retry cannot change is refused

1. A proxy's `CONNECT` answer of 501, 505, 506, 508, 510 or 511 is now `proxy_refused`, and `IsTransient` returns false for it, where it was `proxy_unavailable` and `IsTransient` returned true. These are the 5xx codes `IsRetryableStatus` refuses: their answer repeats, so a retry cannot change it. Every other 5xx stays `proxy_unavailable`, and `IsTransient` returns true for it. ssrf's `ProxyRefused` already answers the same six, so the two libraries agree. Code that branches on `ProxyUnavailable` handles these six in its `ProxyRefused` branch.

## Followed redirect hops carry no Referer

1. `DefaultRedirectPolicy` and every `RedirectPolicy` delete the `Referer` header from each hop they follow, same origin included, a `Referer` you set on the request as well. net/http filled it with the previous URL, path and query included. A server that read `Referer` on a redirected request no longer receives it. Code that deleted it in its own `CheckRedirect` around a shipped policy can drop that line.

## Redirect policies limit the schemes with WithSchemes

1. `WithSchemes(schemes...)` is a new `RedirectOption` that refuses a hop to a scheme it does not list, with the new reason `RedirectScheme`. A wrapper that refused every scheme but `https` before calling the policy passes `WithSchemes("https")` and drops its check. A `switch` over `RedirectReason` adds `RedirectScheme`.
2. `WithMaxHops` stays the only hop cap, 5 by default. `WithMaxHops(n)` follows n redirects and refuses the next one. A wrapper that refused a hop at `len(via) >= 10`, net/http's own default, followed 9, so it passes `WithMaxHops(9)` when it moves onto the policy.

## Redirect policies run your hook with WithNext

1. `WithNext(next)` is a new `RedirectOption` that runs your own `CheckRedirect` on each hop the policy allows and then judges the hop again, so a hook that rewrites `req.URL` cannot send the request where the policy refuses. A wrapper that ran the policy, then its hook, then the policy again becomes `RedirectPolicy(opts..., WithNext(next))`. A hop the second check refuses fails with the same `*RedirectRefusedError` as the first.

## Upgrading to v2.0.0-dev.14

These changes ship in `httpclient/v2.0.0-dev.14`.

1. `WithDialContext(dial)` is a new `TransportOption` that sets the transport's dialer. `New`, `Transport` and `CATransport` wrap it, so a proxy's close or stall before its `CONNECT` answer is still `proxy_dial_failed`. Code that assigned `DialContext` on a built transport, which turned that typing off, should pass its dialer with `WithDialContext`, or wrap and call the `DialContext` the builder returned.
2. A request deadline shorter than the 59-second `CONNECT` bound still ends on a bare `context.DeadlineExceeded` that names no proxy and that `IsTransient` refuses. A `Client.Timeout` shorter than the bound ends on net/http's timeout error, which `errors.Is` reads as `context.DeadlineExceeded` but which is not that sentinel, and which `IsTransient` accepts as one attempt's bound. Neither is a `*ProxyConnectError`, as the README's [Outbound proxy](../README.md#outbound-proxy) section says. The transport sets the connection's deadline to the 59-second bound when it sends the `CONNECT` and clears it at the answer, so a deadline a dialer sets once is replaced. A test that wants the typed stall in less time passes with `WithDialContext` a dialer whose connection caps every deadline set on it.

## Upgrading to v2.0.0-dev.12

These changes ship in `httpclient/v2.0.0-dev.12`.

1. `ReadCAFile(setting, path)` reads a CA file for `CATransport`, capped at 1 MiB, with errors that name your setting and never the path. An app or client library that reads its CA file with `filesafe.ReadBounded` or `os.ReadFile` and rewrites the error should call `ReadCAFile` and drop its own wording. [Reading the CA file](security-model.md#reading-the-ca-file) lists the errors.
2. httpclient now requires `github.com/cplieger/go/filesafe`.

## Upgrading to v2.0.0-dev.11

These changes ship in `httpclient/v2.0.0-dev.11`.

1. `CloneDefaultTransport(opts...)` is now `Transport(opts...)`, which returns only the transport: rename the call and delete its error branch. `Transport` is built with net/http's `DefaultTransport` settings, like `New`, and never reads `http.DefaultTransport`, so a change another package makes to that global no longer reaches it.
2. `CATransport` no longer returns an error when another package replaced or wrapped `http.DefaultTransport`. Its only error is `ErrNoCertsInPEM`.
3. A test that replaced or changed `http.DefaultTransport` to reach the transport `CloneDefaultTransport` returned no longer reaches `Transport`'s. Pass the test's own transport where the code under test takes one, pass a proxy with `WithProxy` and, from v2.0.0-dev.14, a dialer with `WithDialContext`, or set the field on the transport `Transport` returns. Setting `DialContext` keeps the `CONNECT` typing only when the new dialer wraps and calls the one `Transport` returned; replacing it turns the typing off.

## Upgrading to v2.0.0-dev.8

These changes ship in `httpclient/v2.0.0-dev.8`.

1. A SOCKS5 proxy's failure after the connection, net/http's `*net.OpError` with `Op` `"socks connect"`, is now a `*ProxyConnectError` that `ProxyConnectErrorOf`, `Do`, `GetBytes`, the retry round tripper and `LogSafeError` type. It was untyped, and `LogSafeError` rendered it as `transport failure`. A refused login or no acceptable method reads `proxy_auth_required`, replies 02, 07 and 08 read `proxy_refused`, and any text httpclient does not recognise reads `proxy_refused`. `errors.As` still reaches the `*net.OpError`. Code that matched `Op` `"socks connect"` or its text should switch on `ProxyConnectReason()`.
2. `IsTransient` now accepts a SOCKS5 reply 01, 03, 04, 05 or 06, which reads `proxy_unavailable`, where it read `CauseUnknown` and refused it. Code that relied on `IsTransient` refusing those replies should check the reason.
3. A proxy that closes the connection or stops answering before the tunnel is up is now `proxy_dial_failed`, where it read as the target's reset or an unknown cause before. This covers an `http://` or `https://` proxy after the `CONNECT` on a transport httpclient builds, and a SOCKS5 proxy mid-handshake. A close reads `CauseReset` and a timeout `CauseTimeout`, both accepted by `IsTransient`. A SOCKS5 proxy that closed the connection cleanly read `CauseUnknown` and was refused, and is now retried. An unanswered `CONNECT` fails after 59 seconds as a `CauseTimeout`, where net/http's minute returned a bare `context.DeadlineExceeded`. An `https://` proxy that closes the connection during its TLS handshake, which read `CauseUnknown` and was refused on every transport, now reads `CauseReset` and is retried. Code that matched `io.EOF` or `io.ErrUnexpectedEOF` on these failures should call `ProxyConnectErrorOf` and switch on the reason.
4. `ProxyConnectReason()` returns `ProxyConnectReason`; compare against the constants (`ProxyAuthRequired`, `ProxyRefused`, `ProxyUnavailable`, `ProxyDialFailed`, `ProxyLookupFailed`, `ProxyTLSFailed`), and call `.String()` where you used the string. The text of `Error()` and of `LogSafeError` is unchanged.
5. The builders now set the transport's `DialContext` wrapper and `GetProxyConnectHeader`, beside `OnProxyConnectResponse`, to see the `CONNECT`. A `DialContext` that wraps and calls the built one keeps that typing, as does a dialer passed with `WithDialContext` from v2.0.0-dev.14. Replacing `DialContext` or `GetProxyConnectHeader` on a built transport turns off the typing of a close or stall before the `CONNECT` answer, and its 59-second bound. Replacing `OnProxyConnectResponse` turns off only the typing of a `CONNECT` answer. A `Clone` of a built transport sends the original's `ProxyConnectHeader`: set the header on the transport the builder returned.
6. `New`, `NewRetryRoundTripper` with a `nil` base and a zero `RetryRoundTripper` no longer panic when another package replaced `http.DefaultTransport` with a type other than `*http.Transport` before httpclient was initialized. Their transport is built with net/http's `DefaultTransport` settings and never carries a change another package made to that global, before httpclient was initialized or after. Code that set a field on `http.DefaultTransport` for `New`'s clients to inherit should set it on the transport `New` returns, `client.Transport.(*http.Transport)`.

## Upgrading to v2.0.0-dev.7

These changes ship in `httpclient/v2.0.0-dev.7`.

1. On Windows, `CauseOf` now reads a refused connection as `CauseRefused`, a reset or aborted one as `CauseReset`, and a timed-out one as `CauseTimeout`, where it read `CauseUnknown`. It now matches the Winsock codes Windows reports: `WSAECONNREFUSED`, `WSAECONNRESET`, `WSAECONNABORTED`, `WSAENETRESET` and `WSAETIMEDOUT`. The `Timeout()` method of an error httpclient returns, `*ProxyConnectError` included, now reports `WSAETIMEDOUT` as a timeout, as it does `ETIMEDOUT` on Linux and macOS. `IsTransient` accepts the three causes, so `Do`, `GetBytes` and the retry round tripper now retry these failures on Windows as they do on Linux and macOS. Code on Windows that counted on such a failure ending at the first attempt should cap the attempts with `WithMaxAttempts` or mark the error with `Permanent`.

## Upgrading to v2.0.0-dev.6

These changes ship in `httpclient/v2.0.0-dev.6`.

1. A failed tunnel through a `WithProxy` proxy is now a `*ProxyConnectError`, whose text is a fixed reason and whose `ProxyConnectReason()` names it: `proxy_auth_required`, `proxy_refused`, `proxy_unavailable`, `proxy_dial_failed`, `proxy_lookup_failed` or `proxy_tls_failed`. The README's [Outbound proxy](../README.md#outbound-proxy) section says when each applies. Code that matched the proxy's status line in a refused `CONNECT`'s error, `LogSafeError`'s old `proxyconnect: the proxy refused the tunnel`, or a `*net.OpError` with `Op` `"proxyconnect"` should call `httpclient.ProxyConnectErrorOf(err)` and switch on the reason. `errors.As` still reaches the `*net.OpError`, and any `*net.DNSError` under it.
2. A `CONNECT` answer is typed on every transport httpclient builds, a `client.Do` on `New`'s client included, since each sets `OnProxyConnectResponse`. A failure to reach the proxy is typed by `Do`, `GetBytes`, the retry round tripper and `LogSafeError`; `New`'s own `client.Do` still returns net/http's `*net.OpError`, which `ProxyConnectErrorOf` reads.
3. Verdicts moved with the type. `IsTransient` now accepts a 5xx `CONNECT` answer and refuses every other one, even under `MarkTransient`. A 2xx answer other than 200, which net/http refuses as a tunnel, reads `proxy_refused`. A TLS alert from an `https://` proxy now reads `CauseTLS` rather than `CauseUnknown`. `CauseOf` answers as before for the other dial failures, such as `CauseDNS` when the proxy's name did not resolve. The new `Timeout()` method on `*ProxyConnectError` answers the proxy dial's own, so a `*url.Error` over it, and a `net.Error` check on that, still report a proxy dial or TLS handshake that timed out.
4. `ProxyFunc` checks a proxy URL with the rules of ssrf's `CheckProxyURL`, `socks5h://` and a zoned IPv6 address such as `[fe80::1%25eth0]` aside, both still accepted, and refuses at start what it accepted before:
    - as `bad_host`, the new `ProxyBadHost`: a label that is empty, over 63 bytes, starts or ends with a hyphen, or holds a byte other than a letter, digit, hyphen or underscore, so a non-ASCII or percent-encoded name and `*` are refused; a name over 253 bytes; and a name whose last label is a number, such as `127.1`, `2130706433`, `010.0.0.1`, `0x7f.1` or `proxy.123`. Write an internationalized name in its `xn--` form and an IPv4 address in dotted decimal.
    - as `bad_userinfo`, the new `ProxyBadUserinfo`: an `http` or `https` user name holding a colon (`%3A`), and a `socks5` or `socks5h` user name that is empty or over 255 bytes or a password over 255 bytes, which net/http refused on every request to a proxy that asked for a login and ignored for one that asked for none, so drop the userinfo from such a URL.
    - It now accepts an empty fragment, `http://proxy:3128#`, which it refused as `has_fragment`.

    A `switch` over `ProxyReason` should add the two new reasons.
5. A `*url.Error` from a `client.Do` on a `NewRetry` client, or on any client whose transport is a `RetryRoundTripper`, now reports `Timeout()` for a timed-out attempt, a TLS handshake that stalled past `TLSHandshakeTimeout` included, so `CauseOf` reads `CauseTimeout` and `IsTransient` accepts it where it read `CauseUnknown` and refused it. `Timeout()` and `CauseOf` read the same after a `MaxElapsedTime` stop, a failed `CheckRetry`, `PrepareRetry` or body rewind, and under `Permanent`, `MarkTransient` or `AttemptTimeout`. `IsTransient` accepts the timeout in each of these except under `Permanent`, which it still refuses. Code that retries on its own `net.Error` `Timeout()` check now retries such an error, one marked `Permanent` included; check `IsTransient` to honour the mark.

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
