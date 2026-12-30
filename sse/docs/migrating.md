# Upgrading

This page lists, newest first, what each release of sse asks you to change. A release not listed here needs no change on your side. To see the steps between two pins, run `git diff sse/v3.0.0-dev.<old>..sse/v3.0.0-dev.<new> -- sse/docs/migrating.md`.

## The message of a log line is a name

Each message was a sentence that began with `sse:`. It is a name now, and what the sentence said beyond the name stands in the new field `detail`, where the name does not say it by itself. The level and the other fields are as before, but for two new fields of `sse.presence.panicked`: `panic_type` and `stack`. If a test, an alert or a log query of yours looks for an old message, look for the name. [Log lines](logs.md) says when each one comes.

| Old message | Name |
| --- | --- |
| `sse: client cap reached` | `sse.client.cap_reached` |
| `sse: client connected` | `sse.client.connected` |
| `sse: client disconnected` | `sse.client.disconnected` |
| `sse: evicting slow client` | `sse.client.evicted` |
| `sse: client reset` | `sse.client.reset` |
| `sse: client tag rejected` | `sse.client.tag_rejected` |
| `sse: connect hook failed` | `sse.connect.hook_failed` |
| `sse: connect scope refused` | `sse.connect.scope_refused` |
| `sse: Last-Event-ID rejected` | `sse.cursor.rejected` |
| `sse: digest body malformed` | `sse.digest.body_malformed` |
| `sse: digest body over cap` | `sse.digest.body_too_large` |
| `sse: digest content type refused` | `sse.digest.content_type_refused` |
| `sse: digest epoch mismatch` | `sse.digest.epoch_mismatched` |
| `sse: digest method refused` | `sse.digest.method_refused` |
| `sse: digest request invalid` | `sse.digest.request_invalid` |
| `sse: digest resolver failed` | `sse.digest.resolver_failed` |
| `sse: digest resolver output does not match request` | `sse.digest.resolver_mismatched` |
| `sse: peer disconnected` | `sse.peer.disconnected` |
| `sse: presence hook panicked` | `sse.presence.panicked` |
| `sse: scope caller refused` | `sse.scope.caller_refused` |
| `sse: scope refused` | `sse.scope.refused` |
| `sse: shutdown deadline expired` | `sse.shutdown.unfinished` |
| `sse: stream write failed` | `sse.stream.write_failed` |
| `sse: response writer cannot flush or bound its writes; streaming refused` | `sse.writer.unsupported` |

## The change feed is gone

An app that uses no change feed changes nothing: the hub, `createStream`, `createWorkerHost` and `attachToWorker` stay as they are. An app with the change feed uses httpwire's [live lists](https://github.com/cplieger/go/blob/dev/httpwire/docs/live-lists.md) in its place. The steps further down this page that name the feed are for the versions before this one.

1. Take the steps in [httpwire's upgrade page](https://github.com/cplieger/go/blob/dev/httpwire/docs/migrating.md) for each list a page showed through `createFeed`.
2. Remove every import of `github.com/cplieger/go/sse/v3/feedwire`, `@cplieger/sse/feed` and `@cplieger/sse/feed/worker`. The package and both entries no longer exist.
3. Remove the `@cplieger/sse/feed/worker` script from your bundle's entries.
4. If the same stream carries events of your own, take `feed.onFrame` out of your `onFrame` and `retainListening` out of your worker script. `createWorkerHost` still takes a `retain` function of your own.
5. On that stream, call `reset(change)` on what `attachToWorker` returned wherever your page called `feed.reset(change)` for an account change, with the same `change`. The feed passed that call on. Without it, the page keeps the connection of the account it has left.
6. On the server of that stream, take the `listening` frame out of your `WithOnConnect` hook, and stop publishing `changed` and `listening` events. If the hook writes nothing else, remove it. Your own events and the rest of the hub stay as they are.
7. If nothing else in your app uses sse, remove the Go module and the npm package.

## The hub and the client close their small gaps

### Server

1. `Shutdown` returns nil only when the presence hook of the last client has ended too. If that hook waits for something your shutdown ends later, end that first. Move a call of `Shutdown` out of a presence hook, where it would wait for itself.
2. `WithKeepaliveEvent("message")` is refused. Give the keepalive a name of its own, or none.
3. `PresenceEvent.ClientID` is unique in the process, also with several hubs. It does not start at 1 for each hub any more.
4. A hub without `WithLogger` writes to the logger that is the default at that moment. A `slog.SetDefault` after `New` reaches it now.
5. With a `WithReconnectDelay` of more than 29.5 seconds, `WithReplayTTL` has to be longer by as much, or `New` refuses it. A client could stay away longer than the frames it needed.

### Page

1. A stream or a digest that is answered with a redirect is a failed request, so a sign-in page in between is not followed. Answer 401 where a sign-in is gone: only that is `auth_lost`.
2. After a stream that ended early, the client waits the server's `retry` and a random part above it. Before, all tabs came back at the same moment after a restart. A test with a fixed clock has to allow for that part.
3. A frame whose `id` is malformed or of another epoch ends the connection. The next one presents no cursor, and your `revalidate` gets a full run (`ctx.full` is true). Before, the frame was dropped and the page went on without it. A server that writes `id` lines of its own on this stream leaves them out.
4. `createDigestClient` throws a `RangeError` for a `maxSubjects` that is not a positive whole number, and `timeoutMs` bounds the answer's body too.

## A feed reads a failed list again by itself

1. A `read` that fails is made again on the stream's reconnect curve, 500 ms doubling to 30 s with jitter, until one succeeds or its subscription stops. Before, a list that heard no further frame stayed as it was. Remove a retry of your own around `sink.read`, and let a screen that shows an error take the rows a later read brings.
2. A read whose position is on another epoch than the source's is made again on that curve too, from the second one after a `listening` frame on.
3. A `catchUp` answer is checked before a sink sees a row. One with a wrong `source`, `epoch`, `rev`, `full`, `signals`, or a list of the wrong form under `upserts` or `removed`, `null` included, is reported with `reportError`, and its lists are read in full. A server of your own answers `{}` and `[]` where it has nothing.
4. A tab that slept until the shared worker gave its line up gets the current floors, the state of the stream and a missed `auth_lost` record when it wakes. Before, it could keep a deleted row, or show a connection that had ended.
5. `retainListening` marks its frame as lost when a `changed` frame is on another epoch than its source's. A tab that attaches then reconnects the stream once.
6. A server that answers a read or a catch-up from before a change a frame has named is asked again on the reconnect curve. Before, it was asked again at once, without end.
7. A connection that names a source under a new epoch clears its lists also after a frame that could not be read. Before, rows the person may no longer see stayed until the next read succeeded.
8. With `deliver`, the retained frame goes only to a tab whose scope draws it.
9. A page that the browser restored while it was hidden joins the shared worker again when it becomes visible. Before, it could stay without a stream.
10. The worker host and the tab drop a port message of the wrong form. If a test posts messages by hand, give each member its type.

## A feed's `listening` frame carries the version of the API as a number

httpwire's `Wire-Version` is a number such as `3.4` from [its version numbers](https://github.com/cplieger/go/blob/dev/httpwire/docs/migrating.md#an-api-has-a-version-number-in-place-of-a-fingerprint) on, and `wire` in a `listening` frame is the same number. Take both versions in one update.

1. Set `feedwire.Listening.Wire` to the table's version, `api.Table().Version.String()`, where you set `httpwire.WireVersion(doc)`. `EncodeListening` refuses any other text.
2. In `onWire`, compare with `apiVersionServes` from `@cplieger/httpwire`, and ask for a reload only when the server no longer serves the page. A page used to ask for one after every change of the document.
3. The feed's format is now 2 (`feedwire.Version` and `FEED_VERSION`). Regenerate the client's constants and take this module and `@cplieger/sse` at one version, else `createFeed` throws `FeedVersionMismatch`.
4. Server and page update together. A page of the version before does not know the new form: it reads such a frame as damaged and connects again, so say in the release note that an open page has to be reloaded by hand.

## A page that threw on a frame reads its state in full

1. A page whose `onFrame` throws now gets a full run (`ctx.full` is true). Before, it got a digest, which can call the page's state current when the version of the missed frame was already recorded. Your `revalidate` must read the state whole when `ctx.full` is true, as it does after an attach.
2. In the shared worker only the tabs that threw are asked, and every one of them is. Before, the first such tab of a connection made the worker run one digest for all tabs, which left a tab behind when another one had taken the frame. Your host's `revalidate(ctx, tabs)` runs as before, and `tabs` holds those tabs only.
3. A page that goes on throwing reads on the reconnect curve, one run at a time. A run that fails or times out is retried on that curve, and the connection stays open. In the shared worker `frame_rejected` is reported at most once for each connection.
4. A tab that answers a shared run as failed, or does not answer it in time, is asked again for its whole state. Before, the version another tab had recorded in that run could keep it behind.
5. A tab's open run is aborted when the tab calls `reset` or `detach`, loses its worker, or when the worker gives the run up. At `revalidateTimeoutMs` it is answered as failed even where your body ignores the signal.

## sse builds on httpserver/v3 v3.0.0-dev.56 and jsonx/v2

1. sse requires httpserver/v3 `v3.0.0-dev.56`, whose `DecodeJSONInto` names each refusal with `DecodeRefusalError`, and `github.com/cplieger/go/jsonx/v2`. Where your code reads an error from `DecodeJSONInto`, take httpserver's steps in [DecodeJSONInto names each refusal with DecodeRefusalError](../../httpserver/docs/migrating.md#decodejsoninto-names-each-refusal-with-decoderefusalerror). The digest and scope endpoints answer the same refusals as before.

## A feed option refusal names the option, never its value

1. `createFeed`'s `RangeError` for a bad `stream.worker`, `stream.path`, `logged` name or `kinds` entry, and `watch`'s for an undeclared kind, name the option (`stream.worker`, `logged[1]`, `kinds entry 0`) and the rule, never the value, since a worker URL can carry credentials. The feed worker's refusal of its `stream` query parameter names the parameter only. A test that matched the value in the message matches the option instead.

## A feed marks the reads it starts on its own passive

Decided by vote R-1 (ruling 15305).

1. `FeedSink.read` takes a third argument, `{ passive: boolean }`: false for `watch`'s first read and for `reread()`, true for every read the feed starts on its own. Send a passive read with httpwire's `Wire-Passive: ?1` (`PASSIVE_HEADER` from `@cplieger/httpwire`), and send every `catchUp` request with it, so a server that tracks a person's activity counts these reads as polls. A sink that ignores the argument still type-checks, and its reads count as activity.

## Upgrading to v3.0.0-dev.6

These changes ship in `sse/v3.0.0-dev.6`, the Go module and `@cplieger/sse` `3.0.0-dev.6` together, so move both halves in one change. An app still on `sse/v2` takes the v3.0.0-dev.1 steps below first.

New, and needing no change: `NewWriter`, `NewReader`, `Frame` and `ErrStreamingUnsupported` ([A stream without a hub](hub.md#a-stream-without-a-hub)), `Feed.onDelivered(listener)`, `Feed.reset(change)`, which every tab calls from its transport's account-change announcement with that change's generation, and `TabAttachment.reset(change)` ([web/README.md](../web/README.md)).

### The Go hub

1. `Serve` takes the connection's grant, the topics its principal may read through your API, as its third argument: `hub.Serve(w, r, sse.All())` or `hub.Serve(w, r, sse.Topics(userID))`. Derive it on the server from the principal ([Serving a stream](hub.md#serving-a-stream)). `ssetest.Serve(t, hub, grant, opts...)` takes it too.
2. The zero `Scope` now means broadcasts only, where it meant every topic. Pass `sse.All()` where every topic of the hub may reach every principal it serves.
3. `WithTopic`, `WithScope` and `PresenceEvent.Topic` are gone. What `WithTopic(t)` named with a nonempty `t` is the grant `sse.Topics(t)`. `WithTopic("")` named every topic: replace it with `sse.All()` where the handler meant every topic, never with `sse.Topics("")`, which hears broadcasts only. What `WithScope(s)` named is the grant `s`. Update a presence consumer that read `Topic`.
4. Under `WithRequestScope`, the scope the client asks for is intersected with the grant, and a topic outside the grant is dropped, not refused. Have your tabs ask within their grant.
5. Each grant is its own audience, with its own epoch, offsets and replay buffer. `Position(grant)` and `Snapshot(grant)` take the grant, and `DigestHandler(grant, resolve, opts...)` takes a `func(*http.Request) sse.Scope` that returns the caller's grant, the one its `Serve` uses. A nil grant function is `ErrConfig`.
6. An audience's buffer holds only frames published after the audience exists. Where a gauge or a test reads frames before any connection, create the audience right after `New` with a `Position(grant)` call.
7. An audience with no connection for its replay lifetime retires (`WithReplayTTL`, or the client's reconnect window with replay off), and its next use mints a fresh epoch, which a client reads as `epoch_changed`. A test whose fake clock passes that lifetime with no connection open loses its audience and the frames in it: keep an `ssetest.Serve` connection open across the wait, or stay inside one lifetime.
8. `Publish` returns only an error. Drop the discarded offset.
9. `WithMaxClients` caps each audience's connections, where it capped the hub's.
10. `Publish` sizes every frame with `MaxOffset`'s 16-digit id, so the largest frame it accepts is up to 15 bytes smaller than before. Larger ones return `ErrFrameTooLarge`.
11. Position marks go only to a `WithRequestScope` connection narrowed below its grant.
12. An event name that is not valid UTF-8 returns `ErrInvalidUTF8` from `Publish` and `Writer.Event`. `New` refuses `WithKeepaliveEvent` with a name that is not valid UTF-8, or that carries the `sse:` prefix and is not the default `sse:keepalive`, with `ErrConfig`.

### The stream's lifetime

1. A stream lives exactly as long as its request's context. `Serve` admits no frame, keepalive, mark or `sse:reset` once the context is done, and drops what is queued and the rest of a replay. `Serve` on a context that is already done writes nothing and subscribes nothing.
2. Run `Serve` under a context that ends with the principal's credential and view: on an httpwire Stream row behind access's Guard, the hold context, which httpwire guarantees on every holding row from v1.0.0-dev.56 on. From the access tag carrying AC4, that context ends on any change to the principal's credential or view, on `EndHolds(userID)` and at access's periodic recheck. Keep your own stream recheck until you pin both tags, and call `EndHolds(userID)` after a commit that narrows your own object authorization ([Serving a stream](hub.md#serving-a-stream)).
3. A departure's `Cause` is `closed` whenever the context's end caused it, a connect hook that fails after the end included, where that reported `hook_failed`. A write admitted while the context was live that then fails stays `dead`, though net/http cancels the request context on that failure.
4. A test that serves under an already-cancelled context to read the handshake synchronously now gets nothing, whatever it serves into. Move it onto a live stream: `ssetest.Serve` with `ssetest.NewFrameReader`, or `ssetest.NewRecorder()` inside a `synctest` bubble, cancelling the context after `synctest.Wait`. A refusal such as the 400 `sse_scope` is then served on a live context too.

### Writers and deadlines

1. `Serve` answers 500 `streaming_unsupported` when no working write or read deadline is reachable through the `ResponseWriter`'s Unwrap chain, as it does for a missing flusher, where it streamed unbounded. A bare `httptest.NewRecorder()` is such a writer: serve into `ssetest.NewRecorder()` in process. A wrapper of your own unwraps to the writer beneath.
2. `ssetest.Recorder`'s deadline setters accept a deadline and enforce none, where they answered `http.ErrNotSupported`.
3. The Warn `sse: response writer does not support write deadlines; streams run unbounded` and the Debug `sse: clear read deadline` lines are gone, and the Error line `sse: response writer cannot flush; streaming refused` now reads `sse: response writer cannot flush or bound its writes; streaming refused`. Update a log query on either.
4. `Serve` holds the read deadline through the handshake flush, so a client that never finishes its request body is disconnected within the write timeout. Nothing changes in your code.

### ssetest's reader

1. `ReadFrames`, `FrameReader` and `Recorder.Frames` parse with the parser behind `sse.Reader`: a block above `MaxFrameBytes` returns `sse.ErrFrameTooLarge` and a line that is not valid UTF-8 `sse.ErrInvalidUTF8`. `ReadFrames` and `FrameReader` return `io.ErrUnexpectedEOF` for EOF inside a block, where a partial block at EOF was dropped; `Recorder.Frames` still drops a block not yet closed, since the stream may still be writing it. Errors latch.
2. A block holding both a `retry:` field and `data:` returns the `RetryEvent` frame, then its data frame, where the data frame was dropped. A `retry:` value that is not all ASCII digits is ignored, so it returns no `RetryEvent` frame.

### The TypeScript client

1. The `open` `StreamState` carries `build: string | null`, the build its hello announced. A test that builds an `open` `StreamState` literal adds it. Read `state().build` in your `open` handler where you read the build before your reads.
2. A feed the app attaches itself, with `reconnect` in place of `stream`, also takes `reset: (change) => link.reset(change)`, which `Feed.reset(change)` calls; `reconnect` keeps the cursor and is called only to recover lost track.
3. `FeedSink.stale()` is now `read(seed, signal)`, and a sink implements `clear()`. `watch(kind, sink)` loses its `seed` parameter and starts the first read itself, so move your first load into the sink's `read`, and `Subscription.seed` becomes `reread()`, for a screen's Retry. The sink calls `seed` with every page's headers, passes `signal` to its requests and commits no row once it aborted.
4. A paged read pages by keyset or over a stable snapshot, or restarts an offset traversal when the collection changes during it, and stages pages by key until the read succeeds.
5. A read is positioned at its lowest seed. A read that rejects after a seed has failed. A subscription read during a catch-up takes none of that catch-up's answer. A read with no position that heard a frame is read again once. A connection's `listening` frame that omits a source, or names it under a new epoch, aborts that source's reads, drops its catch-up and calls `clear()` on its sinks.

6. `reset(change)` abandons the in-flight `revalidate` run as `stop()` does: its `signal` aborts and its answer, a 401 included, is dropped, and the run stays owed for the next hello. `RevalidateContext.signal` is aborted by `stop()`, at the timeout and by a reset; `reconnect()` and `reconnect({ resetCursor: true })` still leave it running. A `revalidate` body that passes `signal` to its requests needs no change.
7. Serve the worker script under a content-hashed URL, as webbundle does, so a tab never attaches to a host from an older build, which would never confirm its `reset(change)`.

### In marotte

marotte takes the v3.0.0-dev.1 steps, then:

- The Go hub: `Serve(w, r, sse.All(), sse.WithRequestScope(...), ...)` in `internal/agent/sse.go`, its two `Publish` calls without the offset, `Position(sse.All())` at its 140 `Position()` sites (one in `runtime.go`, the rest in its tests), `Snapshot(sse.All())` at its 17 test sites (`sse_test.go` 7, `shared_test.go` 2, `agent_terminal_output_test.go` 2, `model_switch_effort_test.go` 2, and one each in `agent_ignore_test.go`, `agent_terminal_test.go`, `live_settings_test.go` and `session_reopen_test.go`), `DigestHandler` with a grant function returning `sse.All()` in `digest.go`, and one `Position(sse.All())` right after `sse.MustNew` in `runtime.go`. With no tab connected for a replay lifetime, that audience retires and returns on a fresh epoch.
- The stream's lifetime, step 4: `hookOnlyContext` in `sse_budget_test.go` is an already-done context, so its tests move onto a live stream and the helper goes: `TestPresenceHook_ForwardsConnectAndDisconnectWithTheTag` (`alive_route_test.go`), the `SSE-Topics` refusal table in `sse_scope_test.go`, `TestHandleSSE_ReplaysSinceLastEventID`, `TestHandleSSE_AResumePastTheReplyCapIsAGap` and the `Last-Event-ID` push table in `sse_test.go`, `TestHandleSSE_ReplaysTheSteerRows` (`steer_buffer_test.go`) and `coldConnectAs` (`sse_budget_test.go`).
- Writers and deadlines, step 1: the live-context sites serve into `ssetest.NewRecorder()`: `TestHandleSSE_KeepaliveIsANamedIDLessFrameOutsideTheRing` (`sse_test.go`), `connectPage` (`bridge_v3_hostreq_test.go`) and `serveConnect`'s recorder for `liveConnectAs` (`sse_budget_test.go`). `TestHandleSSE_RejectsNonFlusher` keeps its 500.
- The TypeScript client, step 1: the `open` state literal in `static-src/sse-adapter.test.ts` adds `build`, and the `open` handler reads `state().build`.

## Upgrading to v3.0.0-dev.1

These changes ship first in `sse/v3.0.0-dev.1`. The highest stable tag is `sse/v2.2.1`.

1. The module path is now `github.com/cplieger/go/sse/v3`. Rewrite every import of `github.com/cplieger/go/sse/v2`, `github.com/cplieger/go/sse/v2/feedwire` and `github.com/cplieger/go/sse/v2/ssetest` to the `/v3` path, then run `go get github.com/cplieger/go/sse/v3@v3.0.0-dev.1` and `go mod tidy`.
2. `CodeSpecs` returns `map[errcode.Code]errcode.Spec` from `github.com/cplieger/go/errcode`, in place of `map[httpserver.ErrorCode]httpserver.CodeSpec`. Retype a variable or a merge loop that holds its result. The entries are unchanged.
3. `WithErrors` takes an `sse.ErrorResponder`, declared by this package, in place of an `httpserver.ErrorResponder`. Its signature is `func(w http.ResponseWriter, r *http.Request, status int, code errcode.Code, msg string)`. `sse.WithErrors(httpserver.WriteError)` compiles against `github.com/cplieger/go/httpserver/v3` at `v3.0.0-dev.2` or later. A responder of your own takes its code as `errcode.Code`, and a variable declared as `httpserver.ErrorResponder` is converted with `sse.ErrorResponder(r)`.
4. The presence-hook `sse: presence hook panicked` Error line no longer carries the panic value. The message and the event diagnostics stay. Update a log query on the `panic` attribute.
5. No log line carries a connection's topic or client tag: `WithTopic` selects what a connection receives and `WithClientTag` groups connections, so both are the application's routing operands. Every line that named one now names the connection by its generated `client_id` instead: `sse: client connected`, `sse: client disconnected`, `sse: client reset`, `sse: peer disconnected`, `sse: evicting slow client`, `sse: stream write failed`, `sse: connect hook failed` and `sse: presence hook panicked`. Update a log query on `topic` or `tag`.
6. These lines no longer render the underlying error: `sse: connect hook failed`, `sse: scope caller refused`, `sse: digest resolver failed`, `sse: digest body malformed`, `sse: stream write failed`, `sse: response writer does not support write deadlines` and `sse: clear read deadline` report the failure, its counts and the connection, and drop the `error` attribute. `sse: stream write failed` keeps `write`, the phase that failed, `write_timeout`, whether the deadline fired, and `client_id`. A connect hook whose own write fails takes that line, so its error no longer reaches a log either. Your callback's error is your text to log where you build it, with whatever redaction you apply.
7. The `sse: digest resolver output does not match request` Error line carries its `class` and counts alone: the mismatched subject's `kind` and `ref` are gone, since both are your own routing text.
8. No digest line carries a value the requesting client chose: `sse: digest method refused` drops `method` and `sse: digest epoch mismatch` drops `request_epoch`, keeping the hub's own `epoch`. Update a log query on either attribute.
9. A refused option names the option and the rule, never the value you passed: `New(WithReplay(-1))` reads `sse: incoherent configuration: WithReplay is negative`, and the cross-option refusals (`WithReplay` without `WithReplayTTL`, a `WithReplayTTL` below the watchdog floor, a `WithWriteTimeout` at or below `WithKeepalive`, a `WithReplyMaxEvents` above `WithReplay`, a hello above `MaxFrameBytes`) read the same way. `MustNew` panics with it, and `errors.Is(err, ErrConfig)` is unchanged. Update a test matching a number in one of these messages.
