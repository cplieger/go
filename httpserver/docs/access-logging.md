# Access logging and metrics

This page is for a developer wiring httpserver's access log and request metrics. It covers request ids, the one-line access record, the bounds on what it records, the level policy, the metric hook and the status recorder.

## Request ids

- `HeaderRequestID` is the `X-Request-ID` header name.
- `ValidRequestID(s)` accepts 1 to 64 characters, each one of `A-Z`, `a-z`, `0-9`, `_` or `-`.
- `RequestID(sent)` checks an id that a client has sent in the same way and gives it back written anew. Use that one in your own log lines: a code scan such as GitHub's takes the text that was sent for a stranger's, whatever has checked it.
- `NewRequestID()` returns 16 random bytes from `crypto/rand`, hex-encoded.
- `WithRequestID(ctx, id)` and `RequestIDFromContext(ctx)` carry the id through a context.

`WriteError` and `RouteTimeout` put the context's id in their error bodies, and `Recoverer` puts it in the panic log. When the context carries no id, the field is left out.

## The access line

`Logging(opts...)` is a `Middleware` that reuses a valid inbound `X-Request-ID` or mints a new one. It echoes the id on the response, puts it in the request context and records the status through a `StatusRecorder`. Then it emits one access line per request, `httpserver.request.answered`, at `Info`. [Log lines](logs.md) has every other line.

An option that adds an attribute or a hook changes nothing until you pass it.

| Option | Effect |
| --- | --- |
| `WithLogger(l)` | Log to `l` instead of `slog.Default()` |
| `WithSkipPaths(paths...)` | Write no record for these exact paths |
| `WithSkipFunc(fn)` | Write no record for a request `fn` matches |
| `WithSkipUpgrades(true)` | Write no record for a request that switched protocols |
| `WithClientIP(trusted...)` | Add a `client_ip` attribute resolved by `ClientIP` |
| `WithClientIPFunc(fn)` | Add a `client_ip` attribute resolved by your own function |
| `WithPathValue(name, known)` | Let the value of the part `{name}` of a route stand in the path where `known` says yes |
| `WithTemplatePathsUnder(prefixes...)` | Record the route template instead of the path under these prefixes |
| `WithPathFunc(fn)` | Record your own value in place of the path |
| `WithMaxLoggedPath(n)` | Cap the recorded path at `n` bytes instead of 512 |
| `WithLogLevel(fn)` | Choose each line's level |
| `WithProbeLogLevel(paths...)` | Log probe endpoints at Debug |

A skipped request still gets an id minted, echoed and threaded. It gets no access line and no metric hook, because a stream's open-to-close duration beside a synthetic status would mislead.

`WithClientIP` and `WithClientIPFunc` exclude each other, and the last one applied wins. `WithClientIPFunc` suits a trusted proxy set that changes at run time. The ports of [`OpenPorts`](listener.md#opening-it) add the attribute by themselves.

### Attributes from the handler

`AddLogAttrs(ctx, attrs...)` adds attributes to the access line of the request `ctx` belongs to, after the line's own. Use it for what only a handler knows, such as the name of the API key a request authenticated with. It is safe from any goroutine.

- It does nothing without `Logging` in the chain, for a request `Logging` skips, or once the line has been written.
- An attribute whose key is empty or repeats one of the line's own (`method`, `path`, `status`, `duration_ms`, `request_id`, `client_ip`, `refusal`) is dropped, so a handler cannot rewrite what the line records.
- A line takes at most eight added attributes, and a group at most eight members. Each value is resolved when it is added. A string, or any other value written as text, is cut at 256 bytes on a rune boundary with the `...(truncated)` marker, like an over-long path.

### A gate's refusal

When a [listener gate](listener.md#the-gates) or [`CanonicalPaths`](requests-and-responses.md#canonicalpaths) below `Logging` refuses a request, the line carries `refusal`, the refusal's code: `auth_https_required`, `host_not_allowed`, `cross_origin_refused`, `forwarded_proto_required` or `non_canonical_path`. Each records it before it writes the answer, so a protocol surface's refusal, which its own `Refuse` answers with 200, is counted as a refusal all the same. A request neither refused has no `refusal` attribute.

### Upgraded connections

`WithSkipUpgrades(true)` suppresses the record of a request whose response actually switched protocols. That is a recorded status 101, or a hijack taken before any status was recorded, the two shapes a completed WebSocket handshake takes.

Use it instead of a skip rule over the upgrade route. A skip rule decides before the handler runs, so it also deletes the records of refused handshakes. With this option, refused handshakes on the same route keep their records. That covers the 400 for a malformed key, the 403 for a cross-origin or Host refusal, the 405 for a non-GET and the 426 for missing upgrade headers.

Suppression removes the whole record, with no line and no metric hook, while the request id is still minted and echoed. Two cases keep their record. A handler that never calls `WriteHeader` sends an implicit 200, so ordinary requests are untouched. A handler that writes an explicit status and then hijacks, such as a `CONNECT` tunnel answering 200, also keeps its record.

The skip options win over this one. `WithSkipPaths` and `WithSkipFunc` act before the handler runs, so this option can only remove a record, never restore one. It takes no status argument. To quiet a noisy route without losing records, lower its level with `WithLogLevel` or `WithProbeLogLevel`.

A handler that panics after the switch is not hidden: `Recoverer` logs the panic and its stack on its own line. HTTP/2's extended CONNECT (RFC 8441) answers 2xx rather than 101, so this option never suppresses it.

## What the line records

The access line has two attributes an attacker controls, the path and the method. Both are bounded by default, so a megabyte URL cannot buy a megabyte log line.

The path is capped at 512 bytes. An over-cap value keeps at most that many bytes, cut on a UTF-8 rune boundary, and gains a `...(truncated)` marker. A value within the cap is recorded byte for byte.

`WithMaxLoggedPath(n)` replaces the 512-byte cap. A non-positive `n` is ignored, because a configured zero would silently remove the bound. The cap applies to whatever the path policy produced. That can be the raw path, a template, your `WithPathFunc` value or a placeholder. 128 bytes suits a service with a short route table, such as one serving `/healthz`, `/metrics` and one templated route.

The method is capped at 24 bytes, with no option. The longest method in IANA's registry is `UPDATEREDIRECTREF` at 17 characters. A longer method is recorded as the fixed `(overlong)` placeholder rather than a cut token.

Both caps bound the log only. Request size stays the job of the server's `MaxHeaderBytes` field, and neither cap touches routing, the status or the `Allow` header.

### The route in the path

Where a route answers a request, `path` is that route with its values. A value in an address can be a key, for example the one of a webhook, so a part of the route stands as it is written there:

| Route | Sent | `path` |
| --- | --- | --- |
| `/api/items/{id}` | `/api/items/77` | `/api/items/77` |
| `/hooks/{key}` | `/hooks/3f9ab2` | `/hooks/{key}` |
| `/api/beats/{beat}/ping`, with `WithPathValue("beat", beats.Known)` | `/api/beats/backup/ping` | `/api/beats/backup/ping` |
| `/assets/` | `/assets/app.js` | `/assets/app.js` |
| none | `/wp-login.php` | `/wp-login.php` |

- A number of up to 19 digits stands in the path by itself, in a part that your app does not name.
- For a part that it names, `WithPathValue(name, known)` asks your app, and the answer alone decides, for a number too. So name a part whose key can be digits alone, such as a token that somebody has chosen. `known` gets the decoded value of the part `{name}`, one of at most 128 bytes, while the line is written. A longer one reads as the part. So it asks memory and no disk. Name every part that somebody looks for in the log.
- A route that ends in a slash, or in a `{name...}` that your app does not name, does not say what comes there. That part is recorded as the mux read it, without double slashes and dot segments, and so is everything that a second mux behind `http.StripPrefix` answers. If your app names it, `known` is asked about the whole rest, slashes included, and for a no the part stands there.
- The whole path is recorded as it was sent where `Logging` sees no route. **So a key can still stand in the log** in these cases:
  - no route answers the address, for example because it is misspelt
  - the address fits a route, and the method does not
  - a gate or another middleware refused the request before the mux
  - a middleware between `Logging` and the mux handed on a copy, as `r.WithContext` makes one, and did not copy `Pattern` back. Let it do so: `c := r.WithContext(ctx); defer func() { r.Pattern = c.Pattern }()`. The gates do.

  Where no key may stand in the log at all, declare the prefix, as the next section describes.

A `known` that panics costs the path of that line, which reads `(path-redaction-failed)`.

### Route templates for paths that carry a credential

`WithTemplatePathsUnder(prefixes...)` declares URL prefixes whose concrete paths carry a credential, such as a session token. Under those prefixes the access line records the matched route template, `/api/sessions/{id}`, whatever the value is and whatever `WithPathValue` says.

The template comes from `r.Pattern`, which `http.ServeMux` sets, with the method prefix removed. The router stays the source of truth, so a new subroute logs correctly with no change in your code.

A path under a declared prefix that matched no route records the prefix plus `(unmatched)`. It never records the raw path, because an unrouted request under that prefix still contains the credential. Paths outside every prefix are recorded as without this option.

Pass the prefix the package that owns the routes exports, not a literal you copy.

### Your own path policy

`WithPathFunc(fn)` replaces `r.URL.Path` with `fn`'s return in the access line and in the hook-failure messages. Use it for a policy `WithTemplatePathsUnder` cannot express, such as a truncated form or a per-request decision.

`fn` runs when the line is written, after routing, so `r.Pattern` is set. It is empty on an unmatched request, so return your own placeholder for those. Skip rules test the raw path, and skipped requests never call `fn`.

A middleware between the logger and the mux that replaces the request, for example with `r.WithContext`, leaves `r.Pattern` empty for `fn`. A panicking or empty-returning `fn` records `(path-redaction-failed)`, never the raw path. The metric hook's labels are not affected by the path policy.

## Log level

`WithLogLevel(fn)` chooses each access line's level from the request and the status. The default is `Info` for every line. A split by status (`Debug` for 2xx and 3xx, `Warn` for 4xx, `Error` for 5xx) suits routes a person requests, where each failure is one event. A polled path takes `WithProbeLogLevel` instead. Skipped paths never call it, and a panicking policy falls back to `Info`.

`WithProbeLogLevel(paths...)` is a preset over it for health, readiness and metrics endpoints. On those exact paths, every request logs at `Debug`, whatever its status. Every other request stays at `Info`. A probe repeats every interval, so a line for each failing probe would repeat one standing state. What still shows a refused or failing probe at the default level, and what does not:

- A refused host is a `Warn` line from `HostPolicy`, which logs whether or not the access line is kept.
- A panic is an `Error` line from `Recoverer`, wherever it sits in the chain. Its access line shows the 500 only when `Recoverer` sits inside `Logging`.
- `RateLimiter`, `LoopbackOnly` and a caller's own refusal gate log nothing of their own. A caller that wants a line for those refusals logs it from its responder (`WithRateLimitResponder`, `WithLoopbackResponder`) or its gate.
- A health verdict changing is logged only where the signal's owner logs it. `go/health`'s `Status` logs each change of verdict that `Set` and `BeginDrain` make. A lease that lapses under `Fresh`, and a `CheckHandler` answering 503, log nothing.
- A scrape that gets a non-2xx answer shows as Prometheus's `up` of 0 for that target.

Prefer it over skipping probe paths, which removes the lines even under `LOG_LEVEL=debug`. Keep skip rules for streams, where one open-to-close line misleads by its shape. The two level options exclude each other, and the last one applied wins.

## The metric hook

`WithRecordRouteMetric(fn)` calls `fn` once per logged request with a `RequestMetric`. It fires from the access log's deferred call, so a panicking handler is still recorded. A panicking hook skips that request's metric and leaves the connection alone, and a nil `fn` is ignored.

`RequestMetric` has named fields, `Method`, `Path`, `Refusal`, `Status` and `Latency`, so a hook cannot read the method and path in the wrong order. `Refusal` is the line's `refusal`, empty unless a gate or `CanonicalPaths` refused the request, and draws only from the five codes above, so it is a bounded label too.

The package derives the method and path labels, and the app never sees the raw request through the hook, so it has no derivation to get wrong. The path policy options do not reach these labels, because they bound a log line, not a set of label values.

### How the route labels are derived

The method label is `r.Method` when it is one of the nine standard methods: `GET`, `HEAD`, `POST`, `PUT`, `DELETE`, `CONNECT`, `OPTIONS` and `TRACE` from RFC 9110, plus `PATCH` from RFC 5789. Anything else becomes `other`. That makes ten values whatever arrives, and a lowercase `get` is `other`, because HTTP methods are case-sensitive.

The path label is the route the mux matched. It is `r.Pattern` with the method prefix removed, so `GET /beat/{id}` becomes `/beat/{id}` and an unknown id adds no series. A pattern with no method, such as `/beat/{id}` or a `/` catch-all, is used as it is. A request that matched nothing gets `unmatched`.

So the number of series is at most ten times one more than the number of routes, and no traffic can widen it. That matters because the hook runs outside every auth check in the app, and a series lasts for the life of the process.

The labels read `r.Pattern`, which `http.ServeMux` sets. A registered `/` catch-all matches every request, so in that case nothing is ever `unmatched`. A middleware between the logger and the mux that replaces the request, for example with `r.WithContext`, leaves `r.Pattern` empty for the logger, so every request reads as `unmatched`. Check for that before you trust a flat metric.

One divergence from the access line is deliberate. For a non-standard method, the line records the token, capped at 24 bytes, while the metric records `other`. Match the two by `request_id`.

## StatusRecorder

`StatusRecorder` wraps an `http.ResponseWriter` to capture the response status and stays transparent to streaming. `NewStatusRecorder(w)` starts with status 200.

- `WriteHeader(code)` and `Write(b)` record the first explicit code only. The first `Write` without one records 200.
- `Status()` returns the recorded status. `Wrote()` reports whether the response is committed, which `Recoverer` uses to avoid writing a 500 over a started response.
- `Unwrap()`, `FlushError()`, `Hijack()` and `ReadFrom(src)` pass through to the underlying writer and return its results. `Flush()` is `FlushError()` without the error.

The recorder implements `http.Flusher`, `FlushError`, `http.Hijacker` and `io.ReaderFrom` directly. So `http.NewResponseController(w).Flush()` returns the connection's own flush error, such as `os.ErrDeadlineExceeded` after a write deadline passes. A flush that fails still sets `Wrote()`, because net/http latches its implicit 200 before it flushes. A flush that returns `http.ErrNotSupported` leaves the response uncommitted, so keep `Gzip` inside `Recoverer`, the order the [Gzip section](middleware.md) asks for. A handler that type-asserts those interfaces still works, and `io.Copy` and `http.ServeContent` keep the sendfile fast path. `Unwrap` lets `http.NewResponseController` reach the rest of the underlying writer, such as its deadline setters.
