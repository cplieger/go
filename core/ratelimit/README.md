# ratelimit

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/core/ratelimit.svg)](https://pkg.go.dev/github.com/cplieger/go/core/ratelimit) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=core%2Fgo.mod)](https://github.com/cplieger/go/blob/main/core/go.mod)

ratelimit caps how many wrong passwords your Go app checks per client and per account in each window, for the keys it tracks, and leaves the browsers of your users out of what a stranger does. A guessing attack on one account runs out of tries long before it runs out of guesses, and your app bounds traffic spread across many keys.

It replaces a hand-written map of failure counters next to a sign-in handler. It uses only the standard library and is licensed under Apache-2.0.

## Why use it

ratelimit is built for an app that checks a password, an API key or a one-time code itself.

- An attempt reserves its slot before you check the secret, so concurrent guesses cannot slip past the count. An unsettled reservation still counts.
- Failures count per client address and per account. A browser that signed in before is outside of the account's window, so somebody who guesses at an account from another address does not lock that browser out, as [OWASP's device-cookie protocol](https://owasp.org/www-community/Slow_Down_Online_Guessing_Attacks_with_Device_Cookies) describes.
- IPv6 clients count per /64, so one host cannot rotate through its addresses.
- Every account key it keeps has one fixed size, so megabyte usernames cost no more memory than short ones once hashed.
- A refusal says how long until it frees, for a `Retry-After` header.
- `Bucket` is one token bucket for a loop that owns it, such as a websocket's read loop.

Use your reverse proxy's rate limit alone if you only need a cap on raw request volume.

## Install

```sh
go get github.com/cplieger/go/core@latest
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

`UserKey` keys a known user by its ID. Your IDs must never change or be reused, so a rename moves no failures or known browsers to a new user. A name no user holds counts on `NameKey` after your normalization, and a name it refuses on `RawNameKey`. `IdentityKey(issuer, subject)` keys an OpenID Connect identity.

`Cancel` takes an attempt back without counting it, for a refusal before any secret was checked. `Request` counts a call on a route that needs no sign-in, and `Lookup` a call your app makes for an account, such as one to a service that knows stolen passwords.

ratelimit logs nothing. Past `MaxEntries` keys, a new key drops the key used longest ago. After each `Prune` and at stop, `Config.Evicted` gets one `Eviction` per dimension that dropped keys still at their limit, with their count. Log it as a warning, since a spray of keys is wider than the limiter remembers. Keep `Evicted` quick, because it runs on the limiter's own goroutine.

`Example` on pkg.go.dev is runnable, and `go test` keeps it true.

### Browsers you know

Keep a row for each browser a person has signed in with, and give the browser a cookie that finds it. An attempt from such a browser is not in the account's window, and your app counts the failures on the row itself. Look the row up again at each step, from the cookie of that request:

```go
known := func(r *http.Request, user User) string { // the row's ID, "" for a new browser
    id := browsers.Of(user.ID, r)
    if id != "" && !limiter.Known(id) {
        return "" // too many sign-ins from it: count it as a new browser, not as refused
    }
    return id
}

// the password
first, err := limiter.Attempt(ratelimit.Attempt{IP: client, Account: account, Browser: known(r, user)})
// ... right: first.Cancel(), and keep first.Binding() with the sign-in that waits for its code

// the code, in a later request
second, err := limiter.Attempt(ratelimit.Attempt{IP: client, Account: account, Browser: known(r, user), Binding: binding})
// ... right: second.Succeed()
```

- **Count a wrong password and a wrong code on the row,** and forget the browser after a few of them. For a known browser the limiter counts failures per client address alone.
- **Pass `Browser` at the second step too.** Without it, the step is one of a new browser and meets the account's window. Take the ID from the cookie and never from the `Binding`, or a browser you have forgotten meanwhile stays known.
- **Pass the `Binding`.** A browser that was new at the password is then new at the code as well. Without it the second step counts as a first one.
- **The ID is your own,** never a value of the request, and no two browsers of any two users share one.

Somebody who guesses at an account from another address does not shut out the browsers it knows. A new device, and a browser that lost its cookie, still wait while the account's window is full. So does a known browser after too many sign-ins, as when somebody has stolen its cookie and uses it up.

### An answer that does not tell

With `MaskAccountLimit`, a full account's window does not refuse. The `Reservation` is `Masked` and counts on the client address alone. **Nobody signs in on a masked attempt, also with the right password.** Your app answers as for a wrong one:

```go
right := found && user.PasswordMatches(password)
if !right || r.Masked() {
    r.Fail()
    wrongPassword(w)
    return
}
r.Succeed()
```

So the answer does not tell that somebody attacks the account. The rest is your app's part: a masked attempt, a name that nobody has and a wrong password get the same status, the same words and the same work. Check a password each time, for a name that nobody has against a fixed hash, or the time tells them apart.

## API

- `New(ctx, cfg)` returns a `*Limiter` whose prune loop runs until ctx ends or `Shutdown`. `DefaultConfig()` gives 10 failures per 15 minutes per IP, 100 per hour per account, 10 sign-ins per minute per known browser, 60 requests per minute per IP, 20 lookups per hour per account, an IPv6 /64 and 10,000 keys per dimension.
- `(*Limiter).Attempt(Attempt)` returns a `*Reservation`, settled by `Succeed`, `Fail` or `Cancel`. `Known()`, `Masked()` and `Binding()` say how it was counted.
- `(*Limiter).CheckIP(IP)` refuses when the IP's failure window is full and reserves nothing.
- `(*Limiter).Request(IP)` counts one call on an anonymous route, `(*Limiter).Lookup(Account)` one lookup, and `(*Limiter).Known(id)` one sign-in from a known browser.
- `IPKey(addr)`, `UserKey(id)`, `NameKey(canonical)`, `RawNameKey(raw)` and `IdentityKey(issuer, subject)` build the keys.
- `*RefusedError` carries `Dimension` and `RetryAfter` and matches `ErrRefused`. `*ConfigError` names the `Config` field `New` refused and matches `ErrConfigInvalid`.
- `NewBucket(every, burst)` returns a full `*Bucket`, and `Take(now)` spends one token.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/core/ratelimit).

## Unsupported by design

The windows live in memory and start over when the app restarts, and two replicas of an app count apart. ratelimit keeps no browsers and issues no cookies. Your app does, and it passes the ID of a browser only for the user that browser belongs to. It does not normalize names, since what counts as one account is your app's rule. Past `MaxEntries` keys, a new key replaces the one used longest ago and is never refused, so bound a spray across many keys elsewhere on the route.

## Contributing

Issues and pull requests are welcome. The [shared contributing rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) apply.

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](../LICENSE).
