# Log lines

This page lists every line sse writes, for whoever reads an app's log or builds an alert on it. The lines go to the logger you pass with `WithLogger`, and to `slog.Default()` without one.

The message of a line is a name that never changes with the case. The field `detail` says what the line means for you. It is left out where the name says it by itself. `client_id` names one connection, and is a number the hub gives. No line holds a topic, a client's tag or the value of a panic.

| Line | Level | When | Fields |
| --- | --- | --- | --- |
| `sse.client.connected` | Debug | The hub registered a client, before anything is written to it | `epoch`, `verdict`, `head`, `floor`, `replayed`, `client_id`, `scoped`, `topic_count`, `clients` |
| `sse.client.disconnected` | Debug | The hub let go of a client, for whatever reason | `client_id`, `clients` |
| `sse.client.evicted` | Warn | A client's queue was full, so the hub set its stream to end | `client_id`, `queued`, `head`, `detail` |
| `sse.client.reset` | Debug | The hub ended a stream and tried to write `sse:reset`. `reset_unwritten` is true where that failed | `reason`, `reset_unwritten`, `client_id` |
| `sse.client.cap_reached` | Info | A client was refused because its audience had reached `WithMaxClients`. `clients` counts those of the whole hub a moment later | `clients`, `max`, `detail` |
| `sse.client.tag_rejected` | Warn | A client's tag has a wrong form and was left out | `length`, `class`, `detail` |
| `sse.peer.disconnected` | Debug | A stream ended because the context of its request did, such as when the client goes away | `client_id` |
| `sse.connect.scope_refused` | Debug | A client's `SSE-Topics` is of a wrong form, and the client was refused with `sse_scope` | `error` |
| `sse.connect.hook_failed` | Warn | The function given to `WithOnConnect` returned an error of its own | `epoch`, `verdict`, `client_id`, `detail` |
| `sse.cursor.rejected` | Debug | A client sent a `Last-Event-ID` that is no cursor | `length`, `error`, `detail` |
| `sse.writer.unsupported` | Error | The response writer is no `http.Flusher` or does not take a write or a read deadline, once for each hub. A `FlushError` alone is not enough. A wrapper whose own method fails has to forward it, or to leave it out and have `Unwrap` | `writer`, `detail` |
| `sse.stream.write_failed` | Debug | A write to a client failed or took too long, or a deadline could not be set or cleared, and its stream ended | `write`, `write_timeout`, `client_id`, and `reason` and `reset_unwritten` if the hub was ending the stream |
| `sse.scope.caller_refused` | Debug | The function given to `ScopeHandler` refused the caller | none |
| `sse.scope.refused` | Debug | The topics a caller sent to `ScopeHandler` are of a wrong form | `error` |
| `sse.presence.panicked` | Error | The presence hook panicked | `kind`, `cause`, `write`, `verdict`, `epoch`, `client_id`, `panic_type`, `stack`, `detail` |
| `sse.shutdown.unfinished` | Warn | The context of `Shutdown` ended before all streams did | `remaining`, `detail` |
| `sse.digest.method_refused` | Debug | A digest request was no `POST` | none |
| `sse.digest.content_type_refused` | Debug | A digest request's `Content-Type` could not be read as `application/json` | `length` |
| `sse.digest.body_too_large` | Debug | A digest request's body was over the limit | `max_body` |
| `sse.digest.body_malformed` | Debug | A digest request's body was no JSON of the right form | none |
| `sse.digest.request_invalid` | Debug | A digest request broke a rule | `rule` |
| `sse.digest.epoch_mismatched` | Debug | A digest request is of another epoch, and the answer tells the client to fetch everything again | `epoch`, `detail` |
| `sse.digest.resolver_failed` | Warn | The `Resolver` returned an error, and the answer tells the client to fetch everything again | `subjects`, `detail` |
| `sse.digest.resolver_mismatched` | Error | The `Resolver` left out a subject, gave one twice or gave another one, or an unknown status. The answer tells the client to fetch everything again | `class`, `request_subjects`, `resolver_states`, `detail` |
