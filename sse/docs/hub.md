# Running the hub

This page covers every option and method of the Go hub, for anyone wiring it into a server. [The wire contract](wire.md) describes the bytes it writes.

## Building a hub

`New(opts ...Option)` returns a `*Hub`, or an error that wraps `ErrConfig` and names the option the hub could not honour. `MustNew` panics with that error, so a `recover` can match `ErrConfig` with `errors.Is`; it is for construction at package level in `main`. A nil option is skipped.

Each option refuses its own value at once. The rules that compare two options run once after every option is applied, so option order never changes the result. The defaults that depend on another option are derived at the same point. Those rules refuse five combinations:

- a hello that could exceed `MaxFrameBytes`, the frame cap the client enforces, from a long build or keepalive name
- a replay buffer without a TTL
- a TTL below the longest a client can be away
- a reply cap above the replay size
- a write timeout at or below the keepalive

| Option | Default | Refused |
| --- | --- | --- |
| `WithReplay(n)` | `0`, no replay | negative, or non-zero without `WithReplayTTL` |
| `WithReplayTTL(d)` | none | at or below zero, or below `max(3 × keepalive, 15s) + max(30s, WithReconnectDelay + 500ms)`, which is 75s at the defaults |
| `WithReplayMaxBytes(n)` | `64 × MaxFrameBytes` | below `MaxFrameBytes` |
| `WithReplyMaxEvents(n)` | `min(replay size, 256)` | negative, or above the replay size |
| `WithClientBuffer(n)` | `max(replay size, 256)` | at or below zero |
| `WithMaxClients(n)` | `0`, unlimited | never, and zero or negative means unlimited; the cap is per audience |
| `WithKeepalive(d)` | `15s` | below 1ms |
| `WithKeepaliveEvent(name)` | `sse:keepalive` | `message`, which a browser gives a frame with no name, a name other than the default with the `sse:` prefix, CR or LF in the name, a name that is not valid UTF-8, or one long enough that the hello could exceed `MaxFrameBytes`; `""` selects the `: keepalive` comment form |
| `WithBuild(id)` | `""`, the hello carries no `build` | not valid UTF-8, or long enough that the hello could exceed `MaxFrameBytes` |
| `WithReconnectDelay(d)` | `1500ms` | below 1ms |
| `WithWriteTimeout(d)` | `2 × keepalive` | at or below the keepalive |
| `WithLogger(l)` | `slog.Default()` at the moment of each line | never, and nil means the default, so the last one wins |
| `WithPresence(fn)` | none | never, and nil removes the hook |
| `WithErrors(r)` | `httpserver.WriteError` | never, and nil means the default, so the last one wins |

The replay size is the `WithReplay` capacity. A client that falls `WithClientBuffer` frames behind is reset as slow.

## Error answers

Every refusal the hub writes goes through one `ErrorResponder`, a function of the same shape as `httpserver.WriteError` with its code typed `errcode.Code`: `Serve`'s `streaming_unsupported`, `sse_unavailable` and `sse_scope`, `ScopeHandler`'s `scope_*` codes and `DigestHandler`'s `digest_*` codes. `WithErrors(r)` sets it, so an application with its own error catalog answers in its own words and with its own request id. With none, `httpserver.WriteError` writes the envelope.

`CodeSpecs()` returns each of those codes with the status the hub answers it with, a default remediation line and whether the refused request changed nothing (`NoEffect`, true only for `sse_unavailable`). It holds exactly the codes the package writes, so adding it to your catalog declares every code the hub can answer.

## Audiences and their replay buffers

An audience is every connection the hub serves under one grant, the set of topics its principal may read. Each audience has its own epoch, offsets and replay buffer. `Publish` appends a frame to the buffer of every audience whose grant matches its topic, and a broadcast to all of them. The hello's epoch, floor and head, each id, the replay, the position marks, the scope answer and the digest's position all come from the connection's own audience, so a frame on a topic outside a grant moves nothing that grant's connections read. Two grants are one audience when both are `All()` or both name the same topics; order and duplicates do not count, and the zero `Scope`, `Topics()` and `Topics("")` are one audience, broadcasts only. `All()` is its own audience.

Each audience's buffer is bounded three ways at once. `WithReplay` bounds the count, `WithReplayTTL` the age and `WithReplayMaxBytes` the encoded bytes. The oldest entries are evicted first. A frame's `Data` is shared by every buffer holding it, and each buffer charges the frame at its own id's width.

An audience exists from the first `Serve`, `Position`, `Snapshot` or digest under its grant, and its buffer holds only frames published after that. An audience with no connection is retired once it has had none for its replay lifetime: `WithReplayTTL` with replay on, otherwise the client's reconnect window. A sweep that runs once per keepalive interval while some audience has no connection retires it, so the hub holds an audience per distinct grant with a connection or used within one replay lifetime. The next use of a retired grant mints a fresh epoch, so its old cursors and positions answer `epoch_changed`. Retirement goes by each audience's own idle time, so one grant's traffic or churn never retires another. `WithMaxClients` caps each audience's connections, and another audience's never count. `ClientCount`, presence events and log lines are hub-wide and operator-only: no client reads them.

The TTL floor is the client's watchdog window plus its longest wait, which is its 30-second backoff cap or a longer `WithReconnectDelay` with the random part above it. That is the longest a healthy client can be away before it reconnects. A shorter TTL would evict frames a resuming client is entitled to.

`WithReplyMaxEvents` caps how many frames one reconnecting client may be sent, so a long replay cannot hold up a reconnect. It counts only the frames in the connection's scope. A resume that needs more gets the `gap_budget` verdict and no replay.

## Serving a stream

`(*Hub).Serve(w, r, grant, opts ...ServeOption)` subscribes one request whose principal may read `grant` and streams until the peer leaves, the request context ends, the client is reset as slow, a write fails, or the hub shuts down. It writes the response headers, the `retry:` field, the hello, the replay, the keepalives and the `sse:reset` frame.

The request context is the stream's lifetime. Each frame is admitted at the moment it leaves the connection's queue or its replay for the writer: every handshake part, replay frame, frame, keepalive, position mark, hook frame and `sse:reset`. Once the context is done, `Serve` admits nothing more and drops what is queued, and `Serve` on a context already done writes and subscribes nothing. A frame admitted before the end may finish within its write deadline, with the frames admitted before it in the same flush. Bytes net/http, the kernel or a proxy already accepted can still reach the client: the guarantee is the order of admission against the context's end at the server.

Run `Serve` under a context that ends with the principal's credential and view. On an httpwire Stream row behind access's Guard, that is the hold context the Guard returns: from httpwire v1.0.0-dev.56 on, a holding row runs only under that context, and an admission on a holding row that carries none is refused. sse runs no recheck of its own, so the hold is how a stream meets rules 2.10 and 3.11 of access's [app security standard][std]. From the access tag carrying AC4, access cancels a principal's holds synchronously, in the change's own call right after commit, and its periodic recheck, at least once per the shortest keepalive interval the app's streams use, covers what raises no event, such as a deadline or a rotation overlap's end. An app whose own object authorization narrows, a share withdrawn or a membership dropped, calls access's `EndHolds(userID)` right after its commit, and the reconnect takes the new view. Until your app pins that httpwire version and the access tag carrying AC4, it keeps its own stream recheck.

[std]: https://github.com/cplieger/access/blob/7ec1a84/docs/app-security-standard.md

Every write runs under `WithWriteTimeout`, and the deadline is cleared after it. A peer that stopped reading then ends its own connection, and the stream goroutine is not held. `Serve` answers 500 `streaming_unsupported` when no working write or read deadline is reachable through the `ResponseWriter`'s Unwrap chain, as it does for a missing flusher: net/http's HTTP/1.1 and HTTP/2 writers support both, and a wrapper that unwraps reaches them. The read deadline stays at the handshake flush's write deadline until that flush returns, so a client that never finishes its request body is disconnected within the write timeout; then `Serve` clears it, so a stream stays open on a server that sets `ReadTimeout`.

`Serve` finds an `http.Flusher` and the deadline setters through any `Unwrap()` chain of the `ResponseWriter`, and answers 500 `streaming_unsupported` when either is missing at every depth. It answers 503 `sse_unavailable` to a connection whose audience is at the client cap, or after `Shutdown`.

The grant is required: the topics the request's principal may read through your API, which the server derives from the principal. The connection hears broadcasts plus the grant's topics. `sse.All()` hears every topic, `sse.Topics("a", "b")` broadcasts plus `a` and `b`, and the zero `Scope` or `sse.Topics()` broadcasts only, so a forgotten grant hears nothing private. A broadcast reaches every connection of a hub, so a hub carries as broadcasts only what every principal it serves may read. A grant takes any topic: a set the server chooses is never encoded.

Derive the grant from the check your API runs for the same read, never from the kind of credential. For example, a hub that carries access's security log on the topic `security_log` grants `sse.Topics("security_log")` exactly when access's `(*Service).AdmitsSecurityLog(ctx, p)`, from the access tag carrying AC10, admits the principal, and the zero `Scope` otherwise.

A topic names one set of readers for the hub's life, and every frame retained on it stays readable by every grant admitted to that topic for its replay lifetime. Use stable recipient identifiers, such as a user, key or view ID, never a reusable name or slot. To reassign a topic, or to make its history private to fewer principals, use a fresh topic identifier, or retire the history under a fresh epoch: end the old holds, shut down the old hub, which resets every connection with `sse:reset` so each one reconnects, and serve the new view from a new `Hub`, whose epochs and buffers are fresh. A grant cannot correct a stale grant or a reassigned topic.

No topic filters a connect hook's frames, a broadcast or a digest's subjects, so your API's read check covers all three. A `WithOnConnect` hook writes only what the connection's principal may read, a broadcast carries only what every principal of the hub may read, and your digest `Resolver` answers `StatusForbidden` for each subject the caller may not read.

`Serve` takes three options:

- `WithRequestScope(owner)` lets the client narrow the connection's scope within its grant: the `SSE-Topics` header sets it at connect, absent being the whole grant, and the scope endpoint replaces it while the connection lives. Each is intersected with the grant, and a topic outside it is dropped, not refused. The hello carries the `conn` that names the connection. `owner`, typically the principal, is what the scope endpoint's `authorize` receives.
- `WithOnConnect(fn func(w *Writer, h Hello) error)` runs after the `retry:` field, the hello and the replay have been flushed, so the client's connect deadline never measures the hook. It receives the `Hello` the client received. It writes initial-state frames with `Writer.Event(name, data)`, each its own bounded write and flush, and none carries an id. An error from the hook ends the connection.
- `WithClientTag(tag)` sets the key your application groups clients by, carried on `PresenceEvent.Tag`. The empty string means no tag, so `r.Header.Get("SSE-Client")` can be passed through unconditionally. Any other value outside `[A-Za-z0-9_-]{1,64}` is treated as absent, with one Warn log line carrying the rejected value's length and class, never the value. A tag taken from a header is the client's own text, and it groups connections, so no log line of this package renders it. The same holds for the topic, which selects what a connection receives. A line names the connection by the client id the hub generated.

### Replacing a scope

`(*Hub).ScopeHandler(authorize func(r *http.Request, owner any) error) (http.Handler, error)` answers the scope requests [the wire contract](wire.md#scopes) describes. Mount it inside your authentication and cross-origin middleware, as `DigestHandler`. `authorize` refuses a caller that does not own the connection, so it judges ownership, never topics. A nil `authorize` returns an error wrapping `ErrConfig`.

A `WithRequestScope` connection narrowed below its grant gets position marks once a second, carrying its audience's head, so its cursor stays inside the replay buffer while frames outside its scope flow. A connection whose scope is its whole grant gets none.

## A stream without a hub

`NewWriter(w, r, writeTimeout)` starts an event stream on one request with no hub, for events that belong to that connection alone: no fan-out, cursor or replay. It sets the stream headers and writes and flushes the 200 under the deadline rule `Serve` follows, then returns the `Writer` a `WithOnConnect` hook receives. Each `Writer.Event(name, data)` is its own bounded write and flush, and no frame carries an id. A hubless `Writer` has no keepalive name, so it refuses a name with the `sse:` prefix or CR or LF, a name or data that is not valid UTF-8, and a frame above `MaxFrameBytes`.

`NewWriter`'s errors fall on either side of the commit:

- Before it commits anything, it returns an error wrapping `ErrStreamingUnsupported` when no flusher or no working write or read deadline is reachable, one wrapping `ErrConfig` for a `writeTimeout` at or below zero, or the cause of `r`'s context once that context is done, and `w` has seen no header. Write your own `streaming_unsupported` refusal for the first two, since a handler that returns having written nothing sends net/http's empty 200. Return silently on the cause: a cancelled hold can still have a connected peer, which must hear nothing more.
- Any other error is a transport failure after the 200 was committed. Return without writing, since a second status would land inside the event stream.

The stream lives as long as `r`'s context: once it is done, `Event` writes nothing and returns its cause. A `Writer` is valid only until its handler returns and is not safe for concurrent use, so one loop in the handler writes every frame, selecting on the request context and on your own shutdown signal. `http.Server.Shutdown` waits for active handlers and cancels no request context, so a hubless stream ends at shutdown only when that loop writes its last frame and returns.

`NewReader(r)` reads an event stream from Go, under the browser's event-stream grammar: each `Next` returns one dispatched `Frame`, its `ID`, `Event` and `Data`. It never holds more than `MaxFrameBytes` of one block plus a 64 KiB read buffer, whatever the peer sends. A block above `MaxFrameBytes` is `ErrFrameTooLarge` as soon as it passes the bound, a line that is not valid UTF-8 is `ErrInvalidUTF8`, EOF inside a block is `io.ErrUnexpectedEOF` and EOF between blocks is `io.EOF`; once `Next` returns an error, every later call returns it again. Where the TypeScript parser decodes invalid UTF-8 as U+FFFD, `Reader` refuses it, because every sse writer refuses it before writing. A `retry:` field and a block with no `data:` line dispatch nothing. To bound silence, start a watchdog before the first `Next`, since comment lines can arrive indefinitely without a frame, reset it on each frame, and close the response body when it fires, which unblocks `Next`.

## Publishing

`(*Hub).Publish(Event) error` appends the frame to the replay buffer of every audience whose grant matches its topic, at that audience's next offset, and sends it to every matching client without blocking. A client whose buffer is full is reset as slow and dropped. A frame on a topic no audience grants reaches no one and returns nil.

An `Event` with the empty `Topic` reaches every client. An empty `Name` writes no `event:` line, so a browser dispatches the frame as `message`.

Checks run in a fixed order before a frame is accepted:

1. A name that starts with `sse:` or holds CR or LF returns `ErrEventName`, a name that is not valid UTF-8 returns `ErrInvalidUTF8`, and a non-empty name that equals the configured keepalive name returns `ErrEventName`. The error never quotes the name, which can come from configuration.
2. `Data` that is not valid UTF-8 returns `ErrInvalidUTF8`.
3. A frame whose encoding with the widest legal id, `MaxOffset`'s 16 digits, is above `MaxFrameBytes` returns `ErrFrameTooLarge`. The limit is 1 MiB and includes the blank line that ends the frame. It depends on no audience's offset, so a frame reaches all of its audiences or none.

A refused frame consumes no offset and leaves every replay buffer untouched, before and after `Shutdown` alike. A valid frame after `Shutdown` is dropped and `Publish` returns nil. A nil `*Hub` is not usable: every method needs a hub from `New` or `MustNew`.

`Data` is UTF-8 text, split on CRLF, CR and LF into `data:` lines. The hub owns the slice from the call on, so marshal a fresh one for each publish. When a payload is too large, publish a small frame that tells the client to fetch it instead.

## Inspecting and stopping the hub

- `Position(grant)` returns the grant's audience's epoch, the oldest offset it can replay and the newest offset published to it, creating the audience when no connection has used the grant yet. It evicts expired entries first, so the floor a gauge reports is the floor a new subscription would be judged against.
- `Snapshot(grant)` returns a copy of the grant's audience's replay buffer, oldest first, with that audience's offsets and each entry's `Data` cloned, creating the audience as `Position` does. It is meant for diagnostics.
- `ClientCount()` counts subscribed clients and `QueuedFrames()` sums the frames waiting in their channels. Both are gauge sources.
- `Shutdown(ctx)` refuses new subscriptions, tells every client to write `sse:reset {"reason":"shutdown"}` and waits until the stream goroutines return, bounded by `ctx`. A nil answer means that no stream runs a `WithOnConnect` or `WithPresence` hook any more, the presence hook of a client that leaves included. Neither hook may call `Shutdown`, since it would wait for itself. A request that comes later is refused through `WithErrors`, so drain the HTTP server before you close what that responder uses. `Shutdown` returns `ctx.Err()` when `ctx` expires first. A later call waits on.

Per client, the `Shutdown` wait is the rest of a running `WithOnConnect` hook plus `max(write timeout, 250ms)`, and then its presence hook. With [httpserver](https://github.com/cplieger/go/tree/main/httpserver), call `Shutdown` from the `WithPreDrain` hook of `httpserver.Run`, so streams end before the HTTP server drains.

## Presence

`WithPresence(fn func(PresenceEvent))` installs one hook. It sees each arrival after its hello was flushed, and exactly one departure per arrival. It runs on the stream's own goroutine and never under the hub lock, so a slow hook delays only that stream. A panic in it is recovered and logged with the event's diagnostics. The panic value is never written to the log.

A `PresenceEvent` carries `At`, `Kind`, `Verdict`, `Cause`, `Write`, `Epoch`, `Tag`, `ClientID`, `Scoped` and `TopicCount`. `Epoch` is the connection's audience's. `Scoped` is false for a connection that receives everything, and `TopicCount` counts the topics its scope names. Both describe the scope at connect and do not follow a later scope request. `Kind` is `PresenceConnected` or `PresenceDisconnected`, the strings `connected` and `disconnected`. An arrival carries the hello's `Verdict`. A departure's `Cause` is one of five values:

- `closed`: the request context's end ended the stream: a frame refused at admission, a reset or a hook failure after the end, or the end itself.
- `dead`: a write admitted while the context was live failed. `Write` is `PresenceWriteKeepalive`, `PresenceWriteFrame` or `PresenceWriteHook`. net/http cancels the request context when a connection write fails, which does not turn this into `closed`.
- `evicted`: the client was reset as slow.
- `shutdown`: the hub shut down.
- `hook_failed`: the `WithOnConnect` hook returned an error.

On an `evicted` or `shutdown` departure whose reset frame could not be written, `Write` is `PresenceWriteReset`.

`ClientID` is minted per connection, so two tabs are two clients. `Tag` is the `WithClientTag` value your application groups them by.

`dead` reports that a socket died. It is not a liveness bound, because the kernel may take minutes to notice a dead peer. For liveness, have the client acknowledge keepalives, which the `alive` option of `createStream` does.

## Testing against the hub

`github.com/cplieger/go/sse/v3/ssetest` holds test helpers for code that uses the hub:

- `Serve(t, hub, grant, opts...)` starts an `httptest` server whose every request is served under `grant` and returns its URL.
- `ReadFrames(r, n)` parses dispatched frames off the wire in one call, through the parser behind `sse.Reader`, with its `MaxFrameBytes` bound and its refusals. A `retry:` field of ASCII digits comes back as a frame whose `Event` is `RetryEvent` (`sse:retry`), a name no hub can publish, followed by the block's data frame when it has one.
- `NewFrameReader(r)` returns a `FrameReader` whose `Read(n)` reads successive batches off one live stream through a single buffered reader. Use it when you read one stream more than once, because each `ReadFrames` call discards the bytes it read past frame `n`.
- `NewRecorder()` returns a `Recorder`, a `ResponseRecorder` whose deadline setters accept a deadline and enforce none, so `Serve` streams into it in process. A bare `httptest.NewRecorder()` answers "not supported" to both setters, so `Serve` into one answers 500.
