# ratelimit

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/core/ratelimit.svg)](https://pkg.go.dev/github.com/cplieger/go/core/ratelimit) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=ratelimit%2Fgo.mod)](https://github.com/cplieger/go/blob/main/ratelimit/go.mod)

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
go get github.com/cplieger/go/core/ratelimit@latest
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

Check the IP window before you look up the user, then reserve the attempt and settle it once the secret is checked:

```go
client := ratelimit.IPKey(clientAddr)
if err := limiter.CheckIP(client); err != nil {
    tooMany(w, err) // the 429 answer below
    return
}
user, found := users.ByName(canonicalName) // read the user once
account := ratelimit.NameKey(canonicalName)  // no user holds the name
if found {
    account = ratelimit.UserKey(user.ID)
}
r, err := limiter.Attempt(ratelimit.Attempt{IP: client, Account: account})
if refused, ok := errors.AsType[*ratelimit.RefusedError](err); ok {
    w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(refused.RetryAfter.Seconds()))))
    http.Error(w, "too many attempts", http.StatusTooManyRequests)
    return
}
if err != nil {
    http.Error(w, "internal error", http.StatusInternalServerError)
    return
}
if !found || !user.PasswordMatches(password) { // the same user the key names
    r.Fail()
    return
}
r.Succeed()
```

`UserKey` keys a known user by its ID. Your IDs must never change or be reused, so a rename moves no failures or trusted devices to a new user. A name no user holds counts on `NameKey` after your normalization, and a name it refuses on `RawNameKey`. `IdentityKey(issuer, subject)` keys an OpenID Connect identity. A `Device` counts only with a `UserKey`.

`Cancel` takes an attempt back without counting it, for a refusal before any secret was checked. `Request` counts a call on a route that needs no sign-in.

ratelimit logs nothing. Past `MaxEntries` keys, a new key drops the key used longest ago. After each `Prune` and at stop, `Config.Evicted` gets one `Eviction` per dimension that dropped keys still at their limit, with their count. Log it as a warning, since a spray of keys is wider than the limiter remembers. Keep `Evicted` quick, because it runs on the limiter's own goroutine.

`Example` on pkg.go.dev is runnable, and `go test` keeps it true.

## API

- `New(ctx, cfg)` returns a `*Limiter` whose prune loop runs until ctx ends or `Shutdown`. `DefaultConfig()` gives 10 failures per 15 minutes per IP, 100 per hour per account, 10 per hour per device, 60 requests per minute per IP, an IPv6 /64 and 10,000 keys per dimension.
- `(*Limiter).Attempt(Attempt)` returns a `*Reservation`, settled by `Succeed`, `Fail` or `Cancel`. `Reservation.Trusted()` reports whether the attempt counted on a device's own bucket.
- `(*Limiter).CheckIP(IP)` refuses when the IP's failure window is full and reserves nothing.
- `(*Limiter).Request(IP)` counts one call on an anonymous route.
- `IPKey(addr)`, `UserKey(id)`, `NameKey(canonical)`, `RawNameKey(raw)` and `IdentityKey(issuer, subject)` build the keys. `Device` is a 16-byte id your app gives a device it verified, and the zero `Device` is none.
- `*RefusedError` carries `Dimension` and `RetryAfter` and matches `ErrRefused`. `*ConfigError` names the `Config` field `New` refused and matches `ErrConfigInvalid`.
- `NewBucket(every, burst)` returns a full `*Bucket`, and `Take(now)` spends one token.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/core/ratelimit).

## Unsupported by design

The windows live in memory and start over when the app restarts, and two replicas of an app count apart. ratelimit does not issue or verify device cookies. Your app signs each one for a user ID, checks that binding, and passes the `Device` only for that user. It does not normalize names, since what counts as one account is your app's rule. Past `MaxEntries` keys, a new key replaces the one used longest ago and is never refused, so bound a spray across many keys elsewhere on the route.

## Contributing

Issues and pull requests are welcome. The [shared contributing rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) apply.

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
