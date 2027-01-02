# Client IP, hosts and credentials

This page is for a developer deciding what a request may claim about itself. It covers the client IP behind a proxy, the Host allowlist, cross-origin writes, loopback-only endpoints, forwarders in front of the host, classifying a listen address, checking configured credentials and the values they travel in, writing a `WWW-Authenticate` challenge and limiting failed authentication.

## What a refused setting entry tells you

Three functions on this page read a list an operator wrote: `ParseHostSetting` takes `ALLOWED_HOSTS` or another host setting, and `ListenOps` runs it on `OpsConfig.Hosts`, `NewTrustedProxies` takes `TRUSTED_PROXIES`, and `NewTokenSet` takes a credential list. Each one reports a refused entry by where it sits in the list, never by any part of its text. A miswired setting can hold a credential, and a message that quotes the entry copies that secret into every log the message reaches. Where the entry sits is enough to act on, because you read the entry in your own configuration.

All three count from zero, as a Go index does: `ParseHostSetting` returns indexes into each slice you passed in `HostSettingRefusals`, `NewTrustedProxies` returns indexes into the slice you passed, and `NewTokenSet` returns indexes into the slice you passed in `TokenSetRefusals`. Every element takes an index, blank or not, so in the list `a,,b` the entry `b` is index 2, provided you kept the empty fields and their order, as `SplitHostSetting` does.

An index addresses the slice you passed and nothing else. If you filtered, reordered or deduplicated entries before parsing, keep your own map back to the line the operator wrote. The parser cannot recover a field that never reached it.

Add one when you write a position for a person to read, so `b` above reads as entry 3. The Warn line `ListenOps` logs for a dropped `OpsConfig.Hosts` entry and the trusted-proxy Warn lines already do: their `positions` attribute counts from 1, while the values these functions return stay zero-based.

The guarantee covers these three functions and nothing else this package writes:

- `ParseHostSetting` on `ALLOWED_HOSTS` or another host setting, and the Warn line `ListenOps` logs for `OpsConfig.Hosts`.
- `NewTrustedProxies` on `TRUSTED_PROXIES`.
- `NewTokenSet` on its credential list.

## Client IP

An app that opens its ports with [`OpenPorts`](listener.md#opening-it) asks `ports.Visitor(r)` and needs nothing of this.

`ResolveClient(r, trusted...)` resolves the client address against the trusted proxy prefixes, a `[]netip.Prefix`, and says where the answer came from.

With no trusted prefixes, or when the direct peer is outside them, it ignores `X-Forwarded-For` and answers the host of `r.RemoteAddr`. That is the TCP peer, which a client cannot spoof at this layer.

Behind a trusted proxy it reads `X-Forwarded-For` from right to left, skipping each trusted hop, and answers the first untrusted entry. That is the correct reading when a proxy appends the peer it saw, as Caddy and most reverse proxies do. The leftmost entry is whatever the client sent.

`X-Forwarded-For` is read as an RFC 9110 list. Every field line is joined into one value, each entry is trimmed of spaces and tabs only, and empty entries are skipped. An entry that is not an address on its own, such as one with a port, quotes or a zone, stops the walk and the peer is answered. So does an entry that is the address of the very hop that wrote it, but for loopback: that proxy saw its visitor under its own address and knows no more of them ([Trusted proxies](listener.md#trusted-proxies)).

Each forwarding header is read up to 64 entries, counted across its field lines, which is far more hops than any real proxy chain has. A header holding more entries, or a `Forwarded` element holding more than 16 parameters, is invalid as a whole and is never read in part. Parsing costs time in proportion to the header's length, however many entries it holds, so `http.Server`'s `MaxHeaderBytes` is what bounds it. From a trusted proxy, an invalid `X-Forwarded-For` answers the peer. From any other peer, an invalid header sets `UntrustedForwarding` and names no address.

`X-Real-IP` and `Forwarded` never set the address, because Caddy passes a client's copy through. The library hardcodes no trusted range. You supply them.

The trusted set must hold every proxy hop between the client and the server. If a hop is missing, the walk stops there and returns that hop's address.

Addresses compare unmapped, so an IPv4 proxy reaching a dual-stack listener as `::ffff:10.0.0.7` matches `10.0.0.0/8`.

The answer is a `ClientResolution`:

| Field | Meaning |
| --- | --- |
| `IP` | The client address |
| `Peer` | The socket peer, unmapped unless it carries a zone, or the zero address when `r.RemoteAddr` is not an IP |
| `PeerTrusted` | The peer is inside the trusted set, whether or not it forwarded a client. In a trusted network that is the proxy and every other machine too. `Forwarded` implies it and `UntrustedForwarding` excludes it |
| `Forwarded` | `IP` came from `X-Forwarded-For` sent by a trusted peer. When false, `IP` is the peer |
| `ForwardingSeen` | The request carried a header a proxy writes, an empty one too, whoever sent it: `Forwarded`, any `X-Forwarded-` header, `X-Real-IP`, `Via`, `CF-Connecting-IP`, `True-Client-IP`, `X-Client-IP` or `Fastly-Client-IP`. False proves nothing: nginx adds no header by default, and a TCP tunnel never does |
| `UntrustedForwarding` | A peer outside the trusted set sent a `Forwarded`, `X-Forwarded-For` or `X-Real-IP` holding at least one non-empty entry, which was ignored |
| `IgnoredPublic` | One of those ignored headers named a public address, as `go/ssrf`'s `IsPublicAddr` judges one: globally routable unicast, so private (RFC 1918, RFC 4193), shared (RFC 6598), loopback, link-local and documentation addresses are not public |
| `ForwardedHTTPS` | A trusted peer sent exactly one `X-Forwarded-Proto` field holding the one token `https`, or `wss` as Traefik writes it for a WebSocket, in any ASCII case. A list such as `https, http`, a repeated field, an empty value or an untrusted peer reads as plain, and `Forwarded: proto=` is not read. A listed proxy must overwrite the client's field, as Caddy does, not append to it |

Use it to decide whether a request is local. Never take a caller for a direct one when `ForwardingSeen` is true. When it is false, still ask [`ForwarderCheck`](#forwarders-in-front-of-the-host) or for a token before you give a first caller an account. A trusted proxy that forwarded nothing answers its own address with `Forwarded` false, so a check on `IP` alone would take the proxy for a local client. `PeerTrusted` marks the machines whose headers you may believe, so read another header a proxy sets, such as `X-Forwarded-Proto`, only when it is true. `UntrustedForwarding` points to a proxy you have not listed, and `IgnoredPublic` to a public client behind it.

For `IgnoredPublic`, an `X-Forwarded-For` or `X-Real-IP` entry names an address even when quoted, bracketed or followed by a port. A `Forwarded` element counts only when it follows RFC 7239 exactly. Its `name=value` pairs are joined by `;` with no spaces, and each name appears once. A `for` value with a port or an IPv6 address must be in quotes.

`ClientIP(r, trusted...)` returns `ResolveClient`'s `IP` as text, for a log line or a rate-limit key. An IPv4-mapped peer reads as its IPv4 address unless it carries a zone, which it keeps, and a `RemoteAddr` that is not an IP reads as `invalid IP`.

`NewTrustedProxies(ctx, entries, logger)` turns your operator's list of proxies into that trusted set and returns the positions it refused. An entry is an address, such as `172.18.0.9`, or a network, such as `172.18.0.0/16`. [Trusted proxies](listener.md#trusted-proxies) says what a network covers and what it leaves out. Read the set anew for each request:

```go
trusted, refused := httpserver.NewTrustedProxies(ctx, entries, logger)
client := httpserver.ResolveClient(r, trusted.Live()...)
```

For the access log, pass `WithClientIPFunc` a function that calls `ClientIP(r, trusted.Live()...)`. The set works on one port as well as on the two-port listener. It ends with `ctx` or `Close`.

### Moving from v3

- `ClientIP` and `WithClientIP` take `netip.Prefix` values.
- `ClientIP` falls back to the unmapped peer address: `::ffff:10.0.0.1` reads `10.0.0.1`, a zoned `::ffff:10.0.0.1%eth0` keeps its form, and an unparseable `RemoteAddr` reads `invalid IP` instead of coming back as written.
- `ClientIP` skips empty `X-Forwarded-For` entries, so `203.0.113.9,` and `203.0.113.9,,10.0.0.2` answer `203.0.113.9` where v3 answered the peer. It trims only spaces and tabs, so an entry padded with other whitespace now answers the peer.
- `ClientIP` reads at most 64 `X-Forwarded-For` entries. A longer header answers the peer, where v3 walked it whole.

## Host allowlist

A DNS rebinding attack starts on a page the attacker controls. The page's own hostname is made to resolve to your service's address, so the victim's browser sends requests to your service with the attacker's name in `Host`. The allowlist refuses any request whose `Host` you did not list, which breaks the attack. It is listed as CWE-346.

- `ParseHostSetting(setting, entries, opts...)` parses the allowlist an operator wrote in `setting`, such as `ALLOWED_HOSTS` or a settings document's `server.allowed_hosts`, into an immutable `*HostPolicy`. An environment variable goes through `SplitHostSetting(value)` first, which splits it on commas and trims whitespace and invisible characters from each entry's edges, as `ListenAddr` trims an address. A caller that holds a list passes its entries as they are, and both get the same policy. The call never fails. An entry no `Host` can match, such as one with a scheme, a path or a CIDR prefix, is dropped and the policy stays active: the second return, `HostSettingRefusals`, holds each dropped entry's position in `Setting` and the instant the call ran in `Since`, in UTC to the second. Report it at start, as one `host_setting_refused` condition per position from `ConditionCodes()`, its id `setting.<n>` or `source.<n>`, or, in an app with no API, one Warn line naming the setting and the positions, and keep serving. A blank setting name keeps `CodeSpecs`' sentence in the refusal.
- `(*HostPolicy).Middleware(errs)` answers 403 with the code `host_not_allowed` for a request whose `Host` is not listed, and logs one Warn line, `httpserver.host.refused`. The answer's message names the host the request asked for, as in `host not allowed: grelot`, so a program that calls under a name nobody listed can say which one. A `Host` that is neither a host name nor an IP address is left out of it. The remediation names the setting: `Add this request's host name to ALLOWED_HOSTS, or use a host name it lists.` A nil policy returns the handler unwrapped. With an `errs` of your own the refusal goes through it. Give your app's catalog the sentence that names the setting with `HostRefusalSpecs(setting, opts...)`, which returns `host_not_allowed`'s `errcode.Spec` in `CodeSpecs`' shape, as in `httpwire.PlainSpecs(httpserver.HostRefusalSpecs("ALLOWED_HOSTS"))`. A blank setting keeps `CodeSpecs`' sentence.
- `(*HostPolicy).Allows(r)` is the same decision for one request. `Active()` and `Size()` describe the policy, for startup logs.
- `(*HostPolicy).LogRefusal(r)` writes the same Warn line for a caller that admits by its own rule and writes its own refusal, so the refusal is logged once in one shape. It uses the policy's logger. A policy with none, a zero-value policy and a nil policy log through `slog.Default` as it is at that moment.
- `WithHostSource(place, entries)` admits hosts from a second place the operator sets beside the setting, such as a public URL saved in the app's Settings. Use it only when your app has such a place. The refusal then names both: `Add this request's host name to ALLOWED_HOSTS or the public URL in Settings, or use a host name they list.` An entry there that no `Host` can match is dropped too, and its position in `entries` comes back in `HostSettingRefusals.Source`. A blank `place` keeps the sentence that names the setting alone. Pass the same option to `HostRefusalSpecs`, which reads only `place`.
- `WithLoopbackExempt(true)` admits a request that came over loopback, described below.
- `WithDirectHosts(true)` admits a request whose `Host` is an IP address or `localhost`, described below.
- `WithHostAllowlistLogger(logger)` sends the refusal line to `logger`. Nil, the default, means `slog.Default()` as it is when the refusal is logged, so a policy parsed before the app installs its logger still logs through it. Pass a logger with a discarding handler to silence it.

The refusal line carries `reason` (`missing host`, `malformed host` or `host not in allowlist`), `host` cut at 128 bytes and empty when it is malformed, `remote` (the socket peer, which behind a reverse proxy is the proxy) and `request_id` when `Logging` set one. It carries no path, because a path can hold a token. The access line with the same `request_id` has the routed path, and with `WithClientIP` the client's address.

Place the middleware before any cross-origin or CSRF check. A rebinding request makes `Origin` and `Host` agree, so a same-origin check alone admits it.

### How matching works

`CanonicalHost(hostport)` is the strict canonicalizer that both the entries and each request's `Host` go through. It lowercases ASCII only, drops the port and the brackets, allows at most one trailing FQDN dot and normalizes IP literals so different spellings of one address compare equal. It returns `""` for anything malformed.

A name is ASCII labels of letters, digits, hyphens and underscores (Docker Compose service names carry underscores), with an optional `:port` up to 65535. Each label is at most 63 bytes and neither starts nor ends with a hyphen. The whole name is at most 253 bytes. An IPv6 literal takes a port only in brackets, and brackets hold only IPv6. Refused shapes include a second port, an empty label, a name whose last label is a number, and a zoned IPv6 address. A browser takes `web.1`, `127.0.0.001` or `a.0x1f` for an IPv4 address, and HTTP clients read `0177.0.0.1` differently.

The lowercasing stops at ASCII on purpose. `strings.ToLower` maps U+212A and U+0130 to `k` and `i`, which would let a non-ASCII name canonicalize onto an allowlisted ASCII one. Configure a non-ASCII name as its Punycode A-label, because matching is byte-exact.

A request's `Host` is held to the URI authority grammar, which is stricter than an entry: an IPv6 address must be in brackets, so a bare `2001:db8::1` in `Host` is malformed and refused, while an entry may be written either way.

Matching is exact and purely textual. There is no name resolution, because resolving would reopen the race the check closes. `X-Forwarded-Host` is ignored, because a client controls it. A malformed `Host` is rejected rather than repaired, because a repair would map distinct wire values onto allowlisted entries.

Every policy `ParseHostSetting` returns checks, whatever its entries. A nil or all-blank list admits no name, so it answers only what its options admit, such as an IP literal or `localhost` with `WithDirectHosts`. Only a nil `*HostPolicy` lets every request pass.

On the [two-port listener](listener.md), the product ports' policy comes from `NewAuthorities`: it admits every host the authority list names and, by themselves, every IP literal and `localhost`, as `WithDirectHosts` does, and no option turns that off. The product gates still refuse a zoned IPv6 `Host`.

### The loopback exemption

`WithLoopbackExempt(true)` keeps a container healthcheck or an in-container client working under an allowlist meant for browsers. It admits a request when the socket peer and the `Host` are both loopback, the rule of `LoopbackRequest`. A rebinding attack cannot reach it, because the attack's `Host` is the attacker's name.

A service bound to one address that is not loopback, such as `192.0.2.10:9190`, is probed at that address. List the address, or its own healthcheck gets 403. An IPv6 address with a zone cannot be listed, so use `WithDirectHosts` for such a bind. The peer alone does not show that the caller is local: rootless Podman can hand on the visitors of a published port under the container's own address.

Behind a PROXY-protocol wrapper that reports the header's addresses, the peer is a value the proxy wrote, so do not use the exemption or `LoopbackOnly` there. `false` means the same as leaving the option out, and options resolve last-wins, so you can pass a computed flag without branching.

### Direct hosts

`WithDirectHosts(true)` admits any request whose `Host`, with the port cut, is an IP address or the name `localhost`, beside the names you list. These are the names a client uses to reach the service directly rather than by a configured name.

That keeps a service reachable by address, such as `http://192.0.2.10:8080` from the LAN, or as `http://localhost:8080` from its own host, without an entry. The option adds no entry, so `Size()` counts only the names you list. It reads:

- an IPv4 address, in any form `CanonicalHost` accepts, such as `192.0.2.10:8080` or `192.0.2.10.`
- an IPv6 address in brackets, such as `[2001:db8::10]:8080`
- an IPv6 address in brackets with a zone, such as `[fe80::1%eth0]:8080`, as Go's `net/netip` parses one. The zone is any non-empty text after `%`, so `%25eth0` reads as the zone `25eth0`.
- the name `localhost`, in any case and with a trailing dot or a port as `CanonicalHost` reads it, such as `LOCALHOST.:8080`

Brackets around an IPv4 address, a zone outside brackets, a bad port and an IPv4 address with leading zeros are refused, as is every other name, `localhost.example` included. It is safe because a DNS rebinding attack needs the attacker's name in `Host`: the victim's browser sends the name of the page it loaded, and neither an address nor `localhost` names a domain the attacker controls. The option admits every IP literal, not only the addresses this process listens on, and the unspecified `0.0.0.0` and `[::]` too, so an app that builds a URL from `Host`, such as a link in a reset email, must not take the host from `Host` with the option on. A page on another site can still make the browser send a simple request, such as a form `POST`, to the service by address, and the option admits it, so keep `CrossOrigin` or the app's own CSRF check on every write. `false` means the same as leaving the option out, and options resolve last-wins.

## Cross-origin writes

`CrossOrigin(next, errs, cfg)` serves `next` and refuses a cookie-authenticated write, or with `EveryWrite` any write, that does not prove it came from your app's own origin. It looks at a request that opens a WebSocket in the same way. A refused request gets 403 with the code `cross_origin_refused` through `errs`, nil being `WriteError`.

On the [two-port listener](listener.md) the gates mount it for you, from the authority list and `GateConfig.CredentialNames`, so an app there calls it on no product port. The rest of this section describes the check they mount.

```go
api := httpserver.CrossOrigin(apiMux, nil, httpserver.CrossOriginConfig{
	Origins:           func() []string { return []string{"https://app.example.com"} },
	CredentialCookies: []string{"session"},
})
```

It checks a WebSocket that names an `Origin`, as every browser does. A browser lets the page read what comes over a WebSocket, so an app without a sign-in needs this too. It checks any other request, a WebSocket without an `Origin` included, only when both of these hold:

- its method is anything but `GET`, `HEAD`, `OPTIONS` or `TRACE`, or it opens a WebSocket, which it says with `Upgrade: websocket`
- `EveryWrite` is true, or it carries a cookie that `CredentialCookies` names. The name matches in any ASCII case on every `Cookie` line as sent, split at `;` and at `,`, so a line that the net/http cookie parser drops still counts, as does a line an intermediary folded with a comma.

A checked request passes in one of these cases:

- it has one `Sec-Fetch-Site`, and its value is `same-origin`
- it has no `Sec-Fetch-Site` and one `Origin`, equal to an entry of `Origins()` by scheme, host and port. Hosts compare ignoring ASCII case, IPv6 addresses by value, and a missing port is the scheme's default, so `https://APP.example.com:443` equals `https://app.example.com`.
- it is a write with no `Sec-Fetch-Site` and one `Origin`, equal in the same way to the request's own origin, and `Hosts` lists the request's `Host`. The request's own origin is `https` when the request arrived over TLS and `http` otherwise, with the host and port of `Host`.
- it opens a WebSocket, has no `Sec-Fetch-Site` and one `Origin` with the host and port of `Host`. If `Host` has no port and an entry of `Origins()` names that host, only the entries decide, because a proxy may have left the port out. Chromium names the page of a WebSocket in `Origin` alone. The scheme counts only where it is known: a page on `http` is refused when the request arrived over TLS or a gate counts it as HTTPS. So a WebSocket passes behind a proxy that ends TLS without any setting, as long as the proxy passes `Host` on with its port. In nginx that is `$http_host`, since `$host` leaves the port out. A page whose name somebody pointed at your server passes this too, so keep the Host allowlist in front.
- it has neither `Sec-Fetch-Site` nor `Origin`, and carries a key as `Authorization: Bearer`. No page can make a browser send that. A page cannot attach such a key to a request to another site without asking first, and a browser that asks names the page's `Origin`. HTTP Basic does not count, since a browser sends it again by itself. A proxy that adds a key of its own to a browser's requests has to pass both headers on, which proxies do unless told otherwise. Without them such a request looks like a program's.

Every other checked request is refused. For a WebSocket one Warn line, `httpserver.websocket.refused`, says under `reason` what did not fit, such as `the page has another port`, because the page learns nothing of the answer. Beside it stand the `host` the request came with, when it can be read, `remote` and `request_id`, and `detail` where a setting can help. It shows no other header of the request, but `request_id` can be one that the client sent. The line goes to the logger of `Hosts`, or to `slog.Default()`. The refusal covers `same-site`, `cross-site` and `none`, a write's `Origin` on another scheme such as `http://app.example.com`, and a request with neither header and no such key. An `Origin` with a path beyond one closing slash, a query, a fragment, user information or a percent-escape is refused too, since a browser never sends one.

`CrossOrigin` calls `Origins` on each request it checks by `Origin`, from concurrent requests, so a changed setting applies from the next request. Make the function safe for concurrent use, for example by reading the setting under a lock or from an atomic value. Each entry is `http://` or `https://` with a host and an optional port, and one slash may close it. An entry in another form matches nothing.

A browser sends `Sec-Fetch-Site` only to an `https` address or to a loopback address such as localhost or 127.0.0.1. A write to an app reached over plain HTTP, such as `http://192.0.2.10:8080` on a LAN, and without a key of its own, therefore passes only by `Origin`, through `Origins()` or `Hosts`. With both left nil, every such write is refused.

`Hosts` is your app's host allowlist, the `HostPolicy` from `ParseHostSetting` that its Host check uses. With it, a write whose `Origin` is the request's own origin passes when the request's `Host` is on the list, or is an IP address or `localhost` and the policy was built with `WithDirectHosts`. `WithLoopbackExempt` does not apply here, because it admits by the connection's peer and not by a name you listed. The list is what refuses DNS rebinding: an attacker's page whose name now points at your server sends that name in both `Host` and `Origin`, so they match and only the list tells the request apart. A nil `Hosts` admits no write by its own origin. Behind a proxy that ends TLS the request's own origin reads `http` and never matches, so such an app relies on `Sec-Fetch-Site`, which current browsers send to an `https` address; to admit a browser without it, such as Safari before 16.4, list the `https` origin in `Origins`.

With `EveryWrite` false, a write with no credential cookie passes, whatever its fetch headers say. That covers a key in a header, `Authorization`, a client certificate, and another app's cookie on a shared host name.

Set `EveryWrite` when a browser can prove who it is without a cookie. A browser sends HTTP Basic credentials it has cached, and a TLS client certificate, on a request that another site's page starts. A server that trusts its network, such as one bound only to the LAN, is reached from any page the browser on that network loads. With `EveryWrite` true, every write must prove its origin as above, cookie or not, so a script or command-line client that writes to the app sends a bearer key, or an `Origin` that passes. `CredentialCookies` may then be empty, and no request is matched against it. An app served over plain HTTP on a LAN sets `EveryWrite` and passes its host allowlist as `Hosts`, or lists in `Origins` every address the browser uses for it:

```go
api := httpserver.CrossOrigin(apiMux, nil, httpserver.CrossOriginConfig{
	Hosts:      hostPolicy, // the *HostPolicy whose Middleware runs outside
	EveryWrite: true,
})
```

`CrossOrigin` panics when `CredentialCookies` is empty and `EveryWrite` is false, or when the list holds a name that is not an HTTP token. It copies the list, so a later change to your slice does not reach it.

Wrap every route that changes state in it, and every route that opens a WebSocket. A page on any site can open one to your app, and the browser sends your cookie along. It checks no other `GET`, so a route that changes state on one needs a check of its own. An `SPA` handler answers only `GET` and `HEAD`, and refuses any other method itself, so it needs no guard. Wrapping a whole app root that includes `SPA` would answer a checked cross-site `POST` there with no Content-Security-Policy. The cross-site `POST` that `httpservertest.CheckSPA` sends carries no cookie, so with `EveryWrite` false the check does not catch that wrapping. Put the Host allowlist outside it.

## Loopback-only endpoints

`LoopbackOnly(opts...)` admits a request only when `LoopbackRequest` passes and `ProxiedRequest` finds no forwarding header. Every other request is answered 403 with the standard error envelope and the code `loopback_only`. `WithLoopbackError(code, msg)` sets your own code and message, and `WithLoopbackResponder(fn)` renders the refusal yourself, for an envelope your clients already depend on or a refusal you want to log, as the matching options do for `RateLimiter`.

`LoopbackRequest(r)` reports whether a request came over loopback: the socket peer and the `Host` are both loopback. Either check failing refuses. It reads `r.RemoteAddr` and `r.Host` and nothing else, so forwarded headers never admit or refuse a request. A caller that arrives under the container's own address is refused, because rootless Podman can hand on strangers under it. The `Host` check accepts every spelling `CanonicalHost` collapses: `localhost` in any case, `127.0.0.0/8` and `::1`, with an optional port or trailing dot.

`ProxiedRequest(h)` reports whether the headers show that a proxy forwarded the request or a browser sent it. The set is the headers of `ForwardingSeen`, empty ones too, and `Sec-Fetch-Site` and `Origin` with a value. A missing header proves nothing. Use it directly when your app has its own admission chain and cannot take the middleware whole.

### Why the middleware also checks forwarding headers

A normal in-container command-line client sends none of those headers. Their presence points to a browser or a proxy, so `LoopbackOnly` refuses the request. Host networking or a shared network namespace puts a reverse proxy on the server's own network stack. Both nginx and Apache then rewrite `Host` to their upstream address by default. When that is loopback it passes the `Host` check, and the proxy itself passes the peer check. Apache also adds `X-Forwarded-For` by default, so the header check refuses it. nginx adds no forwarding header by default, so only a browser's `Origin` or `Sec-Fetch-Site` tells its requests apart.

The check has a limit. It admits a proxy that dials the app over loopback and sends none of these headers, because nothing then tells it apart from an in-container caller. That can be nginx on the same host with its defaults, for any client that is not a browser, a sidecar in the same Kubernetes pod, or a container runtime that relays a published port over loopback. Only authentication closes that gap.

This is a different question from `HostPolicy`. The allowlist asks whether the `Host` is one the operator named, so it admits a remote client sending `Host: localhost` when the operator lists that name. `LoopbackOnly` asks whether the request came from inside.

## Forwarders in front of the host

A container runtime, a tunnel or a router can relay a remote client under its own address, which is often private. Docker's bridge gateway, rootless Podman's slirp4netns address and the Swarm routing mesh's ingress addresses all do this. So a direct private peer is not proof of a local client. Ask `ForwarderCheck` before you trust one more, for example before a first-run setup asks no token of a local client.

`NewForwarderCheck(opts...)` returns a check, and `IsForwarder(peer)` reports that the peer is one of these forwarders when it is:

- a gateway of any route
- an address of a non-loopback interface
- inside the connected subnet of an interface that carries no default route of the peer's family.

The check reads Linux's `/proc/net/route` and `/proc/net/ipv6_route` and the host's interfaces on every call, so a network connected after start counts. A missing IPv6 route file reads as no IPv6 routes. Any other failed read, as on a host without these files, answers true, so the caller fails closed and logs one Warn line per source, `httpserver.forwarder.read_failed`. Its `reason` is the operating system's own, `malformed` for a route table that does not parse, or `other`. An invalid address and a nil check also answer true. The peer's zone is dropped, and an IPv4-mapped address compares as IPv4.

- `WithRouteFiles(ipv4, ipv6)` reads the route tables from other paths, in the same formats.
- `WithInterfaceAddrs(read)` replaces the read of the interfaces, each an `InterfaceAddrs` of name, prefixes and loopback flag.
- `WithForwarderLogger(logger)` sends the Warn line to `logger`. Nil, the default, means `slog.Default()` as it is when the warning is logged.

## Bind classification

`ClassifyBind(addr)` classifies a configured listen address, given as `host:port`, by exposure. Use it at startup to warn when an unauthenticated service listens beyond loopback.

| Class | Covers |
| --- | --- |
| `BindLoopback` | Loopback IP literals, and `localhost` under an ASCII case fold. `LOCALHOST` matches, a non-ASCII lookalike does not |
| `BindExposed` | Wildcard binds, routable IPs and every other hostname. No name is resolved, so an unresolvable name is exposed |
| `BindInvalid` | Not `host:port`. It is the zero value, so an uninitialized class never reads as safe |

`ClassifyBindHost(host)` classifies a bare host with no port and never returns `BindInvalid`. It is the fallback for a bind value that has no port. `BindClass.String()` returns `invalid`, `loopback` or `exposed` for a log attribute.

`ExposedBind(addr)` is the answer for the warning. It takes a `host:port` or a host alone, and what it cannot read counts as exposed, because a warning too many is better than an open door nobody hears of:

```go
if password == "" && httpserver.ExposedBind(addr) {
	slog.Warn("anybody who reaches LISTEN_ADDR can use this service, since no password is set")
}
```

Let the warning name the setting and not its value.

## One static credential

`NewStaticTokenVerifier(configured)` builds a verifier once, at startup, from the single operator-configured secret that guards an endpoint, a [`masked.Secret`](../../core/masked/README.md). That can be an API key, a bearer token, or a basic-auth user or password. `Verify(presented)` reports a match in constant time and is safe for concurrent use.

The configured secret is hashed with SHA-256 once, at construction. `Verify` hashes the presented value and compares the two fixed-length digests with `subtle.ConstantTimeCompare`. So no call's timing varies with the secret's length or content.

An empty configured secret fails closed. `Verify` then returns false for every value, the empty string included. Otherwise `sha256("")` would equal `sha256("")`, and an unset secret would admit a client presenting nothing. Treat an empty configured value as "auth not configured", never as "no credential required".

This checks one shared secret, not user identities. Per-user credentials, password hashing and sessions belong to the [access](https://github.com/cplieger/access) library.

## Several static credentials

`NewTokenSet(tokens)` builds a `TokenSet` from the `masked.Secret` values your operator configures, one per caller, for an endpoint where each caller holds its own. `Match(presented)` reports the index in `tokens` of the secret that matched, so your app can tell which caller it is, and is safe for concurrent use.

Each secret is hashed with SHA-256 once, at construction. `Match` hashes the presented value once and compares it with every kept digest, with no early exit, so the time taken depends only on how many secrets the set holds. A presented value longer than `MaxTokenBytes` (512) answers no match without being hashed. The zero `TokenSet` matches nothing.

`NewTokenSet` never fails. A credential list only restricts who gets in, so a bad entry is dropped and refuses only the caller who holds it, and the set keeps every other secret.

It drops an empty secret, one longer than `MaxTokenBytes`, one with whitespace at either edge, one [`textsafe.CheckFieldValue`](https://github.com/cplieger/go/tree/main/core/textsafe#check-a-key-before-you-send-it) refuses, and a repeat of an earlier secret, which would make the index ambiguous. The first of a repeated pair is kept. A secret with edge whitespace is dropped, never trimmed, because the client must send it byte for byte. A set left with no secret, an empty list included, refuses every value.

The second return, `TokenSetRefusals`, holds each dropped secret's zero-based index in `Positions`, ascending, and the instant the call ran in `Since`, in UTC to the second. It never holds a secret. Report it at start, as a condition naming each position or, in an app with no API, one Warn line naming the setting and the positions, and keep serving.

## The 401 challenge

A `401` must carry at least one `WWW-Authenticate` challenge (RFC 9110 section 11.6.1). `SetChallenge(h, c, more...)` replaces `h`'s `WWW-Authenticate` field with one line per challenge, in order, and sets nothing else, so the status and body stay yours:

```go
httpserver.SetChallenge(w.Header(), textsafe.Challenge{
    Scheme: "Bearer",
    Params: []textsafe.AuthParam{{Name: "realm", Value: "myapp"}},
})
```

That writes `Bearer realm="myapp"`. Each parameter's value is written as a quoted-string, with `"` and `\` escaped. A scheme or parameter name that is not an HTTP token, or a value no quoted-string can carry, panics, since those come from your program. Check a value taken from configuration with `textsafe.CheckFieldValue` first.

## Failed-authentication limits

`FailureLimiter` throttles clients that keep failing to authenticate. Use it in a handler that must check a credential before it can answer anything, such as a webhook endpoint. It counts per client and across clients, and a request it throttles never moves its counts.

`NewFailureLimiter(limits)` checks a `FailureLimits` and returns a limiter, or an error naming the first field out of range:

| Field | Meaning |
| --- | --- |
| `PerKey`, `PerKeyWindow` | Failures one client key may make per window before it is throttled. Both must be positive |
| `Global`, `GlobalWindow` | Failures every key together may make per window before keys that are not exempt are throttled. Both zero turns the global window off |
| `MaxKeys` | How many keys' failures are held. Charging a new key past it forgets the least recently charged one, a throttled one too. With the global window off, a client with more addresses than that is never throttled |
| `TrustPerGroup`, `TrustWindow` | How many keys one group trusts at once, and how long a mark lasts. Needed with the global window alone |
| `IPv6Prefix` | Leading bits of a public IPv6 address that make its key, 1 to 128. Zero means 64, one subnet |
| `Now` | The clock. Nil means `time.Now`, and a test passes a fake one |

Call `Decide(client, failure)` once per request, before you write anything. It answers whether the client is throttled, and for how long, from the state before this request. A throttled answer changes nothing, so a flood of throttled requests can neither fill a window nor push a key out of the held set. Answer a throttled request the same way whatever it presented. When the answer is not throttled and `failure` is true, the failure is charged to the client's key and to the global window. Asking once per request under the limiter's lock is what keeps concurrent requests from passing a full window together.

A key is a client address: an IPv4 address whole, and a public IPv6 address masked to `IPv6Prefix` bits. A private or link-local IPv6 address is a key of its own, because the containers of one Docker network share a `/64`, and one of them with a wrong key must not use up the window of the others. An IPv4 address behind NAT64 (`64:ff9b::/96`) is one too. A host in a private network can take a new address for each guess, so only `Global` limits it. Keep `Global` on where such a host is a danger to you. Every invalid address shares one key.

After a request that was not throttled succeeds, call `MarkGood(group, client)` with a group name taken from your configuration, never from the request. While its mark lasts and its own window holds no failure, a marked key is exempt from the global window. So a spray of failures across many addresses cannot lock out a caller that recently succeeded. Each group holds at most `TrustPerGroup` keys and replaces its own oldest mark, never another group's.

For a route guarded by one key or token, `Middleware(client, credential, errs)` asks `Decide` in front of your handler:

```go
keys := httpserver.NewStaticTokenVerifier(apiKey)

limiter, err := httpserver.NewFailureLimiter(httpserver.FailureLimits{
    PerKey: 10, PerKeyWindow: time.Minute, MaxKeys: 4096,
})
if err != nil {
    return err
}

limit := limiter.Middleware(
    func(r *http.Request) netip.Addr { return httpserver.ResolveClient(r, proxies...).IP },
    func(r *http.Request) (presented, valid bool) {
        key := r.Header.Get("X-Api-Key")
        return key != "", keys.Verify(key)
    },
    nil,
)

mux.Handle("/api/", limit(requireKey(keys, api)))
```

Read the credential in the same way as the handler behind it, here `requireKey`. If the two look in different places, a request can carry a key that the limiter does not see. `credential` also runs for a throttled client, so compare in constant time, as `StaticTokenVerifier` does.

Clients that share an address share a window, and a full one refuses all of them, with the right key too. Behind a proxy, list every proxy on the way in `proxies` and make sure it sends `X-Forwarded-For`. If either is missing, every client counts as the proxy, and one stranger's wrong keys hold up everybody. A key in the query string has the same weakness: any page open in your user's browser can send wrong ones from their address.

A throttled client gets 429 with the code `too_many_auth_failures` and a `Retry-After`, through `errs`, nil being `WriteError`. The answer is the same for a valid credential as for a wrong one, so a guesser cannot tell when a guess was right. Keep it so in your own `errs`, and leave the `Retry-After` it finds set. A nil `client` or `credential` panics when the middleware is built.

A request that presents no credential passes to your handler and is never counted, so a health check or a browser's first request from the same address holds nobody up. Answer `presented` false as well for a route that never checks the credential. A route that checks it and answers false lets a guesser go on there. All clients share a `RateLimiter`'s bucket, so cap requests without a credential with one only where every real client always sends a key.

Mount it behind your `Host` check and outside `Logging`, so the order is `HostPolicy.Middleware`, this limiter, `Logging`. A page that points a name of its own at your server can send wrong keys from the browser of whoever opened it. Behind the `Host` check none of them counts, and the check writes a line of its own for each request it refuses. On a route below the gates of `OpenPorts` the order is right already.

In front of `Logging` the `Host` check has no request id yet. Its line `httpserver.host.refused` then names the host and the client, and the 403 carries an id that stands in no line. Where you have to find a refused request by its id, put `Logging` first, then the `Host` check, then the limiter. A throttled client then has a line in the access log for each request.

With the limiter outside `Logging` a throttled client stays out of the access log. The middleware does not call `MarkGood`, so with a global window your handler calls that itself.

The limiter keeps its state in memory, so it resets at a restart and replicas do not share it. It logs nothing and returns no error after construction, so a group name never leaves it.
