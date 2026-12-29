# webpush

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/webpush.svg)](https://pkg.go.dev/github.com/cplieger/go/webpush) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=webpush%2Fgo.mod)](https://github.com/cplieger/go/blob/main/webpush/go.mod)

webpush sends Web Push notifications from your Go server to your users' browsers. It encrypts and signs one message for one browser subscription, posts it only to the browser vendors' push services, and tells you whether the push service accepted it, wants you to wait, or no longer knows the subscription.

It is licensed under Apache-2.0.

## Why use it

webpush is built for apps that keep their own subscriptions, retry policy and logs, and want the protocol done right underneath.

- It follows RFC 8291 and RFC 8188 for the message encryption, RFC 8292 for VAPID and RFC 8030 for `TTL`, `Urgency` and `Topic`. The tests reproduce the RFCs' published examples byte for byte.
- It posts only to the vendors' push hosts: Google's FCM, Mozilla's autopush, Microsoft's WNS and Apple. `CheckSubscription` refuses any other endpoint before you store it, with no network call.
- A message that would be refused never leaves: a TTL under 1 s, a payload over `MaxPayload`, a malformed `Topic` or an unknown `Urgency` is an error, and nothing is sent.
- Every answer is a `Result` with an `Outcome` class (`Accepted`, `Gone`, `Unauthorized`, `TooLarge`, `Limited`, `Unavailable`, `Rejected`) and the `Retry-After` the push service stated, uncapped.
- A send with no answer is an `*Error` whose `Reason` and closed `Cause()` name what failed. No endpoint, token or peer text appears in any error rendering, `%#v` included.
- It sends through go/ssrf's transport, with one attempt per send, no redirect followed, 10 s per send and 5 s per connection. An outbound proxy is explicit: webpush never reads `HTTPS_PROXY` itself.
- It holds no storage, retry or logger of its own.

## Install

```sh
go get github.com/cplieger/go/webpush@latest
```

## Usage

Build one Sender from your VAPID key, hand its public key to the subscribe page, and check each subscription before you store it:

```go
sender, err := webpush.New(webpush.Config{
    Key:     vapidKey, // *ecdsa.PrivateKey on P-256
    Contact: "https://github.com/you/yourapp",
})
if err != nil {
    return err
}
// The page passes it to pushManager.subscribe as applicationServerKey.
applicationServerKey := sender.PublicKey()

// sub holds the three strings of the browser's PushSubscription.toJSON().
ep, err := webpush.CheckSubscription(sub)
if err != nil {
    return err // refuse the subscription: Send would refuse it too
}
store(sub, ep.Host)
```

Send a message and act on the answer:

```go
res, err := sender.Send(ctx, sub, webpush.Message{
    Payload: payload,
    TTL:     time.Hour,
    Urgency: webpush.UrgencyHigh,
})
werr, _ := errors.AsType[*webpush.Error](err)
switch {
case werr != nil && werr.Reason == webpush.ReasonTransport:
    // No answer: retry later, as for Unavailable.
case werr != nil && werr.Reason == webpush.ReasonProxy:
    // The proxy setting is unusable: the operator must fix it.
case err != nil:
    // The message or subscription was refused, and nothing was sent.
case res.Outcome == webpush.Gone:
    // Delete the subscription.
case res.Outcome == webpush.Limited, res.Outcome == webpush.Unavailable:
    // Wait at least res.RetryAfter, then retry.
}
```

To send through an outbound proxy, set `Config.Proxy` to the function [envx](https://github.com/cplieger/go/tree/main/core/envx)'s `envx.Proxy(httpclient.ProxyFunc)` returns. The tunnel then names the push host, `CONNECT fcm.googleapis.com:443`.

For tests, `webpush/pushtest` is a push service on loopback: it decrypts each message as the browser would, verifies the VAPID JWT and answers as the test sets. `pushtest.NewSender` builds the one Sender that reaches it.

## API

- `New` builds a `Sender` from a `Config`, and `Sender.PublicKey` answers the subscribe page's `applicationServerKey`.
- `Sender.Send` posts one `Message` to one `Subscription` and answers a `Result` with its `Outcome`.
- `CheckSubscription` runs `Send`'s subscription checks with no network call and answers the `Endpoint`.
- `Error` carries the `Reason` and, for a send with no answer, `Cause()`. `MaxPayload` is the largest payload.
- `pushtest` has `NewServer`, `NewSender`, `NewProxy` and `Subscription`.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/webpush).

## Limits

- `MaxPayload` is 2,559 bytes, under RFC 8030's 4,096, because Mozilla's bridge for Firefox on Android refuses a larger body. One limit holds for every host.
- Do not set `GODEBUG=http2debug=1` or `http2debug=2` in a process that sends push: net/http then logs every request header, the `Authorization` token and the endpoint path included.
- Under `GODEBUG=fips140=only`, Go refuses AES-GCM with the derived nonce RFC 8188 requires, so `New` returns an error.

## Documentation

- [The message on the wire](docs/protocol.md) covers the checks, the request, the encryption, VAPID, the connection bounds and the answer classes.
- [The push-host list](docs/hosts.md) lists each admitted host with its vendor source, the hosts left off, and each vendor's limits.

## Contributing

Issues and pull requests are welcome. The [shared contributing rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) apply.

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
