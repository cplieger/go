# How the gate admits and learns

This page describes the order in which a gate admits a call, what it learns from each answer and what its state shows, for anyone wiring a gate into a client or a page.

## One gate per service

A service is one upstream with its own limits: one subtitle site, one Sonarr instance, one Prowlarr indexer, one GitHub connection. The app builds one `Gate` per service with `New` and keeps it for the process, so a settings save that rebuilds the app's clients keeps the gate's state. A credential is bound with `Bind`, which makes it the newest binding. The gate keeps state for at most 4 credentials, dropping the least recently used. A call's answer belongs to the credential of the binding it ran under, fixed at `Bind`, so a refusal that arrives after the app bound a new credential disables or waits the old one alone and never changes the newest one's state.

Two gates can share a credential. Each keeps its own state and its own disable records under its store name, so each disables the credential only on its own answers. A gate built by `New` keeps its records under its `Service`, so give two such gates over one store two Services; [Records in a shared store](sets-and-groups.md#records-in-a-shared-store) has the names.

## The classes

- `Person` is a person's press, search, test or write. It goes first in line, is never spaced, and passes a cooldown and the time cap.
- `Background` is a poller, a drainer or a sweep. It is spaced by `Config.Spacing`, stopped at the time cap and refused while the service cools down.
- `Held` is a long poll the upstream holds open. It takes no slot and is still refused by a hold.

`WithPriority(ctx)` serves a `Background` call in `Person` order. A person's Refresh is such a call: it starts before automatic calls paced for the same start and takes a freed slot before them, and still meets the spacing, the time cap and a cooldown.

## Admission

`Call` admits a call before its function runs, and again after the wait for a slot, because a hold may have started meanwhile. A context that has ended answers before every rule below, as the paragraph after the list states. In order:

1. A released binding answers `binding_released` wrapping `ErrReleased`, and a gate removed from its `Set` or of a closed `Set` answers `gate_removed` wrapping `ErrRemoved` or `ErrClosed`. `Wrap` and `Admit` refuse each attempt the same way, so `fn` sends nothing after `Release`, `Remove` or `Close`.
2. `Bind` reads the gate's stored disable records before it returns, so `State()` and the observer show a stored disable from the start. A record that matches the credential disables it. Records naming other credentials are left alone, so a new credential never clears a refused sibling. When the records cannot be read or checked, or `Bind`'s context ends first, `Bind` logs it at ERROR and still returns the binding; each call then reads the records again, refused with `upstream_credential_wait` for 5 seconds while they cannot be read, so a disabled key is never sent on a guess.
3. A disabled credential answers `upstream_credential_disabled`.
4. A hold of the whole service answers `upstream_held` for every class. A pool hold refuses no call here, because a call names no pool before it sends. `Wrap` and `Admit` refuse each attempt on a held pool instead.
5. A credential in its refusal wait answers `upstream_credential_wait`.
6. A `Background` call meets the cooldown (`upstream_cooling`) and the time cap (`upstream_paced`).
7. After a hold with no stated end, the first call runs alone as a trial and the rest wait for its answer (below).
8. Two slots per service hold the calls in flight. The oldest `Person` waiter goes first, then `Background` calls. `Background` calls start one at a time, `WithPriority` ones first, each in arrival order. The next `Background` start is `Spacing` after the last real start, under the `Spacing` current while the next call waits. A `Background` call reserves nothing while it waits: its start is the moment its `fn` runs, after its slot and any trial wait, so two calls queued behind busy slots start `Spacing` apart, and one that waited past its paced time spaces the next from when it really started. A call that leaves the queue before it starts (refused, or its caller gone) lets the next one start, and an `Act` whose caller left before its `fn` was called gives its start back when no later start was taken.

A call or attempt whose context has ended is admitted nowhere, and its context's error comes before every refusal: `Call`, `Act`, `Probe`, `Wrap` and `Admit` answer it and send nothing, also when the context ends during a wait for a trial, a start, a slot, the records, the write cap's store or a header classification. What a write the cap recorded still costs is rule 8 of [the rules per attempt](write-cap.md#the-rules-per-attempt).

Every refusal is a `*RefusedError` naming its `Code` and, where the cause ends, its `Until`. The refused call or attempt sent nothing; an attempt `Wrap` or `Admit` refuses may follow one the call already sent, so `Act`'s `Result.Outcome` tells whether a write ran.

## Learning

The app's `Classify` reads every error a call returns and answers an `Answer`. A nil error is a success and never reaches `Classify`, and neither does an error that holds one of the gate's own refusals: the call learns only from the attempt sent before it. When an attempt's own time ends before the gate lets it through and the call had sent nothing, it teaches nothing either, unless `Classify` reads a limit in the error. `Classify` also reads each attempt's non-2xx status as an `*httpclient.StatusError` once its headers arrive, and a `Limited` answer there holds at once, before the body is read or `fn` returns. A 429 it answers otherwise holds the attempt's pool for its `Retry-After`, or with none for the curve's current step without stepping it or owing a trial; an attempt naming no pool holds the whole service instead, on the curve when no `Retry-After` came. Any other answer there is dropped, and a limit only the body shows is learned from `fn`'s error. Read a status in an error `fn` returns with `errors.As`, never a type assertion: httpclient's `LogSafeError` hands out a copy of it, which `errors.As` finds. A call's attempts are read by the `Classify` and `PoolOf` of the `Config` the call was admitted under, `Probe`'s included, so a `Reconfigure` never switches them inside one call. Each `Kind` is a meaning: which status means which kind is the app's table for its upstream, and the gate names no status.

- A success resets the credential's refusal count, ends a cooldown and sets both curves back to one minute.
- `OK` with an error is a refusal of this request alone, such as a missing permission or a permanent 4xx. It changes no state: it neither resets the count nor ends a cooldown.
- At `Refused` the first and second refusals start waits of 5 and 30 minutes, every class refused meanwhile, and the third in a row disables. A refusal of a call that began before the last wait ended does not count, so calls refused side by side are one refusal. Nor does one of a call that began before a passed `Probe` or `Forget`. A call that sends no key MUST NOT run under a binding: its success would say that the key is good. The count and the wait are in memory only: after a restart the credential is tried again, and the count starts over. It does not matter whether the answer is `Attributed`. Only a success or `Forget` resets the count, so 401, 404, 401, 401, with the 404 classified `OK`, disables at the third 401. An older credential is disabled like the newest, alone: its record leaves the newest credential's calls and `State()` as they were, and its binding's `Binding.State()` shows it.
- `Limited` holds the pool it names, or the whole service (below). It never counts toward a disable, and it is learned even on a released binding, because the limit is the service's.
- Five `Transient` answers within ten minutes start a cooldown for `Background` calls, one minute doubling per repeat to 15 minutes. A success between them does not clear the count of the ten minutes: the count is a rate of failures, and a success does not make the upstream less flaky. It ends a running cooldown. A `Person` call still goes. The state names the last cause, such as "does not resolve", "timed out" or "answered 503".
- `Deferred` is the app's own client holding the call at its reserve and sending nothing. It changes no state, and `Call` answers it as `upstream_reserve` with `Until` the reset `Config.Budget` reports for the answer's pool.

When `fn` fails after the call's context ended, the call answers the context's error and learns only a limit, from `fn`'s error or an attempt's headers. A call that ran past its own deadline under a live context is `Transient`, unless `Classify` reads a limit in its error, such as a decoded quota error joined with the deadline. A call's context that ends while `Budget` runs for an `upstream_reserve`, or while the call waits to apply what it learned, makes it a call whose context ended.

A disable writes a `Record` with the credential's fingerprint from the store's `Hasher`, never the credential. Its `Reason` is `DisableRepeated`, the third refusal in a row. Its `Status` is the HTTP status of the answer that turned the credential off, 0 when that answer had none. The credential is refused at once, before its record is stored, and `Config.Logger` gets one line at ERROR, `callgate.credential.disabled`, with the gate and the status. The write runs for up to 10 seconds even when the caller has left. A write that fails is logged at ERROR on `Config.Logger`, with its error's class and never its text, and `State()` adds "(not stored)" to its reason. Nothing writes it again: the credential stays refused in memory for the process. The refusal is kept apart from the credentials the gate remembers, so evicting the credential never sends it again. A restart loses an unstored refusal, and the log line says so. A stored or unstored refusal holds until a passing `Probe` of that credential, or until the app calls `Forget` for it.

## Records per credential

A refusal belongs to a credential, not to its gate: one budget, such as a `user:<id>` gate, can carry several tokens, and a refused token neither blocks its siblings nor is cleared by them. Any bound credential can be disabled, old or newest, and the gate keeps one record per refused credential. `State()` shows the newest bound credential's state, and `Binding.State()` the same state worked out for its binding's credential, in the same order; the service's cooldown, holds, time cap and pools show in every binding's. Bindings of one credential answer alike, and a released binding keeps answering, since `Release` stops calls, not the record. The gate remembers four credentials, and beside them each one with a refusal counted, 64 at most. A binding whose credential it dropped answers as one with no record until a call or a `Bind` of that credential reads the stored records again; a refusal not yet stored still shows.

`Gate.Forget(ctx, credential)`, or `Set.Forget(ctx, key, credential)`, deletes that credential's records, stored or not yet stored, and ends its wait after a refusal, so the next call goes at once and the count of refusals starts over. `ForgetRecord` deletes the stored records of a Set key with no gate, for a key removed from its set or not added since a restart, as [Gate sets and group holds](sets-and-groups.md) describes. A credential with no record is a no-op that answers nil, unless the context ended first, which answers its error; a delete that completed is applied and answers nil. An app forgets a credential the person replaced or deleted, since only the app knows it is gone, and one that stayed the same while the person corrected the address, since another server may have refused it.

A gate stores at most 64 records; unstored refusals are not counted. Adding a 65th stores it and then drops the oldest, so a store has to take one more for a moment. The drop is logged at WARN with the gate and the dropped record's age, never its fingerprint, so the cap bounds the store of an app that forgets nothing.

Every store call runs under the gate's records lock, never its state lock, so a slow store delays only the calls waiting on a record, and `State()` answers meanwhile. A store must not call the gate.

## Holds

- A pool hold comes from an answer whose `Pool` is set and whose end is stated, `RetryAfter` or else a `Reset` later than now. The gate holds that pool until the end, and other pools continue. `State()` reads `held`. With `Config.PoolOf` nil the answer still holds only its pool, and `Wrap` refuses every attempt while it runs, since none names a pool; a call that sends nothing still runs.
- A whole-service hold comes from an answer whose `Pool` is empty, or set with no stated end. The gate holds every pool until `RetryAfter`, else `Reset`, else on the curve: one minute doubling per repeat to 15 minutes. `State()` reads `slowed`.
- An attempt's 429 that `Classify` does not answer `Limited`, with no `Retry-After` and a named pool, is a provisional hold: that pool for the curve's current step, without stepping the curve or owing a trial. An explicit `Limited` answer from `Classify`, at headers or from `fn`'s error, follows the two rules above.
- A call's own `Limited` answer about the attempt that already held at its headers, on the same pool and scope, holds once. A `Retry-After` counts from that attempt's arrival, an answer with no stated end adds nothing to the hold, even one that has ended, and a stated end replaces a provisional hold. It corroborates a group hold once.
- A stated end is honoured exactly. The answers of one burst that meet a running curve hold add nothing, so concurrent calls never step the curve twice.
- No hold is cut short: a weekly or monthly quota whose reset is days away holds its pool until that reset. Holds live in memory only, so a restart clears one the upstream stated wrongly.
- After a curve hold ends, one call runs first as a trial ([The trial after a hold](#the-trial-after-a-hold)).

`Wrap(next)` is the per-attempt round tripper. An attempt whose `PoolOf` names a held pool, or names no pool while any pool is held, is refused `upstream_held` and sent nowhere. A write's redirect with a method change is refused `write_redirect`, and an attempt outside `Config.Destinations`, a first send or a redirect, `destination_refused`, as [the rules per attempt](write-cap.md#the-rules-per-attempt) give with the rest of `Wrap`'s rules. `Admit(ctx, attempt)` runs the same rules except those two for an attempt a client library's hook reports, its pool named by `Attempt.Pool`, and `Admitted.Done` completes it ([A client library's attempt hook](actions.md#a-client-librarys-attempt-hook)). A refusal from `Wrap` or `Admit` teaches nothing, so a call that read one pool with a 200 and was then refused on a held one leaves the cooldown count as it was. The attempt sent before the refusal is still learned from what it met, as [How Act decides what is a write](actions.md#how-act-decides-what-is-a-write) gives.

## The trial after a hold

Once a hold with no stated end has passed, the first call of any class runs alone as a trial and every other call waits for its answer. Any class may take it, so a gate whose callers are only people, or only `Held` long polls, is never stuck waiting for a `Background` read. `Probe` neither takes nor waits for the trial, and only a whole-service or group hold refuses it at admission.

- A call that got an answer, a success included, releases the gate. A limit with no stated end has held it again on the curve's next step, and the trial is owed again when that hold ends.
- A call that got no answer (`Transient`, `Deferred`, its caller left, a panic) hands the trial to the next call.
- A curve hold that another call or `Probe` starts while the trial runs owes its own trial, whatever the running trial answers.
- A stated end owes no trial: a whole-service limit with a stated end, learned by any call or by `Probe`, releases the gate once that end passes, unless a curve hold runs past it. A pool's stated end leaves the owed trial in place.
- A limit with no stated end that meets a running whole-service hold, stated or on the curve, adds no hold of its own but owes a trial when that hold ends, because its answer named no end.

## The connection test

`Probe(ctx, credential, fn)` runs `fn` as a `Person` call in the slots. A whole-service or group hold refuses it. A pool hold, a disable, a credential wait or a cooldown never refuses it at admission, though `Wrap` and `Admit` refuse its attempt on a held pool as they refuse any call's. Of its failures it learns only a `Limited` answer. A pass, `fn`'s nil error and a cleanup that succeeded, resets the credential's count, ends its wait and a cooldown, and deletes the records naming the credential; `cleared` is true when a stored or remembered disable went. So the person's Test button is how a disabled key comes back.

## State and the observer

`State()` answers what the service's row shows: a `Health` of `ok`, `degraded` or `disabled`, a `Code`, `Until`, a `Reason` and, for a group's hold, `Group`. The worst state shows: a disabled credential, stored or refused since the gate started, then a cooldown, the credential's wait, the latest hold and the time cap. The codes are `held`, `slowed`, `unreachable`, `credential_wait`, `credential_disabled` and `paced`, and an app uses them as its condition codes. For `credential_disabled`, `Disable` and `Status` are the credential's record's `Reason` and `Status`, stored or not; for `credential_wait`, `Status` is the status of the refused answer that started the wait. Both are zero in every other state. `Reason` is the row's display text, never something to match: an app switches on `Code`, `Disable` and `Status`.

`State().Pools` gives each pool's row, so a page shows which pool is held and until when while the header reads the worst state. The rows list `Config.Budget`'s pools in its order, then every other pool held on its own or named by `TimeCap.PoolCap`, by name. A row's `Health`, `Code`, `Reason` and `Until` say what holds that pool: `held` for its own hold, or a group's with `Group` set, `slowed` for a whole-service hold, which every row shows, and `paced` at its `PoolCap`. The hold that ends last wins, a group's on a tie. `Remaining`, `Limit` and `Reset` are `Budget`'s figures, and `Reported` is false for a pool `Budget` does not list, whose figures are unknown. A credential's state and a cooldown are the service's, so they show in the summary alone. `State()` and the observer call `Budget` with no gate lock held, and each `State` they hand out owns its `Pools` slice.

`Config.Observer` has two functions, either of which may be nil, and both run with no gate lock held:

- `Call` fires once per call with the gate's name, the class, the result and the time the call ran after admission. The result is `ok`, `refused`, `limited`, `transient`, `deferred`, `canceled`, `error`, or the refusal's code.
- `State` fires when the state changes, a pool's row included, though never for `Budget`'s figures alone. A state's or a pool's `Until` passing is a change, so an open page hears a hold or a wait end with no call made. The changes arrive one at a time, in the order they happened, and the observer may call the gate, `Forget` included, though not its Set's `Remove` or `Close`.

The app owns its metrics, so callgate imports no metrics library. It logs a credential that goes off and its own failures. Every other line is the app's.

## Changing the settings

`Reconfigure(cfg)` replaces the gate's `Config`, validated as `New` validates it, or refuses it and keeps the old one. A call already admitted keeps the `Config` it was admitted under, and the next start reads the new one, so a `Spacing` change paces the next `Background` start at the new gap, a call already waiting for its start included. `Service`, `Disables` and the `WriteCap.Store` the gate first ran with cannot change on a live gate, through a `Config` with no `WriteCap` too, and a `Config` changing one is refused naming the field.

`Reconfigure` compares `Disables` and `WriteCap.Store` with `==`, so a store is a pointer: two stores holding one pointer are one store, and a store whose type `==` cannot compare, such as a map or a func, panics at `Reconfigure`.

## Bounds

- 4 credentials per service.
- A 5-second refusal while the records cannot be read.
- A detached record write of up to 10 seconds, never retried.
- 64 stored records per gate, the oldest dropped first.
- Two slots per service.
- The curve from 1 to 15 minutes.
- Refusal waits of 5 and 30 minutes, then the disable.
- A cooldown after 5 transient failures in 10 minutes.
