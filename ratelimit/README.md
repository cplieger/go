# ratelimit

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/ratelimit.svg)](https://pkg.go.dev/github.com/cplieger/go/ratelimit) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=ratelimit%2Fgo.mod)](https://github.com/cplieger/go/blob/main/ratelimit/go.mod)

ratelimit caps how many wrong passwords your Go app checks per client, per account and per known device in each window, for the keys it tracks. A guessing attack on one account runs out of tries long before it runs out of guesses, and your app bounds traffic spread across many keys.

It replaces a hand-written map of failure counters next to a sign-in handler. It uses only the standard library and is licensed under Apache-2.0.

## Why use it

ratelimit is built for an app that checks a password, an API key or a one-time code itself.

- An attempt reserves its slot before you check the secret, so concurrent guesses cannot slip past the count. An unsettled reservation still counts.
- Failures count per client address, per account and per device that signed in before, so a locked account still works from its owner's device, as [OWASP's device-cookie protocol](https://owasp.org/www-community/Slow_Down_Online_Guessing_Attacks_with_Device_Cookies) describes.
- IPv6 clients count per /64, so one host cannot rotate through its addresses.
- Every account key it keeps has one fixed size, so megabyte usernames cost no more memory than short ones once hashed.
- A refusal says how long until it frees, for a `Retry-After` header.
- `Bucket` is one token bucket for a loop that owns it, such as a websocket's read loop.

Use your reverse proxy's rate limit alone if you only need a cap on raw request volume.

## Install

```sh
go get github.com/cplieger/go/ratelimit@latest
```

## Usage

Build one limiter for the app and shut it down with the server:

```go
limiter, err := ratelimit.New(ctx, ratelimit.DefaultConfig())
if err != nil {
    return err
}
defer limiter.Shutdown(context.Background())
```

Reserve the attempt before you check the secret, then settle it:

```go
r, err := limiter.Attempt(ratelimit.Attempt{
    IP:      ratelimit.IPKey(clientAddr),
    Account: ratelimit.AccountKey(canonicalName),
})
if refused, ok := errors.AsType[*ratelimit.RefusedError](err); ok {
    w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(refused.RetryAfter.Seconds()))))
    http.Error(w, "too many attempts", http.StatusTooManyRequests)
    return
}
if err != nil {
    http.Error(w, "internal error", http.StatusInternalServerError)
    return
}
if !passwordMatches {
    r.Fail()
    return
}
r.Succeed()
```

`AccountKey` takes the name after your app's own normalization, so every spelling of one account shares one key. A name your normalization refuses goes through `RawAccountKey`, which keys it apart from every accepted name, so a refused name still runs out of tries. An attempt on an OpenID Connect identity uses `IdentityKey(issuer, subject)`.

`Cancel` takes an attempt back without counting it, for a refusal before any secret was checked. `Request` counts a call on a route that needs no sign-in.

ratelimit logs nothing. A new key that arrives at a dimension already holding `MaxEntries` keys drops the key used longest ago. If that key was still at its limit, the limiter hands you an `Eviction` through `Config.Evicted`, one per such dimension after each `Prune` and once more when it stops. Log it as a warning, since it means a spray of keys is wider than your limiter remembers. `Evicted` runs on the limiter's own goroutine, so keep it quick.

`Example` on pkg.go.dev is runnable, and `go test` keeps it true.

## API

- `New(ctx, cfg)` returns a `*Limiter` whose prune loop runs until ctx ends or `Shutdown`. `DefaultConfig()` gives 10 failures per 15 minutes per IP, 100 per hour per account, 10 per hour per device, 60 requests per minute per IP, an IPv6 /64 and 10,000 keys per dimension.
- `(*Limiter).Attempt(Attempt)` returns a `*Reservation`, settled by `Succeed`, `Fail` or `Cancel`. `Reservation.Trusted()` reports whether the attempt counted on a device's own bucket.
- `(*Limiter).Request(IP)` counts one call on an anonymous route.
- `IPKey(addr)`, `AccountKey(canonical)`, `RawAccountKey(raw)` and `IdentityKey(issuer, subject)` build the keys. `Device` is a 16-byte id your app gives a device it verified, and the zero `Device` is none.
- `*RefusedError` carries `Dimension` and `RetryAfter` and matches `ErrRefused`. `*ConfigError` names the `Config` field `New` refused and matches `ErrConfigInvalid`.
- `NewBucket(every, burst)` returns a full `*Bucket`, and `Take(now)` spends one token.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/ratelimit).

## Unsupported by design

The windows live in memory and start over when the app restarts, and two replicas of an app count apart. ratelimit does not issue or verify device cookies. Your app signs them with its own key and passes the verified `Device`. It does not normalize names, since what counts as one account is your app's rule. Past `MaxEntries` keys, a new key is never refused for capacity. It takes the place of the key used longest ago, so bound a spray across many keys elsewhere on the route.

## Contributing

Issues and pull requests are welcome. The [shared contributing rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) apply.

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
