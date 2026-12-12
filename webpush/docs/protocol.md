# The message on the wire

This page covers what `Send` checks, the request it posts, how it encrypts and signs it, the bounds on the connection, and how it classifies the answer. It is for anyone reading a push service's logs or writing a receiver.

## The checks

`Send` runs these checks in order and stops at the first refusal. A refusal is an `*Error` with the `Reason` named below, and it sends nothing and opens no connection. `CheckSubscription` runs the first three.

1. **Endpoint form**, `endpoint_invalid`. The endpoint is at most 1,024 bytes and parses as an absolute `https` URL with no userinfo, no fragment and no port, not even an empty one (`https://fcm.googleapis.com:/`). The host is ASCII labels of letters, digits and hyphens joined by single dots, with no trailing dot and no label starting `xn--` in any case. It is compared after ASCII lowering, so no non-ASCII rune can lower to an ASCII one. A query is allowed, since WNS endpoints carry `?token=`.
2. **Push host**, `host_not_allowed`. The host is on the [push-host list](hosts.md).
3. **Keys**, `key_invalid`. `P256dh` decodes from base64url, padded or not, to a 65-byte uncompressed point on P-256, and `Auth` decodes to exactly 16 bytes.
4. **Message.** The payload is at most `MaxPayload` (2,559) bytes, `payload_too_large`, and is never truncated. `TTL` is at least 1 s, `ttl_invalid`. `Urgency` is empty or one of `very-low`, `low`, `normal` and `high`, `urgency_invalid`. `Topic` is empty or 1 to 32 characters of the URL-safe base64 alphabet (RFC 8030 section 5.4), `topic_invalid`.

`Error.Host` is set only once check 2 has passed, so a host a person supplied that is off the list is never echoed.

## The request

One `POST` to the endpoint, with these headers:

| Header | Value |
| --- | --- |
| `Content-Encoding` | `aes128gcm` |
| `Content-Type` | `application/octet-stream` |
| `TTL` | `Message.TTL` in whole seconds, rounded down |
| `Urgency` | `Message.Urgency`, only when set (RFC 8030 reads an absent one as `normal`) |
| `Topic` | `Message.Topic`, only when set |
| `Authorization` | `vapid t=<JWT>, k=<PublicKey()>` |

## Encryption

The body is RFC 8291's message encryption in RFC 8188's `aes128gcm` format, with a fresh ephemeral P-256 key and a fresh 16-byte salt for every message.

- The plaintext is the payload, the `0x02` delimiter, then zeros up to 1,024, 2,048 or 2,560 bytes, the smallest that holds them. A receiver sees only the size class, never the payload's length.
- The body is one record: an 86-byte header (the salt, `rs` 4096, `idlen` 65 and the ephemeral public key as `keyid`), the padded plaintext and the 16-byte tag. It is at most 2,662 bytes, under the 2,744 that Mozilla's FCM bridge accepts.
- The keys follow RFC 8291 section 3.4: HKDF-SHA-256 over the ECDH secret with `Auth` as salt and `"WebPush: info" 0x00 || browser key || ephemeral key` as info, then RFC 8188's content-encryption key and nonce from the record's salt.

The tests reproduce RFC 8291 section 5's published message byte for byte and decrypt RFC 8188 section 3's examples.

## VAPID

The `Authorization` header carries an ES256 JWT (RFC 8292) and the Sender's public key.

- The header is `{"typ":"JWT","alg":"ES256"}`. The claims are `aud`, the endpoint's origin `https://<host>` from the lowered host; `exp`, 12 hours ahead, inside RFC 8292's 24; and `sub`, `Config.Contact`.
- The signature is the 64-byte `R||S` form RFC 7518 section 3.4 requires, each half 32 bytes with leading zeros kept. Push services refuse the ASN.1 DER form.
- One JWT per audience is cached and reused for one hour, then signed again.

## The connection

Each Sender has one transport, built by go/ssrf's `SafeTransport` and reaching only the push hosts on port 443.

- `Send` makes one `RoundTrip`, never through an `http.Client`, so it follows no redirect and never parses a `Location`. net/http may still resend an HTTP/2 request the server reported as unprocessed, which delivered nothing.
- The transport keeps no connection idle, after an answer or after a dial a cancelled send left behind. net/http logs, through the standard logger, any bytes a peer sends on an idle HTTP/1 connection, and those bytes could be anything. The cost is one TLS handshake per send.
- One `Send` is bounded to 10 s, or the caller's earlier deadline.
- One connection is bounded to 5 s across resolution, every address, the proxy tunnel and the origin TLS handshake.
- With `Config.Proxy` set, the tunnel names the push host (`CONNECT fcm.googleapis.com:443`), so a proxy that allows by name admits push with no setup. TLS to the push host is verified end to end inside the tunnel. A host the function sends direct, such as a `NO_PROXY` host, is dialed with ssrf's address check. webpush never reads `HTTPS_PROXY` itself.

## The answer

Any HTTP answer is a `Result`, whatever its status:

| Status | `Outcome` |
| --- | --- |
| 2xx | `Accepted` |
| 404, 410 | `Gone`: the subscription is dead |
| 401, 403 | `Unauthorized` |
| 413 | `TooLarge` |
| 429, 406 | `Limited` (406 is native WNS's throttle answer) |
| 5xx | `Unavailable` |
| any other, a 3xx included | `Rejected` |

`RetryAfter` is the answer's `Retry-After`, in seconds or as a date, uncapped, and 0 when absent. At most 4 KiB of the body is read and dropped before the connection closes. The body is never returned or put in an error.

A send that gets no answer is an `*Error` with `ReasonTransport`, or `ReasonProxy` when the proxy setting itself is unusable: a refused scheme, an invalid proxy URL, a failing proxy function or a proxy asking for credentials. `Cause()` names the failure from a closed set: ssrf's proxy reason or refusal kind, then httpclient's cause names such as `reset`, `timeout` and `tls`, then `canceled`.

## What an error never carries

No endpoint, path, query, token or response text appears in a `Result` or an `Error`. `Error` has no `Unwrap`, so `errors.As` finds nothing behind it, and every `fmt` verb, `%#v` included, writes only `Error()`. Its `Is` forwards to the cause, so `errors.Is(err, context.DeadlineExceeded)` and `errors.Is(err, context.Canceled)` still match. net/http quotes peer bytes in some errors, such as a malformed status line or HTTP/2 GOAWAY debug data, which is why the cause is kept out of every rendering.

webpush writes no log line of its own. ssrf's transport logs a refused dial or a proxy failure to `slog`'s default logger, naming the host, port and refusal kind, never a path.
