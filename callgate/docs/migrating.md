# Upgrading

This page lists, newest first, what each breaking change of callgate changed and the edits an app makes for it. To find the steps between your pin and the new one, run `git diff callgate/<your version>..callgate/<new version> -- callgate/docs/migrating.md` in a clone of cplieger/go, such as `git diff callgate/v1.0.0-dev.22..callgate/v1.0.0-dev.29 -- callgate/docs/migrating.md`, and do the edits it adds oldest first.

## The message of a log line is a name

Each message was a sentence, or began with one. It is a name now, and what the sentence said beyond the name stands in the field `detail`. If a test, an alert or a log query of yours looks for an old message, look for the name. A test that wants an old message to be absent passes without proving anything, so change it too.

| Old message | Name |
| --- | --- |
| `callgate: an attempt inside Act was refused before it was sent: it may write, and whether it does is not known` | `callgate.attempt.undeclared` |
| `callgate: a cache fetch panicked after every caller left` | `callgate.cache.panicked` |
| `callgate: a check panicked after every caller left` | `callgate.check.panicked` |
| `callgate: past 64 disable records the oldest could not be dropped; the next refusal drops it` | `callgate.record.drop_failed` |
| `callgate: past 64 disable records the oldest was dropped, and its credential may be sent again` | `callgate.record.dropped` |
| `callgate: the credential's disable records could not be read` | `callgate.record.read_failed` |
| `callgate: the credential could not be checked against its disable records` | `callgate.record.read_failed` |
| `callgate: the credential's disable record could not be written; it stays refused in memory, and a restart sends it again` | `callgate.record.write_failed` |
| `callgate: the write cap's old writes could not be pruned` | `callgate.write.prune_failed` |

`callgate.record.read_failed` says in `step` whether the records could not be read or not be compared.

## Every refused credential waits before it goes off

A `Refused` answer that was `Attributed` disabled the credential at once. Now every `Refused` makes it wait 5 and then 30 minutes, and the third in a row disables it.

1. `DisableRefused` is gone. `DisableRepeated` keeps its value 2, and a stored record with the value 1 still disables its credential. Delete your branch for `DisableRefused`.
2. Leave `Attributed` out of a `Refused` answer. It counts only for a `Transient` one, where it says that a write did not run.
3. A page that shows the state of a key shows `credential_wait` with `Until` for up to 35 minutes, before it shows `credential_disabled`.
4. The gate logs `callgate.credential.disabled` at ERROR once when a credential goes off. If your app writes such a line from `Observer.State`, delete it.

## A write that provably never left did not run

`Act` and `OutcomeOf` answer `OutcomeRefused` for a write whose error `httpclient.Unsent` proves unsent, such as a connection that took too long to open. They answered `OutcomeUnknown`. In turn a cause proves nothing by itself any more: `CauseDNS`, `CauseRefused` and `CauseTLS` without that proof, and a 301, 302 or 303, are `OutcomeUnknown`. `Wrap` watches an `*http.Transport` for the proof.

1. When you hand `Wrap` a transport of your own, or call `OutcomeOf` without a gate, put `httpclient.WitnessSend` around the `*http.Transport` that sends. Without it a write to a server that is down counts as one that may have run.
2. Give the `Answer` of an error that reads a 2xx as refused that status, such as `Status: 200` for a GraphQL answer with errors. `Act` answered `OutcomeRefused` for any error after a 2xx, also for an answer that was cut off after the write had run. Without the status it answers `OutcomeUnknown` now.
3. Close the body of each read, and return on its error, before `fn` sends the write. While a read is under way, `fn`'s error no longer speaks for the write, and `Act` answers `OutcomeUnknown` where it answered `OutcomeRefused`.
4. When you end a context with a cause of your own (`context.WithCancelCause`), match an attempt's error with `context.Canceled` and read the cause with `context.Cause(ctx)`.

## callgate requires a newer httpwire, and its 429 codes carry a default wait

callgate's go.mod requires httpwire v1.0.0-dev.87, whose catalog refuses a 429 code with no default wait. callwire's `upstream_reserve`, `upstream_paced`, `write_cap_reached` and `cooldown_active` now declare one second, so a refusal of theirs with no `Until` ahead answers `Retry-After: 1` and `retry_after_ms` 1000, where it carried no wait, and the remediations of `upstream_reserve` and `write_cap_reached` say to wait for that delay. A client that honours `Retry-After` needs no change. Make this edit:

1. An app on an httpwire older than v1.0.0-dev.87 moves to it with httpwire's own upgrade steps, `git diff httpwire/<your version>..httpwire/v1.0.0-dev.87 -- httpwire/docs/migrating.md`, which include regenerating its API document, reference and clients where its rows or codes changed.

## Upgrading to v1.0.0-dev.29

A disable record says why the gate turned the credential off as a typed value: `Record.Reason` is a `DisableReason`, `DisableRefused` or `DisableRepeated`, in place of English text, and `Record.Status` is the HTTP status of the answer that turned it off, 0 when it had none. `State` carries both as `Disable` and `Status`, and `State.Status` also gives the refused answer's status during a `credential_wait`. Make these edits in order:

1. In your `DisableStore`, keep `Reason` and `Status` as their own fields: `PutDisable` stores both and `Disables` returns both. Convert the records your store wrote before this release: keep `Fingerprint` and `At`, and set `Reason` and `Status` to 0. A store that fails to decode an old record makes `Disables` fail, which refuses the gate's calls `upstream_credential_wait` and fails `Probe` and `Forget`. A converted record with `Reason` 0 still disables its credential, with `State.Disable` 0 and `State.Reason` "the credential was disabled", until a passing `Probe` or `Forget` deletes it.
2. Where the app matched `State.Reason`'s text, switch on `State.Disable` and `State.Status`. `Reason` stays the row's display text and keeps its wording.

## Upgrading to v1.0.0-dev.22

A malformed `Config.Destinations` entry no longer fails start: `ParseDestinations` drops it and names its position. The callwire module is now callgate's package `github.com/cplieger/go/callgate/callwire`, and callgate's go.mod requires httpwire v1.0.0-dev.51, which lists httpserver; a program that imports only callgate still links neither. Make these edits in order:

1. Build `Config.Destinations` with `callgate.ParseDestinations(entries)`, which returns the entries it keeps and the zero-based positions of those it dropped. Serve the positions as the setting's condition, and delete the handling of a Destinations error from `New`, `Set.Add` and `Reconfigure`, which no longer return one. A dropped entry's attempts answer `destination_refused`.
2. Drop `github.com/cplieger/go/callwire` from go.mod and import `github.com/cplieger/go/callgate/callwire`. An app on an httpwire older than v1.0.0-dev.51 moves to it, with httpwire's own upgrade steps.
3. Build the catalog without `callwire.CodeSpecs()`, and add `httpwire.AdapterUse{Adapter: callwire.Adapter()}` to each table whose rows call an upstream: the Adapter declares the same ten codes.
4. Add `callwire.Owner()` to the `Owners` of each such row, and delete the refusal codes and `outcome_unknown` from its `Codes`.
5. Replace `if w, ok := callwire.Refusal(res, time.Now()); ok { return w }; return res.Err` with `return res.Error()` after `Settle`, and in a read return `Call`'s error as it is, where you passed it to `Refusal` as `callgate.Result{Err: err}`. Code that compares `RefusedError.Code` keeps working, and `errors.Is(err, callgate.ErrHeld)` and the other sentinels now match too.

## Upgrading to v1.0.0-dev.9

`Gate.Bind` checks the credential against the stored disable records before it returns, so `State()` and `Config.Observer.State` report a stored disable from the start, before the credential's first call. It takes a context for that check. Make these edits in order:

1. Pass a context to every `Bind` call: `gate.Bind(credential)` becomes `gate.Bind(ctx, credential)`. Use the context of the code that binds, such as the app's start or the settings save, so a stopping app does not wait on the store. `Bind` still returns only the binding: a store it cannot read, or a context that ends first, is logged at ERROR, and the credential's calls check the records again.
2. Delete any refused-credential record the app keeps beside the gate, and derive the condition from `Gate.State()` alone. A condition the app stored so a disabled credential shows after a restart is no longer needed, since the gate's state now shows it.
