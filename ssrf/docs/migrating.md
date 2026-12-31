# Upgrading

This page lists, newest first, each change of ssrf that asks you to edit your code, and the edits. To find the steps between your pin and the new one, run `git diff ssrf/<your version>..ssrf/<new version> -- ssrf/docs/migrating.md` in a clone of cplieger/go, such as `git diff ssrf/v2.0.0-dev.9..ssrf/v2.0.0-dev.12 -- ssrf/docs/migrating.md`, and do the edits it adds oldest first. A release whose diff adds no step needs no change on your side.

## The message of a log line is a name

Each message was a sentence, or began with one. It is a name now, and what the sentence said beyond the name stands in the field `detail`. If a test, an alert or a log query of yours looks for an old message, look for the name. A test that wants an old message to be absent passes without proving anything, so change it too.

| Old message | Name |
| --- | --- |
| `ssrf control blocked` | `ssrf.control.blocked` |
| `ssrf dial aborted` | `ssrf.dial.aborted` |
| `ssrf dial blocked` | `ssrf.dial.blocked` |
| `ssrf dial capped` | `ssrf.dial.capped` |
| `ssrf dial failed` | `ssrf.dial.failed` |
| `ssrf proxy failed` | `ssrf.proxy.failed` |
| `ssrf redirect blocked` | `ssrf.redirect.blocked` |
| `ssrf request blocked` | `ssrf.request.blocked` |

## Only 2000::/3 is public IPv6 space

`IsPublicAddr`, `IsPublicHost`, `ValidateURL`, the URL policies and `SafeTransport` now refuse every IPv6 address outside `2000::/3`, but for NAT64 with a public IPv4 address inside. An IPv4-mapped address such as `::ffff:8.8.8.8` is still judged as IPv4. Inside `2000::/3` they also refuse the former 6bone `3ffe::/16` and what `2001::/23` holds beside the blocks IANA marks as globally reachable, three anycast addresses among it. [Blocked address ranges](blocked-ranges.md) has the list.

1. Change a test that expects `::8.8.8.8`, or an address such as `4000::1`, to be public. No server on the internet has one.
2. If you call `IsPublicAddr` on the address of a visitor, one from this space no longer counts as public. No visitor from the internet has one.

## A redirect hook does not see Referer

1. If the `next` you pass to `SafeRedirectPolicy` or `URLPolicy.RedirectPolicy` reads `Referer`, read `via[len(via)-1].URL` instead. It can hold a user name and password, which net/http leaves out of the `Referer` it writes, so do not log it whole. The header is deleted before `next` runs, and again after it in every spelling. Code that deleted it first can go.

## CheckProxyURL applies proxyrule's proxy URL grammar

`CheckProxyURL` and a `WithProxy` dial check the proxy URL with `proxyrule.CheckURL`, the grammar httpclient's `ProxyFunc` applies too, and a `CONNECT` answer's 5xx split uses `proxyrule.RetryableConnectStatus`.

1. A URL you build in code with a scheme in uppercase, such as `HTTP`, is refused as `scheme_refused`, since net/http matches the scheme in lowercase only. Write it in lowercase; a URL from `url.Parse` already is.
2. An IPv6 host written without brackets, such as `socks5://::1:1080`, and an `http` or `https` user name or password that holds a control character, such as `%00`, are refused as `invalid_url`. Write `socks5://[::1]:1080`, and remove the control character from the login. A host you build in code in brackets that is not an IPv6 address, such as `[proxy.lan]:3128`, is refused as `invalid_url` too.
3. The grammar is checked before the `socks5h` refusal. A `socks5h://` URL that also breaks a rule, such as `socks5h://::1:1080` or `socks5h://-proxy:1080`, is now `invalid_url` where it was `scheme_refused`. A `socks5h://` URL that passes the grammar is still `scheme_refused`.

## ssrf builds for Linux only

ssrf supports Linux only: CI now builds and tests it on Linux only. Build and deploy it for Linux; a program that must build for another system keeps its current pin. Nothing changes on Linux.

## SafeRoundTripper checks every request scheme

1. To get an `*ssrf.Error` of `KindBadScheme` for every scheme your `WithURLPolicy` policy does not allow, such as `ftp://`, switch from `SafeTransport` to the new `SafeRoundTripper`. `SafeTransport` is unchanged and still leaves every scheme but `http` and `https` to net/http, so nothing changes until you switch. `SafeRoundTripper(opts...)` takes the `SafeTransport` options and returns an `http.RoundTripper` that checks every request's URL against the policy before net/http sees it. A round tripper that checked the scheme in front of `SafeTransport` goes. The edits, in order:
   1. Keep your options, `WithURLPolicy` included, and your client's `CheckRedirect`.
   2. Replace the call to `SafeTransport` with `SafeRoundTripper`, with the same options.
   3. Pass the round tripper it returns where your scheme check passed requests on, such as the `next` of your own wrapper or the client's `Transport`.
   4. Delete your scheme check.
2. Code that changes fields on the transport, registers a protocol or calls `NewClientConn` keeps `SafeTransport` and its own scheme check, because the transport behind `SafeRoundTripper` cannot be reached.

## Followed redirect hops carry no Referer

1. `SafeRedirectPolicy` and `URLPolicy.RedirectPolicy` delete the `Referer` header from each hop they follow, after your `next` function runs. net/http filled it with the previous URL, path and query included. A server that read `Referer` on a redirected request no longer receives it, and a `next` that set it no longer sends it. Code that deleted it in its own `next` can drop that line.

## Redirect policies check a hop again after next

1. When your `next` function answers nil, `SafeRedirectPolicy` and `URLPolicy.RedirectPolicy` check the hop again. A `next` that rewrites `req.URL` to a target the policy refuses now gets an `*ssrf.Error` of that target's `Kind`, where the request was sent before. A `next` that leaves `req.URL` nil gets `KindInvalidURL`. A `next` that never rewrites the URL sees no difference.

## SafeTransport checks every request's URL with WithURLPolicy

1. `WithURLPolicy(policy)` is a new `TransportOption` that checks the URL of every `http` and `https` request against the policy, the first request, each redirect hop and a request that reuses an HTTP/2 connection included, before a proxy is asked or a connection opened. A round tripper that called `policy.Validate` before handing the request to the transport goes: pass `ssrf.WithURLPolicy(policy)` to `SafeTransport` instead. A refusal is an `*ssrf.Error` of the URL's own `Kind`, logged as `ssrf request blocked`.
2. A URL whose scheme is neither `http` nor `https` never reaches the check. net/http refuses it with its own `unsupported protocol scheme` error, which is not an `*ssrf.Error`, and opens no connection. Code that reads that refusal with `errors.As` keeps its own scheme check in front of the transport, or treats net/http's error as a refusal. [SafeRoundTripper checks every request scheme](#saferoundtripper-checks-every-request-scheme) replaces that check.
3. Under the option the transport's `Proxy` field and its registered `http` and `https` protocols hold the check. Code that sets `Proxy` on such a transport removes part of the check: name a proxy with `WithProxy`. `RegisterProtocol` for `http` or `https` on such a transport panics, and a `Clone` of it skips the check on a reused HTTP/2 connection: call `SafeTransport` again instead.

## Upgrading to `v2.0.0-dev.12`

1. A `CONNECT` answer of 501, 505, 506, 508, 510 or 511 now fails with `ProxyRefused` in place of `ProxyUnavailable`, because a retry gets the same answer. These are the 5xx codes `httpclient.IsRetryableStatus` never retries. Code that retries or reports `ProxyUnavailable` no longer sees them, and handles them as it handles a 403.
2. These failures log `ssrf proxy failed` with the `reason` label `refused` at `Warn`, where they logged `unavailable` at `Debug`. Every other 5xx and every SOCKS5 reply keep their reason.

## Upgrading to `v2.0.0-dev.9`

1. `WithFixedHosts` also accepts an entry with a leading dot, such as `.notify.windows.com`, which names every host under that suffix and never the suffix itself. This is an additive option shape: a list with no such entry behaves as before, so there is nothing to change.

## Upgrading to `v2.0.0-dev.8`

A proxy that failed on its side, usually because it could not reach the destination, now fails with the new reason `ProxyUnavailable` in place of `ProxyRefused`. Add a `ProxyUnavailable` case wherever you switch on a `ProxyError`'s `Reason`.

1. A `CONNECT` answer with any 5xx status, such as 502 or 503, is `ProxyUnavailable`.
2. A SOCKS5 reply of general failure (1), network unreachable (3), host unreachable (4), connection refused (5) or TTL expired (6) is `ProxyUnavailable`.
3. These failures log `ssrf proxy failed` with the `reason` label `unavailable` at `Debug`, where they logged `refused` at `Warn`. An alert or dashboard that counts `refused` lines no longer sees these failures. They appear only with the logger at `Debug`, so watch the errors your client returns for `ProxyUnavailable` instead.

Every other answer outside 2xx, such as 403 or 404, and every other SOCKS5 failure reply stay `ProxyRefused`. A 407 stays `ProxyAuthRequired`.

## Refusals keep the caller's operands out of their text

These changes remove the exported fields `Error.Host` and `Error.Err`, so Go's import-compatibility rule puts them on a new module path. Change every import of `github.com/cplieger/go/ssrf` to `github.com/cplieger/go/ssrf/v2`. The previous line stays available at `ssrf/v1.1.0` and receives no further releases.

1. `Error.Error()` returns the fixed refusal message alone. It no longer renders the refused host, scheme, port, address, zone or network, nor the cause's text, the parser's quoted URL included. `errors.As` still reaches the cause through `Unwrap`.
2. Read the refused non-host value (scheme, port text, address, zone, network, resolved IP) with the new accessor `Error.Value()`: one line, at most 259 bytes with the marker included.
3. `Error.Host` and `Error.Err` are no longer exported fields: read them with the `Host()` and `Unwrap()` methods, and build a test fixture with the refusal the package returns rather than an `&ssrf.Error{Host: ...}` literal. `Error.Value` was never a field, so `Value()` is a new accessor rather than a replacement for one. All three operands now sit in unexported fields, so `json.Marshal`, a nested slog record, `%#v` and a copy of the struct render the kind and the fixed message alone. `Host()` returns the host sanitised to one line and capped at 253 bytes with the marker included. Compare it for equality only for a host already known legal. Both accessors hand back caller-supplied text, so keep it out of log records. HTML or JSON output uses its own encoder.
4. Dial errors after the address check are fixed text (`dial: context done before a connection`, `dial: all N addresses failed`) and no longer name the host. The cause stays reachable.
5. No log line carries an operand any more. Every transport, Control and redirect record carries its `reason` and the counts around it, and nothing the caller or the peer supplied: `host`, `address`, `ip` for an address that does not parse, the unparseable `port` text, and every rendered `error` are gone. The numeric `port` of a refused-but-parseable port, the `network` a dial or Control call was given, and the `resolved_ip` a policy denied are gone too: the port is the caller's, the network is an argument of the exported dial function, and the address is the resolver's answer. What stays: `reason`, `hops`, `resolved`, `dialing` and `ips_tried`. The refused host and value are on the returned `*ssrf.Error`, behind `Host()` and `Value()`. Update a log query on any of the dropped attributes, and read the hop-limit line's `hops` where it used to read `host`.
6. `NewError(kind, msg, cause)` builds an `*ssrf.Error` for a caller that needs a typed refusal of its own, such as a test fixture, in place of the `&ssrf.Error{Kind: k, Host: h, Err: cause}` literal that no longer compiles. It boxes the cause, which `Unwrap` returns, and carries no host or value: a refusal the package returns is what carries those, behind `Host()` and `Value()`.
7. The final dial-failure Debug line carries `reason` `all_addresses_failed` with `ips_tried`, in place of the resolver's and dialer's rendered text.
