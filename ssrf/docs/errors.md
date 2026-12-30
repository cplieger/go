# Error kinds

This page lists the errors ssrf returns and what each one asks you to do, for a developer handling a refused URL in code.

## The error type

Every refusal is an `*ssrf.Error` with the `Kind` and `Msg` fields and the `Host()`, `Value()` and `Unwrap()` accessors. Its message is `Msg` alone, the package's own fixed text. It never holds the refused host, the refused value or the cause's text, so you can show or log `err.Error()` as it is. The refused host, the refused value and the cause sit in unexported fields, so no default rendering of the error carries them either: `json.Marshal`, a nested slog record, `%#v` and a copy of the struct all print the kind and the fixed message alone. The cause stays behind `Unwrap()`, and `errors.Is` and `errors.As` reach it. `ValidateURL`, `URLPolicy.Validate`, the redirect policies and the transport's checks all return it, and `errors.As` finds it inside the error an `http.Client` returns. A redirect hop that the [`next` function](transport.md#redirect-policies) you pass refuses returns that function's own error instead. `NewError(kind, msg, cause)` builds one for a typed refusal of your own, such as a test fixture.

The error an `http.Client` returns is a `*url.Error` whose text quotes the request URL, query included, so log the `*ssrf.Error` you take out of it. If the client's `Timeout` runs out before a refusal comes back, net/http replaces the error with a timeout error that keeps only its text, and `errors.As` finds nothing. A long redirect chain makes that likelier. When your code switches on `Kind`, bound the request with its context's deadline instead.

An ordinary connection failure after the checks pass, a failed TLS handshake with the destination under `WithProxy`, or a cancelled context, is returned as a plain wrapped error instead. Its message is fixed text too, such as `dial: all 2 addresses failed` or `dial: origin TLS certificate verification failed`, and `errors.Is` and `errors.As` reach the dial, TLS or certificate error or the context's error. An error from your own certificate check or resolver that `errors.As` could not walk is replaced by a fixed one: one that holds a nil pointer, wraps itself, crashes when unwrapped or holds more than 128 errors. A message starts with `SSRF` only when a check refused the request, so a failed DNS lookup, which is a `KindDNSFailed` error, does not.

A `KindDNSFailed` error wraps the resolver's own error when the lookup failed. When the resolver answered with no address, it wraps a `*net.DNSError` with `IsNotFound` set, the error `net.Resolver` returns for a name that does not resolve. So with the standard resolver, or any resolver that reports a failed lookup as a `*net.DNSError`, `errors.As` finds a `*net.DNSError` in every `KindDNSFailed` error.

`Host()` returns the host the refusal is about, such as the host part of a URL or a redirect target, and `""` when the refusal names none. It arrives sanitized to one line and capped at 253 bytes, the longest a DNS name can be. The `...` that marks a cut counts inside the 253. Compare it for equality only against a host you know is legal.

`Value()` returns a refused value that is not a host, such as the scheme, the port text, the address or the zone identifier, and `""` when none is at fault. It arrives sanitized to one line and capped at 259 bytes, the longest `host:port` address, marker included.

Both accessors hand back text your own caller supplied, the URL or host it asked you to reach, so write it into a message a person reads and keep it out of log records. Sanitizing bounds the damage a hostile value can do to a text sink, removing control and bidirectional characters while keeping `<` and `"`. It says nothing about confidentiality. An HTML page or a JSON document you build yourself still needs that format's own encoder.

`Describe()` says in one fixed sentence for a person why the request was refused, such as "The address leads into a private network, which is not allowed." It names neither the host nor the value. A `Kind`, a `ProxyReason` and a `*ProxyError` have the method too. `Describe` of [httpclient](../../httpclient/docs/responses.md#one-sentence-for-a-person) finds it inside the error of a call.

## Kinds

| Kind | Meaning |
| --- | --- |
| `KindInvalidURL` | The URL could not be parsed, or the request has none |
| `KindBadScheme` | The scheme is not in the allowed set |
| `KindEmptyHost` | The URL has no host |
| `KindLocalhost` | The host is `localhost` |
| `KindBareHostname` | The host name has no dot |
| `KindNonPublicIP` | The address is not globally routable |
| `KindDNSFailed` | The DNS lookup failed or returned no address |
| `KindPolicyDenied` | Your own `WithAddressPolicy` refused the address |
| `KindBadPort` | The port is not in the allowed set |
| `KindTooManyRedirects` | The redirect chain passed the 10-hop limit |
| `KindInvalidHost` | The string is not a canonical host at all |
| `KindProtocolsRefused` | The transport's `Protocols` enable unencrypted HTTP/2 without HTTP/1, under which `net/http` pools `http://` and `https://` connections together. Turn HTTP/1 on or unencrypted HTTP/2 off |

A `Kind`'s `String` is the `reason` label the redirect, `WithURLPolicy` request, address-policy and `Protocols` refusal log lines carry. The transport's structural refusals and its disallowed-port refusal log finer labels of their own, such as `port_not_allowed` for `KindBadPort`.

When a redirect is refused because its target failed a check, the policy returns the target's own `Kind`, such as `KindBadScheme`, rather than one value for every refused redirect. So does a request the transport refuses under `WithURLPolicy`, and a hop your `next` function rewrote to a refused target.

## Proxy failures

A connection through a [`WithProxy`](transport.md#through-a-proxy) proxy that fails at the proxy returns a `*ssrf.ProxyError`, and `errors.As` finds it inside the error an `http.Client` returns. A refusal of the destination itself is still an `*ssrf.Error`. `CheckProxyURL` returns the same error for a proxy URL that `WithProxy` would refuse, with the same reason, and `ProxyInvalidURL` for a nil URL. Switch on the error's `Reason` field, a `ProxyReason` whose `String` is the snake_case label the `ssrf proxy failed` log line carries.

Its message is `ssrf proxy <host>:<port>: <reason>` with the proxy's host and port, or `ssrf proxy: <reason>` when the proxy URL holds no valid host and port, or no proxy URL was given. No message, `%+v` rendering or log line holds the proxy URL, its username, its password, or the status code or reply the proxy sent. `Unwrap` returns the network, TLS or DNS error behind a failure, and nil where that error's text could quote the proxy function's error or the proxy's answer.

| Reason | Label | Meaning |
| --- | --- | --- |
| `ProxyFuncFailed` | `func_failed` | The `WithProxy` function returned an error, which is dropped because its text can quote the proxy URL |
| `ProxyInvalidURL` | `invalid_url` | The proxy URL breaks a rule of [proxyrule](../../proxyrule)'s grammar other than the scheme's, such as an unusable host or port, a path, query or fragment, or a username and password its protocol cannot carry, or its host is a zoned IPv6 address |
| `ProxySchemeRefused` | `scheme_refused` | The scheme is not `http`, `https` or `socks5` in lowercase. Use `socks5://` in place of `socks5h://` |
| `ProxyLookupFailed` | `lookup_failed` | The proxy's host name did not resolve |
| `ProxyDialFailed` | `dial_failed` | No address of the proxy accepted the connection |
| `ProxyTLSFailed` | `tls_failed` | The TLS handshake with an `https://` proxy failed, an untrusted certificate included. Pass its CA with `WithProxyTLS` |
| `ProxyTimeout` | `timeout` | The proxy handshake outlived its share of the dial's deadline or 10 seconds |
| `ProxyAuthRequired` | `auth_required` | The proxy asked for credentials or refused the ones sent |
| `ProxyRefused` | `refused` | The proxy refused the tunnel, with a 403 or another status outside 2xx, 407 and 5xx, with a 501, 505, 506, 508, 510 or 511, or with a SOCKS5 failure reply that `ProxyUnavailable` does not list |
| `ProxyClosed` | `closed` | The proxy closed the connection before the tunnel opened |
| `ProxyBadResponse` | `bad_response` | The proxy's answer was malformed, over 16 KiB, or followed by data before the client spoke |
| `ProxyFixedHostInvalid` | `fixed_host_invalid` | A `WithFixedHosts` entry, less any leading dot, is not a host name the host check accepts |
| `ProxyUnavailable` | `unavailable` | The proxy failed on its side, usually because it could not reach the destination: a 5xx status other than `ProxyRefused`'s six, or a SOCKS5 general failure, network or host unreachable, connection refused or TTL expired reply |

## Invalid host or non-public address

`KindInvalidHost` and `KindNonPublicIP` answer different questions, and the difference decides your remedy.

- `KindNonPublicIP` means a well-formed host that points somewhere private, or a resolver that answered with a zoned or invalid address, so the destination itself is the problem. Look for a different destination or resolver.
- `KindInvalidHost` means the string is not a host. It holds a non-ASCII or other illegal byte, bracketed authority syntax, an oversized name or label, or an IP literal with a zone identifier. Normalize your input instead, with an `xn--` A-label or `url.Hostname()`.

## Handling an error

```go
var ssrfErr *ssrf.Error
if errors.As(err, &ssrfErr) {
    switch ssrfErr.Kind {
    case ssrf.KindBadScheme:
        // handle scheme error
    case ssrf.KindNonPublicIP:
        // handle blocked IP
    case ssrf.KindBadPort:
        // handle port restriction
    }
}
```
