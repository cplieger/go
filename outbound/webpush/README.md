# webpush

One message to one browser, also while its page is closed: encrypted, signed, and sent only to the services of the browsers' makers. `parts/messages` stands on it and brings the rest: who gets what, where it is kept, when it is tried again.

```go
sender, err := webpush.New(webpush.Config{Key: key, Contact: "mailto:you@example.org"}) // an ECDSA key on P-256
sender.PublicKey() // what the page gives to pushManager.subscribe

ep, err := webpush.CheckSubscription(sub) // before it is stored: Send would refuse it too
res, err := sender.Send(ctx, sub, webpush.Message{Payload: payload, TTL: time.Hour, Urgency: webpush.UrgencyHigh})
```

- **An answer is a `Result`:** `Accepted`; `Gone`, delete the subscription; `Unauthorized`, keep it, since it is the sender that is refused, by a wrong clock or another key; `Limited` or `Unavailable`, wait at least `RetryAfter` and try again; `TooLarge` and `Rejected` are faults of the app.
- **No answer is an `*Error`:** `ReasonTransport`, try later; `ReasonProxy`, the setting is wrong; any other reason refused the message before it was sent.
- It goes to Google, Mozilla, Microsoft and Apple and nowhere else: [the list, with its sources](docs/hosts.md). One try, no redirect, ten seconds.
- No error shows the address of a subscription, which is a secret, a key, or what the service said.
- A payload has at most `MaxPayload` bytes, 2,559: Firefox on Android takes no more.
- With `GODEBUG=http2debug=1` Go itself logs every header, the signature too. Do not set it where messages are sent.
- A proxy only if the app gives one: `Config.Proxy`, see [httpclient](../README.md#httpclient).

For tests `pushtest` is such a service on this machine: it decrypts as a browser does and answers as you say. The message on the wire: [docs/protocol.md](docs/protocol.md).
