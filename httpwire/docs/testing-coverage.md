# Coverage of an app's API

This section covers how an app proves that every feature its API serves is tested from outside, on both of its ports. It adds to `Contract` and `Sentinels` in [testing.md](testing.md), which check rows one at a time, and the rules behind it are in [app-api-layer.md](app-api-layer.md), section 13.

## The coverage table

An app keeps a coverage table as data in its own test package. Each entry is one feature, one screen, or one CLI command of an app that ships a CLI, and names:

- the rows it reaches, each by its table and row name
- the principals allowed, each exercised by at least one case, and the transport each uses: the HTTPS port with a key or a session, the HTTP port behind a trusted reverse proxy, the admin socket, the link a second API's role dialled (section 11 of [app-api-layer.md](app-api-layer.md)), or a command run with the app stopped
- its cases: at least one allowed call and one relevant refusal.

A row that admits both a session and a key is two paths, since a session's write meets the same-origin check and `Account-Expect` and a key meets the key rate, so its entry names both principals.

A test fails when an entry names a row its table does not hold, when a row has no entry, or when a feature, screen or command in the app's own list has none. The rows are each table's `Table.Endpoints`, so a second screen on an existing row needs its own entry. httpwire has no helper for this check in this release, so the app writes the loop itself.

A table whose other side is the app's own role, such as a second API served to that role over the link it dialled, MAY be covered by an in-process contract suite against its rows, plus one admission case per listener and row and a case that none of its rows answers on the product listener, in place of a built-binary case per row.

A surface outside the tables (section 8.2 of [app-api-layer.md](app-api-layer.md)) gets an entry that names its paths in place of rows. Its transports are the HTTPS port and the HTTP port, each with the protocol's own credential. On the HTTP port the credential comes from a direct peer, one outside the trusted-proxy set, on a private or loopback address, or from a trusted peer that sends one `X-Forwarded-Proto: https` field. Its cases cover:

- the recorded capability and search requests the protocol's clients send
- a feed credential from a private or loopback peer outside the trusted-proxy set, accepted on the HTTP port
- a feed credential from a peer on the proxy's network but outside the set, accepted on the HTTP port
- a feed credential forwarded by a trusted peer without `X-Forwarded-Proto: https`, refused
- the refusal format the protocol fixes, with the bad-credential answer the API documentation pins
- a revoked credential and a credential of the wrong kind, an access key included
- rate limiting
- that the query, credential included, never reaches a log line.

## Running the cases against the built binary

The app's `TestMain` builds the binary with the `noui` tag, starts it on a temporary directory and mints the credentials the cases need: a key at each scope, and a session where an entry's principal is a person. Each case then calls the running server over the entry's transport. Over HTTPS it uses an `http.Client` that trusts only the binary's local root. A command run with the app stopped is tested with the app stopped.

For each answer a case exercises, the test asserts:

- its expected status, media type and required headers
- for a JSON success, one complete value, decoded into the row's Go response type with a `json.Decoder` whose `DisallowUnknownFields` is set, followed by checks in the app's own test code of the required members, nullability, enum or union membership and the bounds the type declares, since httpwire has no helper for these checks in this release
- for a refusal, the envelope read with `httpwire.DecodeEnvelope`, its status and `code` as the catalog gives them, and its `reason` where the row lists reasons, never its `message`
- for an empty, raw, redirect or stream answer, the contract of that kind.

The HTTP port gets its own cases, run against the same server. The app seeds its trusted-proxy set with one address the test sends from as the reverse proxy, a loopback address only in an app that runs no jobs or commands for a person (5.2), else an address of the test host's own interface, and sends the untrusted peer's requests from another:

- a credential-free `GET` from a direct peer is redirected with 308 to the authority-list entry its `Host` matched, at the HTTPS port, and a `Host` that matches no entry is refused, not redirected
- a direct peer's `GET` with a body, or with a query parameter a route declares as a credential, is refused, not redirected
- a direct peer's `GET` carrying only another service's cookie is still redirected, and one carrying a cookie of a name the app sets is refused
- a credential-free `GET` from a trusted peer that counts as plain is never redirected: it gets 400 with the remediation
- a plain `POST` gets 403 `auth_https_required` before its body is read, never a redirect
- none of the HTTP port's answers to a request that counts as plain carries `Strict-Transport-Security`, and an answer to one that counts as HTTPS does; on the HTTPS port, an answer to a trusted peer's request that sends no single `X-Forwarded-Proto: https` carries none either, and an answer to a direct peer's TLS request does
- a row's credential from a trusted peer that sends `X-Forwarded-Proto: https` is accepted
- a row's credential from a peer outside the trusted-proxy set is refused, even when that peer sends `X-Forwarded-Proto: https`
- a trusted-proxy entry that is a range, or that holds the app's default gateway in either spelling of an IPv4 address, plain or IPv4-mapped IPv6, is refused at save, and at start makes the whole setting broken, so no proxy is trusted and a condition names the setting and the entry's position, never its value
- in an app that runs jobs or commands for a person, a loopback trusted-proxy entry is refused at save
- a protocol surface's credential from a peer equal to the app's default gateway, in either spelling, is refused on the HTTP port
- a request from a trusted peer that carries no `X-Forwarded-Proto` is treated as plain HTTP, so its credential is refused
- a row's credential from a trusted peer that sends `X-Forwarded-Proto` twice, or as a list holding `https`, is refused
- each row that moves a credential, by entering, issuing or changing it, is refused over plain HTTP.

The cases for a surface outside the tables on this port are listed with its entry in "The coverage table" above.

Strict decoding alone is not enough. Go's decoder leaves a missing member at its zero value, takes `null` into a scalar with no error, accepts any string for a string enum, and can decode the members of the wrong union variant, so each of these needs its own check.

The cases carry no OpenAPI interpreter of their own. CI's regenerate-and-diff holds `docs/openapi.json` to the table, and regressions in the generated decoders are wiregen's own tests.

An app that ships a CLI or hooks runs them against the same server, as a person or a client would, and checks their output and exit status.

## The admin socket

The socket table gets the same coverage. One case calls a socket row over the real socket and checks its answer. One case serves the socket API to a request whose context carries no `ownersock.Peer` mark, and checks that it is refused before any effect. One case checks that no socket row answers on the HTTPS port.

The wiring these cases rely on, the socket API built before the listener and served with the socket's connection context, is in section 6.2 of [app-api-layer.md](app-api-layer.md).

## Where Contract fits

`Contract` and `Sentinels` run in process, in the package tests, and catch a row whose answers leave its shapes before the binary is built. On this release `Contract` also fails a table holding a write row that is not `Keyed` and can answer `outcome_unknown`, so such a table skips `Contract` until the response-ownership tag drops that check, and its other rows keep their shape checks through the built-binary cases above, which drive every row (section 13.3 of [app-api-layer.md](app-api-layer.md)). The coverage cases above run against the built binary and catch what the process boundary adds: start-up, listeners, the credential's scope and the app's wiring, including a producer row, a stream or middleware that changes an answer.
