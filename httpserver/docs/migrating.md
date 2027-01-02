# Upgrading

This page lists, newest first, what each breaking change of httpserver changed and the edits a consumer makes for it. To find the steps between your pin and the new one, run `git diff httpserver/<your version>..httpserver/<new version> -- httpserver/docs/migrating.md` in a clone of cplieger/go, such as `git diff httpserver/v3.0.0-dev.39..httpserver/v3.0.0-dev.42 -- httpserver/docs/migrating.md`, and do the edits it adds oldest first. The move from v1 is the README's [Moving from v1](../README.md#moving-from-v1) list.

## The path of a request's line is its route

`path` in `httpserver.request.answered` was the address as it was sent, and a key in it stood in the log. Where a route answers, it is that route now: a number stands in it, and any other value reads as the part's name, such as `/hooks/{key}`. An address that no route answers is as before.

1. Go through the routes of your app that have a part such as `{name}`. For each value that somebody looks for in the log, and that is no key, add `WithPathValue("name", known)` to the options of `Logging`, or to `Site.Log`. `known` says whether your app has such a value, from memory. In a part that you name it decides about numbers too, and in a `{name...}` about all the rest of the address.
2. If a test or a log query looks for a value that you do not name, let it look for the route.
3. A `WithPathFunc` that hid keys can go where every request reaches the mux with its route. [The route in the path](access-logging.md#the-route-in-the-path) lists when a path is still recorded as it was sent. Where that must not happen, use `WithTemplatePathsUnder`.

## The message of a log line is a name

Each message was a sentence, or began with one. It is a name now, and what the sentence said beyond the name stands in the field `detail`. If a test, an alert or a log query of yours looks for an old message, look for the name. A test that wants an old message to be absent passes without proving anything, so change it too.

| Old message | Name |
| --- | --- |
| `httpserver: json encode failed after status committed` | `httpserver.answer.encode_failed` |
| `httpserver: TLS serving certificate re-issue failed` | `httpserver.certificate.renew_failed` |
| `httpserver: TLS serving certificate re-issue recovered` | `httpserver.certificate.renew_recovered` |
| `httpserver: TLS serving certificate re-issued` | `httpserver.certificate.renewed` |
| `httpserver: TLS serving certificate file not written` | `httpserver.certificate.write_failed` |
| `httpserver: TLS serving certificate file written again` | `httpserver.certificate.write_recovered` |
| `httpserver: client_ip resolver failed` | `httpserver.client_ip.panicked` |
| `httpserver: malformed error code replaced in the error envelope; a code is a machine token [a-z0-9_], and a sentence belongs in the message` | `httpserver.error_code.malformed` |
| `httpserver: recover responder failed` | `httpserver.error_responder.panicked` |
| `httpserver: forwarder check could not read the host's network, so every peer counts as a forwarder` | `httpserver.forwarder.read_failed` |
| `httpserver: recovered from panic` | `httpserver.handler.panicked` |
| `httpserver: host not allowed` | `httpserver.host.refused` |
| `httpserver: HSTS preload directive dropped from the header` | `httpserver.hsts.preload_dropped` |
| `httpserver: a key file found after a commit write was not confirmed moved aside` | `httpserver.key_file.move_unconfirmed` |
| `httpserver: a key file found after a commit write was moved aside` | `httpserver.key_file.moved_aside` |
| `httpserver: a key file write reported an error after it took effect` | `httpserver.key_file.write_unclear` |
| `httpserver: others can reach the folder of the certificate keys` | `httpserver.key_folder.reachable` |
| `httpserver: log level hook failed` | `httpserver.log_level.panicked` |
| `httpserver: metric hook failed` | `httpserver.metric_hook.panicked` |
| `httpserver: dropped the ops host entries no Host can match; the Host check stays active` | `httpserver.ops_hosts.dropped` |
| `httpserver: the ops listener closed before it was served; the run context has ended` | `httpserver.ops_listener.unserved` |
| `httpserver: ops requests still in flight at the end of the ops listener's grace were cut off` | `httpserver.ops_requests.cut` |
| `httpserver: the certificate from outside cannot be used` | `httpserver.outside_certificate.failed` |
| `httpserver: everybody on this machine can read the key of the certificate from outside` | `httpserver.outside_certificate.reachable` |
| `httpserver: the certificate from outside can be used again` | `httpserver.outside_certificate.recovered` |
| `httpserver: a certificate from outside is in use` | `httpserver.outside_certificate.used` |
| `httpserver: panic hook failed` | `httpserver.panic_hook.panicked` |
| `httpserver: path transform failed` | `httpserver.path_transform.panicked` |
| `httpserver: the default gateway or an address of this host is trusted as a proxy, so whoever reaches the app through a published port may be able to name any client` | `httpserver.proxy.gateway_trusted` |
| `httpserver: a whole network is trusted as a proxy, so every machine in it can name any client` | `httpserver.proxy.network_trusted` |
| `http` | `httpserver.request.answered` |
| `httpserver: TLS root activated` | `httpserver.root.activated` |
| `httpserver: TLS root entered its final window` | `httpserver.root.ending` |
| `httpserver: a copy of the live root left as the candidate root file could not be removed` | `httpserver.root.remove_failed` |
| `httpserver: TLS root staged` | `httpserver.root.staged` |
| `httpserver: the host's routes and addresses cannot be read, so no trusted network counts until they can` | `httpserver.routes.read_failed` |
| `httpserver: route watch lost, so no trusted network counts until it reopens` | `httpserver.routes.watch_lost` |
| `httpserver: route watch reopened and the routes re-read` | `httpserver.routes.watch_recovered` |
| `httpserver: the web UI is not built, so every page answers ui_unbuilt; build it with go generate ./...` | `httpserver.web_ui.unbuilt` |
| `httpserver: WebSocket not allowed` | `httpserver.websocket.refused` |
| `imagecache: fetch failed` | `imagecache.fetch.failed` |
| `imagecache: Fetch panicked` | `imagecache.fetch.panicked` |
| `imagecache: fetch not started` | `imagecache.fetch.unstarted` |
| `imagecache: cache file unreadable` | `imagecache.file.damaged` |
| `imagecache: cache file not read` | `imagecache.file.load_failed` |
| `imagecache: open failed` | `imagecache.file.open_failed` |
| `imagecache: read failed` | `imagecache.file.read_failed` |
| `imagecache: write failed` | `imagecache.file.write_failed` |
| `imagecache: cache files it cannot keep` | `imagecache.files.refused` |
| `imagecache: remove failed` | `imagecache.files.remove_failed` |
| `imagecache: image dropped` | `imagecache.image.dropped` |
| `imagecache: image larger than MaxBytes not kept` | `imagecache.image.too_large` |
| `imagecache: key part over 128 bytes` | `imagecache.key.too_long` |
| `imagecache: stale temps not removed` | `imagecache.temps.remove_failed` |

The field `fix` of three lines is `detail`.

## A stop before the ops port is served is logged at Info

The line `httpserver: the ops listener closed before it was served; the run context has ended` was a warning. A requested stop is no fault, so it is at Info now.

1. If an alert or a log query waits for that line at Warn, take the line at Info.

## A WebSocket has to prove where it comes from

`CrossOrigin`, and with it the gates, look at a request that opens a WebSocket as at a write. A page on another site could open one to your app, the browser sent the cookie along, and the page could read what came back. So a WebSocket that names its page in `Origin` is checked without a cookie too, and by a gate whose `CredentialNames` are empty.

1. If your app has no gate, put the route that opens the WebSocket inside `CrossOrigin`. It is a `GET`, so it may stand outside today. A gate looks at every route by itself.
2. Let each proxy in front of your app pass `Host` on as the browser sent it, with its port. In nginx that is `proxy_set_header Host $http_host;`, since `$host` leaves the port out. If a proxy cannot do that, list each address people type, with its port: in `Origins`, or with a gate in its `Authorities`. The name the proxy sends in `Host` has to pass your Host check as before.
3. Let a program that opens a WebSocket with a cookie send your app's address in `Origin`, or `Authorization: Bearer` in place of the cookie. With `EveryWrite` a program without a cookie needs one of the two as well. If a program names an `Origin`, let it be your app's address.
4. A check of the `Origin` that your WebSocket library makes can stay. It is no longer the only one.

`ResolveClient` also reads `X-Forwarded-Proto: wss` from a trusted proxy as HTTPS. Traefik sends it for a WebSocket.

## FailureLimiter takes the place of FailedAuthRateLimit

`FailedAuthRateLimit` is gone. `FailureLimiter` and its `Middleware` ask before your handler checks a credential, and count each client by itself.

1. Build one limiter when your program starts and put `limiter.Middleware(client, credential, errs)` where `FailedAuthRateLimit(when, msg)` stood. [Failed-authentication limits](trust-checks.md#failed-authentication-limits) has the whole example. `client` answers the address to count by. `credential` takes over what `when` did: it answers whether the request presents a key, and whether the key is right. If `when` was nil, your own check stood in front: put the new middleware in front of that check, or the right key never meets it.
2. Behind a proxy, give `ResolveClient` every proxy on the way in, and make sure that each one sends `X-Forwarded-For` on with the address it saw ([Client IP](trust-checks.md#client-ip)). Otherwise all clients count as one.
3. Pass what you gave to `WithRateLimitResponder` as `errs`. The code stays `too_many_auth_failures`, and the message is `too many failed authentication attempts`. If you set words or a code of your own with `msg` or `WithRateLimitError`, put them into your `errs`, and keep the status 429 and the `Retry-After` it finds.
4. In your tests, expect 429 for the right key too while the client is held. A client that failed ten times waits until its oldest failure is a minute old, where one more try came free every six seconds. A request without a key is never counted and goes on to your handler.

## What may stand in a header is textsafe's

`CheckFieldValue`, `FieldValueError`, the four `ErrField` reasons, `Challenge` and `AuthParam` are gone from httpserver. textsafe has them under the same names, so a client can use them without a server library. `SetChallenge` stays and takes `textsafe.Challenge`.

1. Replace `httpserver.` by `textsafe.` in front of those names. An error's text begins with `textsafe:`.

## The warning about the folder of the certificate keys has new words

`OpenCerts` writes `httpserver: others can reach the folder of the certificate keys` where filesafe wrote `filesafe: private directory is not shown owner-only`. The level, the logger and the `reach` attribute are the same.

1. If a log query or an alert looks for the old words, look for the new ones.

## A request body is read by the rules of encoding/json/v2

`DecodeJSONInto` and `DecodeBody` decode with the new `jsonx.Unmarshal`. The reasons keep their names.

1. **A member counts as it is written.** `{"Name":"x"}` is an unknown member for a field tagged `name`, where it filled the field before. Search your page and your scripts for bodies they write by hand. A generated client sends the right names already. In a map and in a part you keep as `json.RawMessage`, `A` and `a` are two names now. If you read such a part again with the old `encoding/json`, which puts both into one field, move that read to `encoding/json/v2`.
2. Look through the structs you decode into for what is refused now: a `time.Duration`, the option `,string` on a text or a bool, base64 with line breaks in it, and an array of another length. A tag on a field that is not exported, or two fields with one name, refuses every body, an empty object too. [The rules](../../core/jsonx/docs/limits.md#rules) have the list. Decode one body into each struct in a test.
3. If you read a `*json.UnmarshalTypeError` out of a `DecodeValueRefused`, stop. `Unwrap` answers the error of a type's own decode method or what Go says of the value, and nothing where the JSON kind did not fit.
4. `Offset()` is the first byte of a refused value, of what crossed a bound or of a broken text. It was the byte after the first two, and the opening quote of the last. A value that a decode method refuses has a place now, too.
5. Take this version together with jsonx `v2.0.0-dev.3`. One does not build with an older version of the other. If your app uses httpwire, take `v1.0.0-dev.107` or later in the same step, and any other library of yours that calls jsonx in a version made for it.

## Refusals in your app's own form, and secrets as masked.Secret

1. `HostPolicy.Middleware` takes your `ErrorResponder`: `policy.Middleware(errs)`, or `policy.Middleware(nil)` for the standard envelope. Delete `WithHostResponder` and pass its function there.
2. `MethodNotAllowed(errs, allowed...)` returns a handler. Replace a handler of yours that called `MethodNotAllowed(w, r, ...)` with it, or call `.ServeHTTP(w, r)` on it. `RequireMethod` takes `errs` as its third argument, and `nil` keeps the standard envelope.
3. `NewStaticTokenVerifier` takes a `masked.Secret` and `NewTokenSet` a `[]masked.Secret`. Pass the value your configuration holds and delete the call to `Reveal`. Wrap a plain string with `masked.NewSecret`.
4. If you wrapped `http.ServeMux` to answer its 404 and 405 in your own form, use `MuxRefusals(mux, errs)`.
5. If you read `ClassifyBind` to warn about an open port, use `ExposedBind(addr)`. An address nobody can read counts as exposed.
6. `CrossOrigin` and the gates now pass a write that carries `Authorization: Bearer` and neither `Sec-Fetch-Site` nor `Origin`. Rewrite a test that expects such a write to be refused. If a proxy in front adds a key of its own to the requests of a signed-in browser, make sure that it passes `Sec-Fetch-Site` and `Origin` on, as proxies do unless told otherwise.

## A proxy that names itself is not believed further

A proxy that sees its visitor under its own address writes that address into `X-Forwarded-For`. This happens to one in a container under rootless Podman. What stands before that entry is the visitor's own text, and `ResolveClient` took it for the client. It now answers the proxy's address.

1. In a test that lets a trusted peer send its own address, such as `1.2.3.4, 10.0.0.1` from `10.0.0.1`, give the hop before it another address.
2. If your users run two proxies on one machine, tell them to let the two speak over loopback, such as `127.0.0.1`. When they speak over the machine's other address, every visitor now counts as the proxy.

## One reading of host names, paths and origins

httpserver now judges them with [urlform](../../core/urlform/README.md), as the other cplieger libraries do.

1. A host name whose label starts or ends with a hyphen, such as `sonarr-`, whose last label is a number, such as `web.1`, or that has more than 253 bytes is no host name any more. `CanonicalHost` answers `""` for it, a list entry is refused and named at start, and a request that sends it as `Host` gets 403. A browser reads the second kind as an IPv4 address. Tell your users to rename the service, or to reach it by its address.
2. An entry of `CrossOriginConfig.Origins` is an `http` or `https` origin. One with another scheme, such as `capacitor://localhost`, matches nothing any more. Write it as a browser sends it: no dot at the end of the host, no empty port and none with a leading zero, a name that step 1 accepts, and a non-ASCII name in punycode. Nothing names a wrong entry, and a page opened as `http://nas.lan.` can no longer save. One closing slash is accepted, so an app can drop its own trimming.

## Only a loopback caller is local

`LoopbackRequest`, `LoopbackOnly` and `WithLoopbackExempt` no longer admit a caller that arrives under the connection's own address with that address as its `Host`. Rootless Podman can hand on the visitors of a published port in this way. A stranger could then reach a loopback-only route, and an app whose host list is empty.

1. Call a loopback-only route from inside the container at `127.0.0.1`, `::1` or `localhost`. If your listener binds one address that is not loopback, bind loopback as well.
2. If your app binds one address that is not loopback and its healthcheck asks that address, tell your users to add the address to the host list. Without it, the healthcheck gets 403 with `host_not_allowed`. This does not concern the operations port, which answers every IP address.
3. Rewrite any test that expects a request from the listener's own address to pass.

## A trusted proxy can be a whole network

`NewTrustedProxies` now accepts a network, such as `172.18.0.0/16`, where it refused every entry that named more than one address. A network never covers the addresses under which Docker or Podman can hand on a stranger: the default gateways and the host's own. One of these is trusted when it is entered by itself. A refused entry no longer switches off the others. With no entry, no proxy is trusted, as before. [Trusted proxies](listener.md#trusted-proxies) has the rules.

`ParseCIDRs` is gone, because it does not know the host and would take a network with those addresses in it.

1. Replace `ParseCIDRs(entries)` with `NewTrustedProxies(ctx, entries, logger)`. It returns the positions it refused, counted from zero as before. Where you passed the prefixes, pass `trusted.Live()...`, read anew for each request, and give the access log `WithClientIPFunc` instead of `WithClientIP`. The set ends with `ctx`.
2. Change the text of your setting. It can say: "The address of your proxy, or its network, such as 172.18.0.0/16. Every machine in that network can claim to be any visitor. Leave it empty if you have no proxy." Remove a sentence that forbids a network or the gateway. Tell your operators to look through the setting before they update: a network that was refused until now counts from this version on.
3. Rewrite any test that expects a refusal for a network or a gateway, or an empty `Live()` beside a refused entry. `proxy`, `0.0.0.0/0` and `::/64` are still refused.
4. If your app shows the conditions `trusted_proxies_refused` and `trusted_proxies_unverifiable` in its own words, say that only the refused entry, or only the networks, count for nothing now.
5. Where your app asks whether a caller is direct, for example before the first account exists, refuse a request with `ForwardingSeen`. Every header a proxy writes sets it, an empty one too, where `UntrustedForwarding` misses `X-Forwarded-Proto`, `Via` and an empty header. It proves nothing when it is false, so keep asking `ForwarderCheck` or for a token.
6. If you decide something by `PeerTrusted` alone, look at `ForwardingSeen` too: in a trusted network the proxy's neighbours are trusted peers that call for themselves.

`LoopbackOnly` and `ProxiedRequest` use the same list of headers, so they now also refuse a request with an empty forwarding header, any other `X-Forwarded-` header, `Via` or a client address header of a content delivery network. On the plain port, a client that arrives under one of the host's own addresses no longer reaches a surface. A client on the same host, such as a health check or another app with host networking, uses `127.0.0.1` or the HTTPS port.

## The ops listener answers IP addresses

The ops listener now answers every IP address and `localhost` with nothing in `OpsConfig.Hosts` or `OpsConfig.HostPolicy`. Before, it refused an address unless it was listed or the request came from the host itself, so a Kubernetes probe, which calls a pod by its address, got 403. A name still needs its entry ([The ops listener's host check](server.md#the-ops-listeners-host-check)). If your app relied on the old answer:

1. Rewrite any test that expects 403 `host_not_allowed` from the ops listener for an IP address. Use a name, such as `rebind.example`.
2. Remove the text that tells the operator to list an address for the ops listener. An entry that is there stays harmless. Keep it where the same setting also serves a product port.
3. If the port must stay closed to another machine, bind `Addr` to `127.0.0.1` or publish it on no other network. A `Host` check never did that, since a program sends any `Host` it likes.
4. Drop `WithDirectHosts(true)` and `WithLoopbackExempt(true)` from a policy that only `OpsConfig.HostPolicy` returns. They change nothing there.

## httpserver builds for Linux only

httpserver supports Linux only: its code and tests for other systems are gone, and CI builds and tests it on Linux only. Build and deploy it for Linux; a program that must build for another system keeps its current pin. A Linux build needs no change.

## The trust bundle's directory is opened once, at the start

`OpenCerts` opens the directory of `CertConfig.TrustBundleFile` once, and every bundle read and write of that store goes through it, where each write used to resolve the bundle's path. When the directory is absent, the start creates it through its parent, which it opens for reading. If your deployment does either of these:

1. If it replaces the bundle's directory, or points a link at its path elsewhere, while the app runs, restart the app after the change: the running store keeps the directory it opened.
2. If the bundle directory's parent gives the app write and search permission but not read, create the bundle's directory before the first start, owned by the app's user at 0755, or give the app read permission on the parent.

## CertConfig.Dir is read as filepath.Clean leaves it

`OpenCerts` now creates, opens and judges `CertConfig.Dir` as `filepath.Clean` leaves it. It used to create the cleaned path and open the path as given, and those two name different directories only when `Dir` holds `..` after a symbolic link: the store then used the directory the raw path reaches. A link, a FIFO or anything but a directory put at `Dir` while the store starts now fails the start. If your app set such a `Dir`:

1. Before you upgrade, find the directory that holds the `root.pem` your clients trust, and set `CertConfig.Dir` to it, written with no `..`. The start uses whatever it finds at the cleaned path: a root there, a refusal, or a new root that every client must trust again.

## Key files report who else can reach them

A key file's mode no longer refuses it in `OpenCerts`, `StageRoot` and `ActivateRoot`; it only counts in the file's reach. The exact-0600 gate is gone: a key file the process owns and can read is used at any mode, such as 0640 or 0400. One that others can reach, by its mode or an access-control entry, is logged at each read as a Warn `httpserver.file.reachable` with `file` and `reach`; the read-back after a write that reported an error logs none.

A key file another uid owns still fails. Its owner is checked after the file is opened and read whole, at most 64 KiB, so a failed open or read, or a larger file, fails first with its own error. When the process can read it, the failure underneath is filesafe's `*filesafe.NotOwnedError` instead of httpserver's own error. Its text names the owner's uid and the uid it wanted but no file, or says the owner could not be determined. Its `Owner`, `ExpectedUID` and `EUID` fields hold the file's owner, the uid checked and the process's own, and its `Name` method gives the file's path. When the process cannot read it, the failure is the open's, matching `fs.ErrPermission`. A key file that does not decode as a certificate and its key now has httpserver's own fixed error underneath instead of the `crypto/tls` one, which could quote the file's PEM labels.

Every line of the filesafe calls the store makes, such as the warning for a `CertConfig.Dir` others can reach, goes to `CertConfig.Logger`, and imagecache's to its `Options.Logger`, where they went to `slog.Default`. The directory is judged on the handle the store opens. Each trust bundle write asks for 0644 without dropping the access-control entries its directory passes on, the bundle is not written again for its mode, and its reach is not logged. If your app relied on the old behaviour:

1. If an alert or a test of yours keys on a start refused for a key file's mode, key it on `httpserver.file.reachable` instead, or drop it.
2. If you read an ownership refusal with `errors.As` into a type, read `*filesafe.NotOwnedError`. `errors.Is(err, filesafe.ErrNotOwned)` still matches.
3. On macOS and the BSDs, expect one `httpserver.file.reachable` line per key file read, the read-back excepted, and a filesafe warning per key file write: filesafe reads no access-control list there, so every reach is unproven.

## DecodeJSONInto names each refusal with DecodeRefusalError

`DecodeJSONInto` returns every refusal of a body that arrived whole as a `*DecodeRefusalError`, with a `Reason()` and a byte `Offset()`, instead of a mix of httpserver's and jsonx's errors. `ErrTrailingData` and `ErrUnknownField` are gone, and apart from an error the type's own decode method returned, no jsonx value matches the error any more. httpserver now decodes with `jsonx/v2`, and the refusal reads the same whichever jsonx major your own code pins. `*http.MaxBytesError`, `io.EOF` and a read error of the body are unchanged. If your code reads these errors:

1. Read the refusal with `errors.AsType[*httpserver.DecodeRefusalError](err)` and switch on `Reason()`. Keep a `default` arm.
2. Replace `errors.Is(err, httpserver.ErrTrailingData)` with `DecodeTrailingData`, and `errors.Is(err, httpserver.ErrUnknownField)` with `DecodeUnknownMember`.
3. Replace a jsonx value checked on this error with its reason: `jsonx.ErrInvalidUTF8` with `DecodeInvalidText`, `jsonx.ErrDuplicateKey` with `DecodeRepeatedMember`, `jsonx.ErrLimit` with `DecodeOverLimit`, `jsonx.ErrMalformed` with `DecodeMalformed`, `jsonx.ErrUnknownField` with `DecodeUnknownMember`, and `jsonx.ErrNoDestination` with `DecodeNoDestination`. These checks still compile and no longer match a refused document. A `*jsonx.LimitError` read from this error is now `DecodeOverLimit` with its `Offset()`, and the refusal names no bound `Kind` or `Limit`.
4. A value its Go type refuses is `DecodeValueRefused`. `errors.AsType[*json.UnmarshalTypeError](err)` and your own decode method's error still match through `Unwrap`. Its `Offset()` is the byte after the refused token where the decoder placed it, which for an object or an array is just after its opening bracket, and -1 otherwise.
5. If an answer or a test used the error's text, such as `ErrTrailingData.Error()`, write your own text for the reason. The new text is httpserver's fixed text for the reason, followed by the byte offset where there is one.

Because the two values are gone, a module that still names them no longer builds. A module whose dependency checks them, directly or through another module, takes this release with or after that dependency's own move, and the build holds it to that order.

## WithDirectHosts replaces WithIPLiteralHosts

`WithDirectHosts(true)` admits a `Host` that is an IP address, as `WithIPLiteralHosts(true)` did, and also the name `localhost`. These are the names a client uses to reach a listener directly rather than by a configured name, and the product ports' policy from `NewAuthorities` already admitted both. `WithIPLiteralHosts` is gone, and a policy that turned it on now admits `localhost` too. One edit:

1. Rename every `WithIPLiteralHosts(...)` call to `WithDirectHosts(...)`.

A `localhost` entry you list beside an option that is always on is now redundant, and you can drop it.

## OutagePage names each file by its setting and draws no command

The outage page goes to any browser before anyone signs in, so it no longer draws a file's path or the commands that recover it. `OutageFile.Name` is now `OutageFile.Setting`, which must be a setting name such as `ACCOUNTS_PATH` (an upper-case letter, then upper-case letters, digits or `_`). `OutageConfig.Commands` and the `OutageCommand` type are gone, and the closing line now sends the operator to the server log. A refusal names a file by its position, `outage file 2`, where it quoted the file. Edits:

1. Replace each `OutageFile{Name: "ACCOUNTS_PATH, /config/accounts.db", ...}` with `OutageFile{Setting: "ACCOUNTS_PATH", ...}`.
2. Remove `Commands`. In the log line that reports the failure which chose the outage page, log the setting, the file's path, its outage class and each recovery command with its note. Keep credentials and the raw error text out of that line.
3. If a test matched the old refusal text, such as `outage file "DATA_PATH" has class "corrupt"`, match `outage file 1 has no outage class` instead. A refusal quotes no value of yours, a refused `Style` included.

## CanonicalPaths judges the path as the request spells it

`CanonicalPaths`, and both gates with it, now answers 400 `non_canonical_path` to a path holding a byte Go would escape, such as `{`, `}`, `|`, `^`, a backtick, `"`, `<`, `>`, `#` or a non-ASCII byte, sent without percent-encoding. A raw `[` or `]` still passes. Go routes such a path rebuilt from its decoded form, so `/files/a%2Fb{` reached a route as `/files/a/b%7B`, past the encoded-slash refusal. The same bytes percent-encoded, such as `/files/a%7Bb`, still pass. Edits:

1. If a client of yours sends one of those bytes raw in a path, have it percent-encode the byte. Browsers encode most of them, but some leave `|` or `^` raw, so percent-encode those in the links your pages and your web manifest's shortcuts emit.
2. Regenerate any document rendered from `CodeSpecs`, such as an OpenAPI document. The `non_canonical_path` remediation now reads `Resend the path exactly as the API documents it, with no empty, "." or ".." segment, written or percent-encoded, no percent-encoded "/" or "\" inside a segment, and every byte but a letter, a digit and -._~!$&'()*+,;=:@ percent-encoded.`

## CrossOriginCovers tells a handler which writes the gate's cross-origin check covered

`CrossOriginCovers(r, names)` answers true when the gate that matched `r` ran it through a `CrossOrigin` check over every cookie in `names` and, when `names.EveryWrite` is set, over every write. `MatchedAuthority` says only that a gate matched: a gate whose `GateConfig.CredentialNames` has no cookie and no `EveryWrite` mounts no check, and one that leaves out a table's cookie does not check that cookie's writes. `WithTestAuthorityCovering(ctx, host, names)` is `WithTestAuthority` below a gate whose check covers `names`. This change needs no edit from an app that already builds each gate's `GateConfig.CredentialNames` from the `CredentialNames()` of every table it serves. Edits:

1. If a gate of yours serves a table whose cookie or `EveryWrite` its `GateConfig.CredentialNames` leaves out, merge the table's names into it, so the gate checks those writes and a library that reads `CrossOriginCovers` serves them.
2. If a test of yours marks a request with `WithTestAuthority` and the handler under it reads `CrossOriginCovers` for a cookie or `EveryWrite`, mark it with `WithTestAuthorityCovering` and the names the gate would cover instead. `WithTestAuthority` covers no cookie and no `EveryWrite`.

## A panic line's stack reads one frame per line

The `stack` field of every panic line, from `Recoverer`, its panic hook's and its responder's failures, the four `Logging` hooks and imagecache's `Fetch`, now reads one `function file:line` line per frame, such as `example.com/app.(*Store).Put store.go:42`, with no `runtime` frame. Each frame used to take a function line and a tab-indented `file:line` line. The shape comes from `slogx.PanicAttrs` in `github.com/cplieger/go/slogx` `v1.2.0-dev.6`, which httpserver now requires. Your build now selects that slogx, so every other `slogx.PanicAttrs` line in it, callgate's and your own included, takes the same shape. One edit:

1. If a log query, alert or test of yours reads the stack line by line, read the new shape. The raw `debug.Stack()` a `WithPanicHook` callback receives is unchanged.

## CanonicalPaths refuses an encoded slash or backslash inside a segment

`CanonicalPaths`, and both gates with it, also answers 400 `non_canonical_path` to a path with a segment that percent-decodes to a string holding `/` or `\`, such as `/files/a%2Fb`, `/files/a%2fb`, `/files/..%2F..%2Fx` or `/files/a%5Cb`. A path wildcard's value can no longer hold a separator the request did not send as a real `/`. A double-encoded `%252F` decodes once to `%2F` and still passes. Edits:

1. If a route of yours takes a value holding `/` or `\` in one segment, such as `@scope%2Fname` in `/{name}`, move that value. A `{rest...}` wildcard takes it with real slashes, and a query or body field takes it encoded. Ship the move to every client before you take this release.
2. If your clients could send such a path, say in your release note that it now answers 400 `non_canonical_path` where it reached a handler.
3. If you test the gates' answers, two answers change. A protocol surface's path with an encoded slash, such as `/torznab/a%2F..%2Fb`, is now 400 `non_canonical_path` where it was a surface request. A plain request's encoded slash is now that 400 where `HTTPGate` answered a 308.
4. Both gates now refuse a `ProtocolSurface` `Prefix` holding an encoded `/` or `\`, such as `/torznab%2Fx`, because every request under it would be answered 400. If one of yours does, give it a clean path.
5. Regenerate any document rendered from `CodeSpecs`, such as an OpenAPI document. The `non_canonical_path` remediation now reads `Resend the path exactly as the API documents it, with no empty, "." or ".." segment, written or percent-encoded, and no percent-encoded "/" or "\" inside a segment.`

## Upgrading to v3.0.0-dev.39

`not_found`, `loopback_only` and `host_not_allowed` now carry `NoEffect` in `CodeSpecs()` and `HostRefusalSpecs`, since httpserver writes each before any handler of yours runs. `method_not_allowed` and `bad_request` stay without it, because `MethodNotAllowed`, `RequireMethod` and `DecodeBody` run inside your handler, which may already have acted. httpserver now requires `github.com/cplieger/go/filesafe` `v1.3.0-dev.5`. Edits:

1. If a test or golden of yours pins `NoEffect` false for one of the three codes, such as a wire-codes golden built from `CodeSpecs()`, set it true and regenerate it.
2. If your own catalog redeclares one of the three codes with `NoEffect` false, set it true, or take the spec from `CodeSpecs()` or `HostRefusalSpecs` instead.

## Upgrading to v3.0.0-dev.34

`RootRefusalError` keeps the key file names and the failure underneath out of its exported fields, so `json.Marshal` no longer renders them or the path the failure names. Its fingerprint fields stay. A key file owned by another uid fails with httpserver's own error, no longer a `*filesafe.NotOwnedError`; it reads `httpserver: key file <name> is owned by uid <owner>, want the effective uid <euid>`. Edits:

1. Read `rr.File()` and `rr.Sibling()` where you read `rr.File` and `rr.Sibling`.
2. Read the failure underneath with `errors.As` or `errors.Is` on the error, or `errors.Unwrap(rr)`, where you read `rr.Err`.
3. If you read an ownership refusal from `OpenCerts`, `StageRoot` or `ActivateRoot` with `errors.As` into a `*filesafe.NotOwnedError`, test `errors.Is(err, filesafe.ErrNotOwned)` instead, which still matches.

## Upgrading to v3.0.0-dev.32

`NewTokenSet` no longer fails. It drops a bad token, keeps the rest and returns the dropped tokens' positions, never their text, in `TokenSetRefusals`. `TokenSetError` and its reasons `ErrNoTokens`, `ErrTokenEmpty`, `ErrTokenTooLong` and `ErrTokenRepeated` are gone. Edits:

1. Replace `set, err := httpserver.NewTokenSet(tokens)` with `set, refused := httpserver.NewTokenSet(tokens)`. Delete the code that read the error: the `errors.As` on `*httpserver.TokenSetError`, the `errors.Is` checks on its reasons, and the start-up error built from `Index` and `First`. Report `refused` at start and keep serving: `TokenSetRefusals.Positions` holds the dropped tokens' zero-based indexes into `tokens`, ascending, and `Since` the instant the call ran. Name each position in a condition or, in an app with no API, in one Warn line naming the setting and the positions. A repeated token now keeps its first copy and drops the later one.
2. Expect a token with whitespace at either edge, or one `CheckFieldValue` refuses, to be dropped too. Remove your own pre-check of these if it refused to start, since `NewTokenSet` now reports them by position. Never trim such a token before the call: the client must send it byte for byte.
3. An empty token list no longer fails start. The set then refuses every value, so an app that required at least one token says so itself, for example in its own condition.

An app that refused to start on a bad token now starts without it, so say so in your release note.

## Upgrading to v3.0.0-dev.31

This release makes two changes that ask for edits: `ParseHostSetting` replaces `ParseHostList`, and `CanonicalPaths` refuses a non-canonical request path in one place. A third lets you delete code: `OpenCerts` creates the trust bundle's directory.

### The host setting

`ParseHostList` is gone. `ParseHostSetting` takes its place: it parses the host allowlist an operator wrote, drops an entry no `Host` can match and returns its position, never its text, in `HostSettingRefusals`, and words the refusal from the setting's name. It never returns an error, and `ListenOps` no longer fails start on a bad `OpsConfig.Hosts` entry. Edits:

1. Replace each `ParseHostList` call, and the wrapper around it (the comma split, the check of the refused indexes, and the warning or start-up error built from them), with one call: `httpserver.ParseHostSetting("ALLOWED_HOSTS", httpserver.SplitHostSetting(os.Getenv("ALLOWED_HOSTS")), opts...)` for an environment variable, or `httpserver.ParseHostSetting("server.allowed_hosts", entries, opts...)` for a setting that already holds a list. Report its second return at start and keep serving: `HostSettingRefusals.Setting` and `Source` hold the dropped entries' zero-based positions, ascending, and `Since` the instant the call ran, for one `host_setting_refused` condition per position, its id `setting.<n>` or `source.<n>` (add `ConditionCodes()` to your codes if you have not), or, in an app with no API, one Warn line naming the setting and the positions. An app that refused to start on a bad entry now starts without it, so say so in your release note.
2. Delete your own `host_not_allowed` remediation sentence. A policy writing through the default `WriteError` already names the setting. If your `WithHostResponder` or `OpsConfig.Errors` writes from your own catalog, add `httpserver.HostRefusalSpecs("ALLOWED_HOSTS")` to it, for example through `httpwire.PlainSpecs`.
3. If your app admits hosts from a second place, such as a public URL saved in its Settings, pass those hosts as `httpserver.WithHostSource("the public URL in Settings", hosts)` instead of appending them to the setting's entries, and pass the same option to `HostRefusalSpecs`.
4. Rewrite any test or log alert that expects `ListenOps` to fail on a bad `OpsConfig.Hosts` entry. It now starts, drops the entry and logs one Warn line, `httpserver: dropped the ops host entries no Host can match; the Host check stays active`, with `setting` naming `HostsSetting` (`OpsConfig.Hosts` when it is blank) and `positions` the dropped entries' positions, counting from 1.
5. If you pass `OpsConfig.Hosts` without `OpsConfig.HostsSetting`, set it, so the ops listener's refusal names the setting.

One change asks for no edit: with `HostsSetting` set and `Errors` nil, the ops listener's `host_not_allowed` remediation reads `Add this request's host name to <HostsSetting>, or use a host name it lists.`, where it read `Use one of the server's configured host names.`

### Canonical paths

`CanonicalPaths(errs)` answers 400 `non_canonical_path` to a request whose path `ServeMux` would redirect to a cleaned spelling, or whose path holds a segment that percent-decodes to `.` or `..`, and both gates run it after the `Host` check. Edits:

1. Delete your app's own canonical-path guard and the `non_canonical_path` entry in its own catalog: httpserver's `CodeSpecs` carries the code. On the gates, mount nothing. Off them, mount `CanonicalPaths` directly below your `Host` check and above anything that matches on the path, such as a list of exempt paths.
2. If your app answered a non-canonical path with a code of its own, its clients now get 400 `non_canonical_path`, so say so in your release note. knell's 404 `unknown_beat` for a malformed `/beat` URL becomes 400 `non_canonical_path`, and a metric that counted that case reads `RequestMetric.Refusal` instead.
3. A hand-typed non-canonical path on an SPA or static route, such as `//settings`, now gets the 400 where `ServeMux` answered a redirect to the cleaned path. Say so in your release note too.
4. If you test `HTTPGate`'s answers, update two of them. A target that is no canonical path, such as `*`, an opaque target, `http://host` with an empty path or `//x`, is now 400 `non_canonical_path`, where it was 403 `auth_https_required` or a 308. A protocol surface's path with a trailing slash, or with an encoded slash such as `/torznab/a%2F..%2Fb`, is now a surface request, since `ServeMux` routes it under the prefix as written.

### The trust bundle's directory

`OpenCerts` creates the directory of `CertConfig.TrustBundleFile` at 0755 when it is absent, such as `/data/tls-public` for `/data/tls-public/bundle.pem`. It never creates that directory's parent, so a missing parent still fails the start. Edit:

1. Delete your app's own creation of the bundle's directory before `OpenCerts`.

## Upgrading to v3.0.0-dev.29

`Run`, and `RunWithOps` for each listener it serves, now keeps the bound address out of an accept or close error. The error reads `httpserver: the listener could not accept a connection: <reason>`, or `the listener of Served <i>` under `RunWithOps`, where it was net's own `accept tcp <address>: ...`. Two edits:

1. If you match the text of an error `Run` returns, or of `net/http`'s `http: Accept error` line, match the new text, or better, test the cause with `errors.Is` or `errors.As`, which still reach your listener's own error. If you wrapped the listener yourself to hide the address, you can delete that wrapper.
2. If your `srv.BaseContext` compares or type-asserts its listener argument, key off something else. It now receives the listener wrapper `Run` serves, not the listener you passed in.

## Upgrading to v3.0.0-dev.27

This release adds the [two-port listener](listener.md): an HTTPS port under a local root your app creates once and keeps, and a plain HTTP port behind a gate. An app moves onto it by the steps in that page's [Wiring it](listener.md#opening-it). Every app, on the listener or not, makes these edits:

1. Remove `WithHSTS` from every `SecurityHeaders` call. `SecurityHeaders` no longer sends `Strict-Transport-Security` at all. Pass the `HSTS` policy as `GateConfig.HSTS` to `HTTPSGate` and `HTTPGate`, which send it on every answer to a request that counts as HTTPS: one that arrived over TLS from a peer outside the trusted-proxy set, or one a trusted proxy forwarded with exactly one `X-Forwarded-Proto: https`. A gate is not built from a policy whose `MaxAge` is under one year.
2. Fill in every host allowlist you parse with `ParseHostList`. A policy it returns now checks whatever its entries, so an allowlist that was nil or all blank, which admitted every `Host`, now admits only what its options admit, such as IP literals with `WithIPLiteralHosts`. A nil `*HostPolicy` still lets every request pass.
3. List in `OpsConfig.Hosts` every name or address a scraper reaches the ops listener by. A later version needs only the names, as [The ops listener answers IP addresses](#the-ops-listener-answers-ip-addresses) says. With no `Hosts` and no `HostPolicy`, the ops listener no longer answers every `Host`: it answers only a request from the host's own network stack, as `LoopbackRequest` decides one, so the image's healthcheck on `127.0.0.1` still passes.
4. Make every trusted-proxy entry one address. A later version accepts a network again and drops `ParseCIDRs`, as [A trusted proxy can be a whole network](#a-trusted-proxy-can-be-a-whole-network) says. `ParseCIDRs` now refuses an entry naming more than one address, such as `10.0.0.0/8` or `::ffff:10.0.0.0/104`, by its index, so an app that trusted a subnet trusts none of it until the entry names the proxy's own address. On the listener, `NewTrustedProxies` also refuses an entry equal to one of the host's default gateway addresses, and while any entry is refused no proxy is trusted.
5. On the listener, remove your own `SecurityHeaders` and `CrossOrigin` calls from each product port and put `Logging` and `Recoverer` directly above the gate, with nothing between them and the gate. Middleware that only adds a context value goes above `Logging` ([What each port answers](listener.md#what-each-port-answers) says why). Pass the `SecurityHeaders` options as `GateConfig.Security`, and your credential cookie names, credential query parameter names and `EveryWrite` as `GateConfig.CredentialNames`. The gates build `CrossOrigin` from the authority list, so its origins become the list's: an origin not in the list no longer passes a cookie-authenticated write, and a cookie name your `CredentialNames` starts returning between settings saves is checked from the next save on.
6. On the listener, declare each protocol surface in `GateConfig.Surfaces` with its own `Refuse`, which must write an error your protocol's clients treat as a failure, and set neither `Referrer-Policy` nor `Cache-Control` in the surface's handler or `Refuse`. A surface's clients on a private address reach it over plain HTTP, and a write or a body on its path is refused 403.

Four other changes ask for no edit, but an operator or a test may notice them:

1. A request whose `Host` is a bare IPv6 address, such as `2001:db8::1` without brackets, is now refused as malformed, where it was admitted. An entry in a list may still be written either way.
2. An app behind a TLS-terminating proxy that forwards `X-Forwarded-Proto: https` now sends HSTS on those answers. A browser that has cached the policy keeps using HTTPS for that name for the whole `max-age`, which is hard to undo, so serve HTTPS on every name in the list before the header goes out.
3. `RequestMetric` gains `Refusal`, and the access line a `refusal` attribute, naming the code a gate refused the request with, a protocol surface's 200 refusal included. `AddLogAttrs` drops an attribute named `refusal`.
4. httpserver now requires `github.com/cplieger/go/health/v2` for `ConditionCodes`, one more module in your graph, which an app on the conditions kit already has. `CodeSpecs` gains `auth_https_required` (403) and `forwarded_proto_required` (400).

## Upgrading to v3.0.0-dev.26

`DecodeJSONInto` and `DecodeBody` now admit a Unicode noncharacter, such as U+FFFE or U+FDD0, raw or escaped, in a member name or a value. They refused it with `jsonx.ErrInvalidUTF8`. A noncharacter is valid Unicode, and `encoding/json` writes it as it is, so a server now accepts the text its own encoder writes. Invalid UTF-8 and an escaped lone surrogate are still `jsonx.ErrInvalidUTF8`. Two edits:

1. If a handler relied on the decoder refusing a noncharacter, check the field yourself after the call, for example with `unicode.Is(unicode.Noncharacter_Code_Point, r)` over its runes.
2. If you decode a body yourself with `jsonx.Unmarshal` to make the refusals `DecodeJSONInto` makes, as step 2 of v3.0.0-dev.23 describes, delete `RefuseNoncharacters` from its `jsonx.Limits`. The decoders no longer set it, and jsonx removes the field.

## Upgrading to v3.0.0-dev.23

`DecodeJSONInto` and `DecodeBody` now refuse a JSON object member that names no field of the struct it decodes into, at any depth, where they dropped it. A client that misspells a member, such as `"intall"`, now gets an error instead of a saved default. They also treat a body of only `null` decoded into a struct, or a pointer to one, as no body. `DecodeBody` answers both with its usual 400 `bad_request`, and `DecodeJSONInto` returns an error you match with `errors.Is`:

- a member no field takes: `httpserver.ErrUnknownField`. A member is matched as `encoding/json` matches it, case-insensitively, promoted fields of embedded structs included. A `map` or `any` destination, and a type with its own `UnmarshalJSON`, accept every member.
- a top-level `null` into a struct: `io.EOF`, as for an empty body. A `null` inside the body, and a top-level `null` into a map, slice or `any`, decode as before.

There is no option that keeps the old behaviour. Three edits:

1. Declare every member your clients send on purpose in the destination struct, or decode that part into a `map[string]any`, an `any` or a `json.RawMessage` field. A member you do not want can be declared as a field and ignored.
2. If you treat `io.EOF` from `DecodeJSONInto` as an absent body, a `null` body now takes that path too. If `null` must mean something other than no body, decode into a `json.RawMessage`, check it for `null`, then decode it into your struct with `jsonx.Unmarshal` and `RefuseNoncharacters` and `RefuseUnknownFields` set, so it keeps the refusals `DecodeJSONInto` makes.
3. Ship a server that knows a new member before the clients that send it, because an older server now refuses it.

## Upgrading to httpserver/v3.0.0-dev.15

`CrossOrigin` takes a third argument, a `CrossOriginConfig`, and checks only a write that carries one of your credential cookies. It no longer runs the standard library's `http.CrossOriginProtection`. That guard passed a write with neither `Sec-Fetch-Site` nor `Origin`, and it compared `Origin` by host alone, so `http://` passed for `https://`. Four edits:

1. Pass a `CrossOriginConfig` in every `CrossOrigin` call, as in `httpserver.CrossOrigin(next, errs, httpserver.CrossOriginConfig{Origins: origins, CredentialCookies: []string{"session"}})`.
2. Set `CredentialCookies` to the name of every cookie that authenticates a request to your app, such as the session cookie. An empty list panics when you build the handler, as does a name that is not an HTTP token.
3. Set `Origins` to a function that returns the origins your app is reached at, each `scheme://host[:port]`, such as `https://app.example.com`. `CrossOrigin` calls it on each request it checks by `Origin`, from concurrent requests, so have it read the live setting in a way that is safe for concurrent use, such as under a lock or from an atomic value. A nil `Origins` admits a checked write by `Sec-Fetch-Site: same-origin` alone, which a browser sends only to an `https` address or to a loopback address such as localhost or 127.0.0.1. An app reached over plain HTTP at any other address lists in `Origins` every address the browser uses for it, or sets `Hosts` to its host allowlist once on a release that has it, as [Cross-origin writes](trust-checks.md#cross-origin-writes) describes.
4. Give any script or command-line client that writes with the session cookie another credential, such as a key in a header. Its write sends neither fetch header, so `CrossOrigin` now refuses it.

Three other changes ask for no edit, but a test of yours may assert the old answer:

1. A write that carries a credential cookie is now refused with `Sec-Fetch-Site: none`, with no fetch header at all, and with an `Origin` that equals no configured origin by scheme, host and port, even one naming the request's own host.
2. A write with no credential cookie now passes, whatever its fetch headers say, a cross-site one included. A test that expects `cross_origin_refused` for it needs the credential cookie added.
3. `TRACE` now passes unchecked, as `GET`, `HEAD` and `OPTIONS` do.

[Cross-origin writes](trust-checks.md#cross-origin-writes) gives the full contract.

## Upgrading to v3.0.0-dev.13

`DecodeJSONInto` and `DecodeBody` now decode with [`jsonx`](https://pkg.go.dev/github.com/cplieger/go/jsonx) instead of `encoding/json`, which replaced invalid UTF-8 and lone surrogates with U+FFFD and so handed your handler text the client never sent. Bodies that decoded before are now refused. `DecodeBody` answers each with its usual 400 `bad_request`, and `DecodeJSONInto` returns an error you match with `errors.Is`:

- invalid UTF-8 in a string, or an escaped lone surrogate such as `"\ud800"`: `jsonx.ErrInvalidUTF8`
- a Unicode noncharacter, raw or escaped (U+FDD0 to U+FDEF, or any code point ending in FFFE or FFFF): `jsonx.ErrInvalidUTF8`
- a repeated object key: `jsonx.ErrDuplicateKey`. Into a struct, two keys that differ only in case are a repeat. Into a `map[string]T` or an `any`, only an exact repeat counts. A map with numeric keys also refuses two spellings of one number, such as `1` and `01`.
- more than 100,000 array elements and object members across the whole body: `jsonx.ErrLimit`
- objects and arrays nested more than 64 deep: `jsonx.ErrLimit`

An oversized body is still a `*http.MaxBytesError`, an empty body is still `io.EOF`, and a value of the wrong type is still a `*json.UnmarshalTypeError`. Five edits:

1. Set defaults after the call, not before. A body that passes replaces the value you pass a pointer to, so a field you set before the call and the body leaves out is now zero. A refused body leaves the value untouched instead of partly filled.
2. Rewrite any test or log alert that matches an `encoding/json` syntax error. A malformed body now returns an error wrapping `jsonx.ErrMalformed`, and its text starts `jsonx: malformed JSON`.
3. Expect `ErrTrailingData` for anything but whitespace after the value. It meant only a second JSON value, and other trailing bytes, such as `{"a":1} junk`, came back as a syntax error.
4. Decode a body larger than these bounds allow yourself: call `LimitBody`, read the body, and call `jsonx.Unmarshal` with raised `jsonx.Limits`. A caller that sends 413 for `*http.MaxBytesError` and 400 for any other error needs no change for the new refusals.
5. Convert numbers decoded into an `any`. A number decoded into an `any`, such as a `map[string]any` value or an `any` field, is now a `json.Number`, not a `float64`. An integer above 2^53 stays exact, and a number too large for a `float64`, such as `1e1000`, now decodes instead of returning `*json.UnmarshalTypeError`. Convert it with `Float64()` or `Int64()`, or decode into a typed field. Typed number fields are unchanged.

## Upgrading to v3.0.0-dev.8

When `Serve` returns before `ctx` is cancelled, because the accept loop failed or you stopped the server yourself, `Run` now calls `srv.Shutdown` before it runs your `WithServeExit` hook or returns. The handlers on connections `Serve` had already accepted were still running when the hook ran, so a teardown that closed a store could close it under them. One edit:

1. Move any cancellation that ends a long-lived handler, such as cancelling the context your `srv.BaseContext` returns, out of the `WithServeExit` hook and into a function you register with `srv.RegisterOnShutdown`. The hook now runs after the drain, and `Shutdown` never cancels a request's context, so a handler waiting on that cancellation holds the drain for the whole grace. `Shutdown` starts a registered function as the drain begins. Cancelling `BaseContext` ends every request's context, short ones included. To let those finish, cancel a context only your long-lived handlers watch.

Three other changes ask for no edit, but behave differently:

1. That exit now waits for in-flight handlers, up to the shutdown grace. The `WithServeExit` hook shares that grace with the drain, where it used to get all of it, and it still runs when the drain times out. If you stopped the server yourself and a handler outlasts the grace, `Run` now returns an error wrapping `ErrShutdownGraceExpired` where it returned nil.
2. A serve error that comes with a failed drain now comes back joined with the drain's error, on this exit and on the graceful one. `errors.Is` and `errors.As` still find the serve error, and `errors.Is(err, httpserver.ErrShutdownGraceExpired)` stays false, because the mark goes only on a grace expiry that is the whole result.
3. If you call `srv.Shutdown` yourself after `Run` returns from a serve error, so that handlers finish before you tear down, you can drop that call when the error does not satisfy `errors.Is(err, context.DeadlineExceeded)`: `Run` has already drained. When it does, the drain timed out with handlers still running, and a `Shutdown` of yours with a fresh context still waits for them, so keep the call for that case. A function you registered with `srv.RegisterOnShutdown` runs once more for each `Shutdown` call, so make it safe to call twice if you also stop the server outside `Run`.

## Upgrading to v3.0.0-dev.4

`OpsConfig` has a third required handler, `Readyz`, which answers `GET` and `HEAD` on `/readyz` beside `/healthz` and `/metrics` and logs at Debug as they do. `ListenOps` refuses a nil `Readyz` as it refuses a nil `Metrics` or `Healthz`, even with the listener off, so an alert rule or an orchestrator probe reading `/readyz` never meets a 404. One edit:

1. Set `OpsConfig.Readyz` in every `ListenOps` call. It answers 200 once your app's own prerequisites are open and, where the app has one, its product listener serves, and 503 again from that listener's `WithPreDrain` hook, because the product listener stops serving when the drain starts while `/readyz` still answers; an app with nothing to wait on passes a handler that answers 200, such as `http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})`. Do not fail it when an upstream your app calls is unreachable: a readiness probe that tracks an upstream flaps on an outage your app cannot fix and takes it out of service for someone else's failure. [The ops listener](server.md#the-ops-listener) has an example.

## Upgrading to v3.0.0-dev.2

The error-code types now come from [`errcode`](https://pkg.go.dev/github.com/cplieger/go/errcode), so a worker, a chart reader or any other non-HTTP holder can carry a code without depending on this module, and every service that answers one agrees on which tokens are codes. Nothing changes about which codes httpserver accepts, about any code string or about the wire format. Every symbol keeps its name and its value, so a call site that passes a string literal needs no edit. Three edits:

1. Run `go get github.com/cplieger/go/errcode@latest` and import it where you name either type.
2. Rewrite `httpserver.ErrorCode` as `errcode.Code`. It is a defined string type with the same grammar, so a raw string converts with `errcode.Code(s)` at no run-time cost.
3. Rewrite `httpserver.CodeSpec` as `errcode.Spec`, which keeps the same `Remediation`, `Status` and `NoEffect` fields. A `map[httpserver.ErrorCode]httpserver.CodeSpec` becomes a `map[errcode.Code]errcode.Spec`, which is what `CodeSpecs`, `imagecache.CodeSpecs` and `httpservertest.CheckCodeSpecs` now take.

Two further changes ask for no mechanical edit. `errcode.Code.Valid` now exports the grammar httpserver already applied, so a hand-written copy of your own can go in favour of it. And `httpservertest.CheckCodeSpecs` counts any `errcode.Code` a package writes rather than only httpserver's former type, so a service whose own code type is already `errcode.Code` has those codes counted where the check did not see them before, and its spec map has to answer them. A constant passed to any function or method the package declares that takes an `errcode.Code` counts as written, a predicate or log helper included, so pass such a helper a variable or type its parameter as a plain string.

## Upgrading to v3.0.0-dev.1

The import path is now `github.com/cplieger/go/httpserver/v3`. Change every import of `github.com/cplieger/go/httpserver/v2` to it and run `go get github.com/cplieger/go/httpserver/v3@latest`; the package name stays `httpserver`, so no other line of your code changes for the path alone. The major moves because the v2 line's `.0.0` stable is already published and this release breaks behaviour; the rest of this section is what that behaviour change asks of you.

A listener whose `Close` reports an already-closed condition through a wrapper of your own no longer has that close suppressed. Suppression now means the close error is `net.ErrClosed` itself, or a nest of `*net.OpError` and `*os.SyscallError` whose innermost `Err` field holds that sentinel, the shapes net returns for a second close, read up to eight levels deep. A wrapper of your own, an `errors.Join` included, is reported as a close failure with the generic reason `the close failed`. The original error stays reachable, so `errors.Is` and `errors.As` on the report read it, and a caller that wants its own classification reads it there.

That is the deliberate direction, because the tree walk this replaces was hiding real failures. It discarded an `errors.Join(net.ErrClosed, syscall.EIO)` in full, and a wrapper reporting `EIO` through its own `Is`, either of which could make `RunWithOps` return nil with a genuine cleanup failure unreported. Reporting a benign close failure costs a log line; hiding a real one costs the file descriptor. Two further changes come with it:

1. Rewrite any test or log alert that expects a nil return for a wrapped already-closed result. The ops listener and every `Served` listener are affected the same way.
2. Read a grace expiry with `errors.Is(err, httpserver.ErrShutdownGraceExpired)` as before, but do not expect that mark on a `Close` error of your own that wraps `context.DeadlineExceeded`. `Run` identifies the expiry as the deadline it set and the clean stop as `http.ErrServerClosed` itself, both by identity, so neither classification calls a method your value owns.

A panic diagnostic no longer carries the panic value, and its stack no longer carries argument words. That covers `Recoverer`, its panic hook's own failure, its responder's failure, the four `Logging` hooks (path transform, client-IP resolver, level policy and metric hook) and imagecache's `Fetch`. Each line replaces the `panic` field with `panic_type`, the value's Go type, and its `stack` field now holds function names, files and lines alone. A panic value is caller data: a transform that panics on a credential-bearing path put that path in the log, and a stack with argument words put the arguments there. Two edits:

1. Rewrite any log alert, dashboard or test that reads the `panic` field. Read `panic_type` for the type and correlate on `request_id`.
2. Take the panic value from a `WithPanicHook` callback, which still receives it and the raw `debug.Stack()` unchanged. What a hook writes is the hook's own to redact.

`RunWithOps` returns nil, not an error wrapping the cancellation, when the context you pass it ends after `ListenOps` returned and before serving started. It logs a line naming the setting and the reason instead. One edit:

1. Drop any `CausedByCancellation` or `errors.Is` arm on that result, since a nil error answers false to both. Only while the `RunWithOps` context is still live and the `ListenOps` context alone ended does it return an error, `httpserver: OPS_LISTEN_ADDR closed before serving: its context was cancelled` or another reason, and `CausedByCancellation` reads that one when given the `ListenOps` context.

`SecurityHeaders` sends `Strict-Transport-Security` only on an answer to a request this server received over TLS. An app that terminates TLS in front of this server and reaches it over plain HTTP no longer gets the header from here, and the proxy that serves the browser's connection sends it instead. An app serving HTTPS itself needs no change, and neither does an HTTP port that only redirects, which now states no transport policy of its own.

## Upgrading to v2.0.0-dev.16

The two setting parsers report a refused entry by its position instead of its text. A miswired `ALLOWED_HOSTS` or `TRUSTED_PROXIES` can hold a credential, and the text came back in an error the caller logs or returns. No option, alias or second accessor brings the old values back. A caller that only counts refusals with `len` needs no change. Every other caller makes these edits, in order:

1. Take the second return of `ParseHostList` as a `[]int`. `ParseHostList(entries []string, opts ...HostAllowlistOption) (*HostPolicy, []string)` is now `ParseHostList(entries []string, opts ...HostAllowlistOption) (policy *HostPolicy, invalidIndexes []int)`. Each number is a zero-based index into the `entries` slice you passed, so read the refused entry from your own configuration at that index.
2. Take the second return of `ParseCIDRs` as a `[]int` too. `ParseCIDRs(entries []string) ([]netip.Prefix, []string)` is now `ParseCIDRs(entries []string) (prefixes []netip.Prefix, invalidIndexes []int)`. Every element you pass takes an index, blank or not, so in `a,,b` the entry `b` is index 2.
3. Add one to an index you show a person. Index 2 is the third entry of the setting, which an operator counting their own configuration reads as entry 3.
4. Check every use of that second return by hand, because the compiler catches only some of them. Passing it where a string is wanted stops the build. A `%q` or `%s` verb still compiles, and `go vet` and `go test` report the wrong argument type, `%s` at any language version and `%q` from `go1.26` on. A `%v` or `%d` verb, a `fmt.Println` call and a `slog` attribute report nothing at all. They compile, they pass `go vet`, and they print a number such as `[64 65]` where they printed the entry text.
5. Rewrite any test or log alert that matches the entry text in the host refusal of `ListenOps`. A malformed `ALLOWED_HOSTS` or `OpsConfig.Hosts` entry now reads `httpserver: ALLOWED_HOSTS: no Host can match entry 2: give a bare host name or IP address, with no scheme, path or CIDR prefix`. Several refused entries read `entries 5, 6`. The `httpserver: <setting>:` prefix is unchanged.
6. Rewrite any test or log alert that matches the token number in the refusal of `NewTokenSet`, which now counts from one. The first configured secret reads `httpserver: token 1: token is empty`. `TokenSetError.Index` and `First` are unchanged, and still hold zero-based indexes into the slice you passed.

Item 4 is the edit that costs time. Six call sites across five of my own services read that second return. Two fail to build, which is the notice you want. Three are caught by the service's own `go vet` or `go test` run. Exactly one compiles and passes vet, because it hands the value to `slog.Error` as an attribute, and an attribute takes any value.

[Client IP, hosts and credentials](trust-checks.md) states which refusals name a position and what an index addresses. The follow-ups left for the next dev tag are in [issue 501](https://github.com/cplieger/go/issues/501), among them the other places that quote a refused configured value.
