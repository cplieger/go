# Running the hub

This page covers every option and method of the Go hub, for anyone wiring it into a server. [The wire contract](wire.md) describes the bytes it writes.

## Building a hub

`New(opts ...Option)` returns a `*Hub`, or an error that wraps `ErrConfig` and names the option the hub could not honour. `MustNew` panics with that error, so a `recover` can match `ErrConfig` with `errors.Is`; it is for construction at package level in `main`. A nil option is skipped.

Each option refuses its own value at once. The rules that compare two options run once after every option is applied, so option order never changes the result. The defaults that depend on another option are derived at the same point. Those rules refuse five combinations:

- a hello that could exceed `MaxFrameBytes`, the frame cap the client enforces, from a long build or keepalive name
- a replay buffer without a TTL
- a TTL below the client's watchdog window plus its backoff cap
- a reply cap above the replay size
- a write timeout at or below the keepalive

| Option | Default | Refused |
| --- | --- | --- |
| `WithReplay(n)` | `0`, no replay | negative, or non-zero without `WithReplayTTL` |
| `WithReplayTTL(d)` | none | at or below zero, or below `max(3 × keepalive, 15s) + 30s`, which is 75s at the default keepalive |
| `WithReplayMaxBytes(n)` | `64 × MaxFrameBytes` | below `MaxFrameBytes` |
| `WithReplyMaxEvents(n)` | `min(replay size, 256)` | negative, or above the replay size |
| `WithClientBuffer(n)` | `max(replay size, 256)` | at or below zero |
| `WithMaxClients(n)` | `0`, unlimited | never, and zero or negative means unlimited |
| `WithKeepalive(d)` | `15s` | below 1ms |
| `WithKeepaliveEvent(name)` | `sse:keepalive` | CR or LF in the name, or long enough that the hello could exceed `MaxFrameBytes`; `""` selects the `: keepalive` comment form |
| `WithBuild(id)` | `""`, the hello carries no `build` | not valid UTF-8, or long enough that the hello could exceed `MaxFrameBytes` |
| `WithReconnectDelay(d)` | `1500ms` | below 1ms |
| `WithWriteTimeout(d)` | `2 × keepalive` | at or below the keepalive |
| `WithLogger(l)` | `slog.Default()` | never, and nil means the default, so the last one wins |
| `WithPresence(fn)` | none | never, and nil removes the hook |
| `WithErrors(r)` | `httpserver.WriteError` | never, and nil means the default, so the last one wins |

The replay size is the `WithReplay` capacity. A client that falls `WithClientBuffer` frames behind is reset as slow.

## Error answers

Every refusal the hub writes goes through one `ErrorResponder`, a function of the same shape as `httpserver.WriteError` with its code typed `errcode.Code`: `Serve`'s `streaming_unsupported`, `sse_unavailable` and `sse_scope`, `ScopeHandler`'s `scope_*` codes and `DigestHandler`'s `digest_*` codes. `WithErrors(r)` sets it, so an application with its own error catalog answers in its own words and with its own request id. With none, `httpserver.WriteError` writes the envelope.

`CodeSpecs()` returns each of those codes with the status the hub answers it with, a default remediation line and whether the refused request changed nothing (`NoEffect`, true only for `sse_unavailable`). It holds exactly the codes the package writes, so adding it to your catalog declares every code the hub can answer.

## The replay buffer

The hub keeps recent frames in memory, in one buffer bounded three ways at once. `WithReplay` bounds the count, `WithReplayTTL` the age and `WithReplayMaxBytes` the encoded bytes. The oldest entries are evicted first.

The TTL floor is the client's watchdog window plus its 30-second backoff cap. That is the longest a healthy client can be away before it reconnects. A shorter TTL would evict frames a resuming client is entitled to.

`WithReplyMaxEvents` caps how many frames one reconnecting client may be sent, so a long replay cannot hold up a reconnect. It counts only the frames in the connection's scope. A resume that needs more gets the `gap_budget` verdict and no replay.

## Serving a stream

`(*Hub).Serve(w, r, opts ...ServeOption)` subscribes one request and streams until the peer leaves, the request context ends, the client is reset as slow, a write fails, or the hub shuts down. It writes the response headers, the `retry:` field, the hello, the replay, the keepalives and the `sse:reset` frame.

Every write runs under `WithWriteTimeout`, and the deadline is cleared after it. A peer that stopped reading then ends its own connection, and the stream goroutine is not held. `Serve` answers 500 `streaming_unsupported` when no working write or read deadline is reachable through the `ResponseWriter`'s Unwrap chain, as it does for a missing flusher: net/http's HTTP/1.1 and HTTP/2 writers support both, and a wrapper that unwraps reaches them. The read deadline stays at the handshake flush's write deadline until that flush returns, so a client that never finishes its request body is disconnected within the write timeout; then `Serve` clears it, so a stream stays open on a server that sets `ReadTimeout`.

`Serve` finds an `http.Flusher` through any `Unwrap()` chain of the `ResponseWriter`. It answers 500 `streaming_unsupported` only when no flusher exists at any depth. It answers 503 `sse_unavailable` to a connection over the client cap or after `Shutdown`.

`Serve` takes five options. The first three set the connection's scope, and the last one applied wins:

- `WithTopic(t)` receives broadcasts plus the events published to topic `t`. The empty topic, the default, receives everything.
- `WithScope(s)` receives a scope the server chooses: `sse.All()` (or the zero `Scope`), `sse.Topics()` for broadcasts only, or `sse.Topics("a", "b")`. The client cannot change it.
- `WithRequestScope(owner)` takes the scope from the client's `SSE-Topics` header, and lets the scope endpoint replace it while the connection lives. The hello carries the `conn` that names it. `owner`, typically the principal, is what the scope endpoint's `authorize` receives. The client may ask for any topic on the hub, so an application that must keep a topic from a principal does not publish it on a hub that principal reads.
- `WithOnConnect(fn func(w *Writer, h Hello) error)` runs after the `retry:` field, the hello and the replay have been flushed, so the client's connect deadline never measures the hook. It receives the `Hello` the client received. It writes initial-state frames with `Writer.Event(name, data)`, each its own bounded write and flush, and none carries an id. An error from the hook ends the connection.
- `WithClientTag(tag)` sets the key your application groups clients by, carried on `PresenceEvent.Tag`. The empty string means no tag, so `r.Header.Get("SSE-Client")` can be passed through unconditionally. Any other value outside `[A-Za-z0-9_-]{1,64}` is treated as absent, with one Warn log line carrying the rejected value's length and class, never the value. A tag taken from a header is the client's own text, and it groups connections, so no log line of this package renders it. The same holds for the topic, which selects what a connection receives. A line names the connection by the client id the hub generated.

### Replacing a scope

`(*Hub).ScopeHandler(authorize func(r *http.Request, owner any) error) (http.Handler, error)` answers the scope requests [the wire contract](wire.md#scopes) describes. Mount it inside your authentication and cross-origin middleware, as `DigestHandler`. `authorize` refuses a caller that does not own the connection, so it judges ownership, never topics. A nil `authorize` returns an error wrapping `ErrConfig`.

A connection whose scope is not everything gets position marks once a second, so its cursor stays inside the replay buffer while out-of-scope traffic flows. A connection that receives everything for its whole life gets none.

## Publishing

`(*Hub).Publish(Event) (uint64, error)` assigns the next offset, appends the frame to the replay buffer and sends it to every matching client without blocking. A client whose buffer is full is reset as slow and dropped.

An `Event` with the empty `Topic` reaches every client. An empty `Name` writes no `event:` line, so a browser dispatches the frame as `message`.

Checks run in a fixed order before a frame is accepted:

1. A name that starts with `sse:` or holds CR or LF returns `ErrEventName`, and so does a non-empty name that equals the configured keepalive name. The error never quotes the name, which can come from configuration.
2. `Data` that is not valid UTF-8 returns `ErrInvalidUTF8`.
3. An encoded frame above `MaxFrameBytes` returns `ErrFrameTooLarge`. The limit is 1 MiB and includes the blank line that ends the frame.

A refused frame consumes no offset and leaves the replay buffer untouched, before and after `Shutdown` alike. A valid frame after `Shutdown` is dropped with `(0, nil)`. A nil `*Hub` is not usable: every method needs a hub from `New` or `MustNew`.

`Data` is UTF-8 text, split on CRLF, CR and LF into `data:` lines. The hub owns the slice from the call on, so marshal a fresh one for each publish. When a payload is too large, publish a small frame that tells the client to fetch it instead.

## Inspecting and stopping the hub

- `Position()` returns the epoch, the oldest offset the hub can replay and the newest offset published. It evicts expired entries first, so the floor a gauge reports is the floor a new subscription would be judged against.
- `Snapshot()` returns a copy of the replay buffer, oldest first, with each entry's `Data` cloned. It is meant for diagnostics.
- `ClientCount()` counts subscribed clients and `QueuedFrames()` sums the frames waiting in their channels. Both are gauge sources.
- `Shutdown(ctx)` refuses new subscriptions, tells every client to write `sse:reset {"reason":"shutdown"}` and waits until the stream goroutines return, bounded by `ctx`. It returns `ctx.Err()` when `ctx` expires first.

Per client, the `Shutdown` wait is the rest of a running `WithOnConnect` hook plus `max(write timeout, 250ms)`. With [httpserver](https://github.com/cplieger/go/tree/main/httpserver), call `Shutdown` from the `WithPreDrain` hook of `httpserver.Run`, so streams end before the HTTP server drains.

## Presence

`WithPresence(fn func(PresenceEvent))` installs one hook. It sees each arrival after its hello was flushed, and exactly one departure per arrival. It runs on the stream's own goroutine and never under the hub lock, so a slow hook delays only that stream. A panic in it is recovered and logged with the event's diagnostics. The panic value is never written to the log.

A `PresenceEvent` carries `At`, `Kind`, `Topic`, `Verdict`, `Cause`, `Write`, `Epoch`, `Tag`, `ClientID`, `Scoped` and `TopicCount`. `Topic` is the `WithTopic` value. `Scoped` is false for a connection that receives everything, and `TopicCount` counts the topics its scope names. All three describe the scope at connect and do not follow a later scope request. `Kind` is `PresenceConnected` or `PresenceDisconnected`, the strings `connected` and `disconnected`. An arrival carries the hello's `Verdict`. A departure's `Cause` is one of five values:

- `closed`: the request context ended.
- `dead`: a write failed with the socket still open. `Write` is `PresenceWriteKeepalive`, `PresenceWriteFrame` or `PresenceWriteHook`.
- `evicted`: the client was reset as slow.
- `shutdown`: the hub shut down.
- `hook_failed`: the `WithOnConnect` hook returned an error.

On an `evicted` or `shutdown` departure whose reset frame could not be written, `Write` is `PresenceWriteReset`.

`ClientID` is minted per connection, so two tabs are two clients. `Tag` is the `WithClientTag` value your application groups them by.

`dead` reports that a socket died. It is not a liveness bound, because the kernel may take minutes to notice a dead peer. For liveness, have the client acknowledge keepalives, which the `alive` option of `createStream` does.

## Testing against the hub

`github.com/cplieger/go/sse/v3/ssetest` holds test helpers for code that uses the hub:

- `Serve(t, hub, opts...)` starts an `httptest` server for a hub and returns its URL.
- `ReadFrames(r, n)` parses dispatched frames off the wire in one call, through the parser behind `sse.Reader`, with its `MaxFrameBytes` bound and its refusals. A `retry:` field of ASCII digits comes back as a frame whose `Event` is `RetryEvent` (`sse:retry`), a name no hub can publish, followed by the block's data frame when it has one.
- `NewFrameReader(r)` returns a `FrameReader` whose `Read(n)` reads successive batches off one live stream through a single buffered reader. Use it when you read one stream more than once, because each `ReadFrames` call discards the bytes it read past frame `n`.
- `NewRecorder()` returns a `Recorder`, a `ResponseRecorder` whose deadline setters accept a deadline and enforce none, so `Serve` streams into it in process. A bare `httptest.NewRecorder()` answers "not supported" to both setters, so `Serve` into one answers 500.
