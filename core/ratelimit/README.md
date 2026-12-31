# ratelimit

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/core/ratelimit.svg)](https://pkg.go.dev/github.com/cplieger/go/core/ratelimit) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=core%2Fgo.mod)](https://github.com/cplieger/go/blob/main/core/go.mod)

ratelimit gives one loop of your Go app a token bucket, such as the loop that reads a WebSocket. A client that sends too fast then loses single messages, or its connection, and not your app's time.

It replaces a hand-written counter with a timer next to the loop. It uses only the standard library and is licensed under Apache-2.0.

## Why use it

- `NewBucket(every, burst)` holds `burst` tokens at the start and gains one after each `every`.
- It has no lock, no timer and no goroutine, and counts from the time you hand to it. So a test needs no waiting.

Consider [golang.org/x/time/rate](https://pkg.go.dev/golang.org/x/time/rate) if several goroutines share one limit, or if a caller has to wait for its turn.

## Install

```sh
go get github.com/cplieger/go/core@latest
```

## Usage

```go
messages := ratelimit.NewBucket(100*time.Millisecond, 50) // 50 at once, then 10 per second
for {
    msg, err := conn.Read(ctx)
    if err != nil {
        return err
    }
    if !messages.Take(time.Now()) {
        return errTooFast // close the connection
    }
    handle(msg)
}
```

One goroutine owns a `Bucket`. `NewBucket` panics when `every` or `burst` is not positive.

## API

- `NewBucket(every, burst)` returns a full `*Bucket`.
- `(*Bucket).Take(now)` spends one token and reports whether there was one. A refused `Take` spends nothing.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/core/ratelimit).

## Unsupported by design

ratelimit counts for one owner and knows no clients. To limit requests for each address, or wrong API keys, use `KeyedRateLimiter` and `FailureLimiter` of [httpserver](../../httpserver/README.md). Tries of a password belong to whatever checks the password.

## Contributing

Issues and pull requests are welcome. The [shared contributing rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) apply.

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](../LICENSE).
