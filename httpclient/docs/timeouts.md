# Timeouts and deadlines

This page is for a developer deciding where to put a timeout on a call that httpclient retries. httpclient retries the failure of one attempt and never the end of the caller's budget. So where a timeout lives decides whether its expiry is retried.

## The rule

`IsTransient` treats a caller's expired or canceled context as final. It treats a connection reset, a DNS error and a `net.Error` timeout as worth another attempt. Which status codes each call retries is in [Retries](retries.md#what-each-one-retries). A caller's deadline means the budget is spent. The expiry of a bound over one attempt means that attempt failed and the next one may work.

## Where each bound goes

| Bound | Where to set it | Retried |
| --- | --- | --- |
| Total budget | a context deadline, such as `context.WithTimeout` | no |
| One attempt under `Do` | `WithAttemptTimeout(d)` | yes |
| One attempt on the client or transport | `http.Client.Timeout` or `Transport.ResponseHeaderTimeout` | yes |
| A pause in the middle of an answer | `StallTimeout(next, d)` around the transport | yes |
| A bound you derive inside your own function | mark its error with `AttemptTimeout(err)` | only once marked |
| The time to connect to the server or its proxy, 30 seconds | nothing to set: every transport httpclient builds has it | yes |
| A `net.Dialer` of your own, in `WithDialContext` | mark its error with `AttemptTimeout(err)` | only once marked |

### Total budget

Set one on every call. A server that swallows connections takes 30 seconds for each try, so three tries last a minute and a half.

A context deadline spans every attempt and every backoff sleep. When it comes before the next attempt could start, the call does not wait for it: the last failure returns at once, with its own cause, as when the attempts are used up. The context is read again after every wait, a zero wait included, so a retry starts only after a check that finds it live.

### One attempt under `Do`

`WithAttemptTimeout(d)` runs each attempt under a context bounded by `d` and retries that bound's expiry, the per-try timeout model gRPC uses. A caller deadline nearer than `d` still wins, because a context keeps the earlier deadline. So `d` caps one attempt and never extends the total. The expiry counts as the attempt's own only while the caller's context is still live, so a caller out of budget stays final, and only when your function's error shows the deadline at its top: it is `context.DeadlineExceeded` itself, answers `Is(context.DeadlineExceeded)` by its own `Is` method, or is one `*url.Error` over such a value, as net/http returns it. A deadline found only deeper, under a `%w` wrapper or a `Transient` wrapper of yours, or in one branch of a join, is not marked: return the deadline itself, give your error type an `Is` method, or mark the bound with `AttemptTimeout`. The attempt context is canceled when your function returns, so read or drain the body inside the function.

### One attempt on the client or transport

net/http reports `Client.Timeout` and `ResponseHeaderTimeout` through its own timeout error. Over HTTP/1.1 that error claims to match `context.DeadlineExceeded` without carrying it, and over HTTP/2 the header timeout matches nothing, so both count as per-attempt and are retried, including by the transport's default policy. While the call's context is live, the retry round tripper and `GetBytes` mark that error of one round trip with `AttemptTimeout`, so `IsAttemptTimeout` reports true over both protocols. Return `Permanent(err)` from a `TransportConfig.CheckRetry` if you want one of them to stop the loop instead.

### A pause in the middle of an answer

A server can answer at once and then stop halfway. A bound on the whole attempt catches that only when it is over, and it also cuts a long answer that is still coming. `StallTimeout(next, d)` looks at the pauses instead: when one read of the body waits longer than `d`, the read fails.

```go
client := &http.Client{Transport: httpclient.StallTimeout(httpclient.Transport(), 30*time.Second)}
```

- An answer may take as long as it needs in all, as long as each read gets something in time.
- net/http asks for gzip and unpacks it by itself, unless you set `Accept-Encoding`. One read can then wait until 32 KB are unpacked. Choose a `d` that covers 32 KB at the slowest speed you accept and leaves room. At 2 KB a second they take 16 seconds, so 30 is enough.
- The time your code spends between two reads does not count.
- The error is one `IsTransient` accepts, and `CauseOf` calls it `timeout`. `GetBytes` and `Do` try again. The retry round tripper has handed the answer over by then, so there your own loop does.
- The wait for the header is not covered. Set `ResponseHeaderTimeout` for it.
- Do not use it for a stream that is quiet by nature, such as server-sent events without a heartbeat. A connection upgraded by a `101`, such as a WebSocket, is left alone.

Put it beneath `NewRetryRoundTripper`, as its base, so that it also bounds the answers that the retry reads to their end and throws away.

### Bounds httpclient cannot recognize

A `context.WithTimeout` you derive inside your function carries the real deadline value, so it looks like the caller's own. The timeout of a `net.Dialer` of yours looks the same as a caller deadline after the `net` package reports it. Both stay final until you wrap the error in `AttemptTimeout`, which is what `WithAttemptTimeout` does for you. Mark the error yourself when you own a bound httpclient cannot see: one that covers part of an attempt, such as one step inside your function, or a whole-attempt timer you set without `WithAttemptTimeout`.

### GetBytes

`GetBytes` builds its own request, so it takes no per-attempt option. Bound it with the `Client.Timeout` of the client you pass. Or run it as one attempt inside `Do`, with `WithMaxAttempts(1)` on the GET and `WithAttemptTimeout(d)` on the `Do`. The same composition avoids multiplying two attempt counts.

## How httpclient tells them apart

httpclient checks whether the `context.DeadlineExceeded` value itself is in the error's unwrap chain. It does not use `errors.Is`, because net/http's timeout error answers `errors.Is(err, context.DeadlineExceeded)` with true without carrying that value. `errors.Is` would therefore mix up the bounds net/http installs with the caller's own.

Some cases cannot be told apart. The `net` package maps every expired context onto one shared `i/o timeout` value, so a `*net.OpError` or `*net.DNSError` that itself reports a deadline could be the caller's or a dialer's. Those stay final, and `AttemptTimeout(err)` is how the code that set the bound opts back in. The network error must report the deadline itself: in a join where one branch matches the deadline and another holds an unrelated network error, such as a reset, the failure is judged by its causes and stays retryable. `AttemptTimeout` keeps the deadline visible, so `errors.Is(err, context.DeadlineExceeded)` still reports true for your own callers.

## Timeouts under the retrying transport

Under `NewRetryRoundTripper` or `NewRetry`, the retry loop runs inside `client.Do`. There, `http.Client.Timeout` is no longer per-attempt. It caps the whole retry sequence, and a slow attempt that trips it cancels the remaining retries, which is why `NewRetry` sets none.

Put the per-attempt bound on the base transport, as `ResponseHeaderTimeout` on a `Transport()`, which is retried. Put the total on the request context or `TransportConfig.MaxElapsedTime`.

`MaxElapsedTime` is checked between attempts, so it cannot interrupt an attempt already stalled inside the base transport. A transport-level timeout can.
