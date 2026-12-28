A connection can break after the server ran a write and before its answer arrives, so the client does not know whether the write happened. `x-resend` on each operation that writes says in `by` how a client sends the write again on its own:

- `key`: the operation takes an `Idempotency-Key`. The client sends the request again with the same key until half of the window in `x-idempotency` has passed.
- `tag`: the operation is a `PUT` or a `DELETE` under `If-Match`. The client sends the request again with the same tag for up to 2 minutes.
- `never`: the client does not send the write again on its own. It says that the write may have run, and reads what is there now.

The time counts from the first sending. Every sending has the same bytes: the path, the query, the operation's headers, the credential, `Wire-Version` and the body, with the same key or tag. The client waits 1 second before the second sending and doubles the wait each time, or waits `retry_after_ms` where an answer gives it. It looks at the time right before each sending. A computer that slept can have two clocks that disagree, so the client goes by the one that says more time has passed.

The server runs such a write at most once, and a repeat gets a success as the first sending did. Under a key that is the kept answer. Under a tag it holds the tag that the thing has now. The server knows a repeat under a tag only while no later write changed the thing: after one, it answers `stale_version`.

What came back says what the client does next with a write of `key` or `tag`:

- No answer, an answer that breaks off, a 502, 503 or 504 that is no error envelope, or `outcome_unknown`: it sends the write again.
- `idempotency_in_flight`, or a 429 or 503 whose code has `no_effect`: it sends the write again after `retry_after_ms`.
- A success: the write is done.
- The code that `x-resend` names in `gone`, on a `DELETE` that was sent before: the thing is not there, so the write is done. On the first sending it is a refusal as any other.
- Any other refusal of the first sending: it shows the refusal. A code with `no_effect` says that nothing was done.
- Any other refusal of a repeat, such as `stale_version`, `idempotency_credential_changed` or `wire_mismatch`: the repeat did nothing, and the first sending may have. It says that the write may have run, shows what the refusal names, and reads what is there now.

When the time is over and none of these ended the write, the client says that it may have run. `action_unresolved` is no reason to wait and send again: it names an act that is still going on, which the client shows.
