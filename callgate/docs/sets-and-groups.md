# Gate sets and group holds

This page describes `Set`, which keeps one gate per account a process connects while it runs, and the group hold that one GitHub App's gates share, for anyone whose app adds and removes upstream accounts at run time.

## Keys

A `Set` is keyed by what owns the budget a gate paces, such as `installation:<id>`, `user:<id>`, `app:<id>`, `account:<id>` or `unauthenticated`. A key is 1 to 128 bytes of lowercase ASCII letters, digits, `_`, `:` and `/`. Tokens acting for one GitHub user share one primary budget, so they are credentials of one gate `user:<id>`, never a gate per token.

The key is the gate's name. Its observer's calls and log lines carry the key, and the app's metrics label should too. `Config.Service` stays the name on the wire, one `Service` for every gate of the set.

## Records in a shared store

A gate's disable records are kept under its store name. A gate built by `New` uses its `Service`, such as `github`. A gate of a `Set` uses its `Service`, a `/` and its key, such as `github/user:1`. A `Service` holds no `/`, so one store can serve every gate of every Service:

- Two Sets of different Services that share a key, `user:1` on `github` and on `gitlab`, keep apart records.
- A gate built by `New` never meets a Set gate, even when its `Service` equals the Set's key.
- Two gates built by `New` with one `Service` share one store name, so they read and erase each other's records. Give each its own `Service`, or add them to a `Set` under their own keys.
- Two Sets of one `Service` that share a key share its records, since they count against one budget owner.

The 64-record cap counts each store name apart, so a Set gate that forgets nothing never drops another gate's records.

Each gate calls its store one call at a time and never under its state lock, but a store shared by several gates is called by each of them at once, so it must be safe for concurrent use. A store must not call the gate.

Each gate is isolated: its own state, its own refusal count per credential and its own records. A limit or a refused credential on one account holds only that account's calls. An app with fixed gates adds them once at start, or builds them with `New`. The zero `Set` is ready to use.

## Adding and removing

- `Add(key, cfg, opts...)` builds the gate from `cfg`, validated as `New` validates it. A key already in the set is refused. A gate added to a held group is held at once.
- `Get(key)` returns the gate.
- `Remove(key)` takes the gate out. Every call waiting for a slot, its spacing or a trial answers `ErrRemoved` at once, and so do later calls, `Probe` and `Forget`. Calls already running finish, and a refusal they meet writes no record. The gate's disable records stay, so the key added again still refuses its refused credentials, until the app forgets them with `ForgetRecord`. Once `Remove` returns, the gate's observer is never called again, so the app may delete the gate's series. An unknown key answers nil.
- `Forget(ctx, key, credential)` deletes one credential's records under the key and clears what the live gate remembers of it, as `Gate.Forget` does. A key the set does not hold is an error.
- `ForgetRecord(ctx, store, hasher, service, key, credential)` deletes one credential's stored records under `service/key` with no gate, matching each record's fingerprint through `hasher`, the store's `Hasher`. It serves a key the set no longer holds and a key no set has added since a restart, such as a credential the person deletes long after its account was removed. The service is checked against the code grammar and the key against the key grammar, and a credential with no record is a no-op that answers nil. A sibling credential's record under the same key stays.
- `Close()` stops every gate as `Remove` does, answering `ErrClosed`, and keeps every record, since a refused credential stays refused across a restart. Later calls to `Add` answer `ErrClosed`.

`Remove` and `Close` wait for an observer call in progress, so an observer must not call either.

## The gate's own hold comes first

A secondary limit, a `Limited` answer with no `Pool`, holds the gate that got it: the whole gate, all its pools, on the gate's own curve. A stated end, `RetryAfter` or a `Reset` later than now, is honoured exactly. GitHub names no owner for a secondary limit, so one installation's limit does not show that every installation of the App is blocked.

## Groups

`Add(key, cfg, callgate.InGroup(name))` puts the gate in a group, one per actor. On GitHub that is one group per App, `InGroup("app:<app_id>")`, holding the App's `installation:` and `app:` gates. Use the App's numeric ID, because its display name can change. A `user:<id>` gate joins no group, since each user is its own actor, and neither does `unauthenticated`. Membership is an option of `Add`, never a `Config` field, so `Reconfigure` cannot move a gate between groups.

The group holds every member in two cases only:

- The classifier marks an answer `ScopeGroup`, because its cause is shared, such as an App-level call or an abuse answer naming the integration.
- Two or more different members draw a secondary limit inside one minute.

One gate's answers count once, a pool answer never counts, and a removed gate's answers no longer count.

The group's hold ends at the triggering answer's stated end. With none, it follows the group's backoff: 1 minute, doubling to 1 hour. The backoff steps only on a fresh hold after the last one ended, starts over after an hour with no group hold, and is never reset by a success. A group limit met while the group's hold runs adds nothing.

Each held member refuses every call at admission and every attempt in `Wrap` with `upstream_held` and the group's `Until`, `Probe` included. Its `State()` reads `held`, with `Group` set to the group's name and a `Reason` naming it, and every member's observer hears the hold and its end. The hold belongs to the group: removing the gate that met it, or every gate, leaves it in place.

A gate in no group, or one built by `New`, treats a `ScopeGroup` answer as a hold of its whole service. A primary limit, a `Limited` answer with a `Pool` and its `Reset`, holds that gate's pool alone.

## The trial after a hold

A person's `Probe` of a held gate stays refused while any hold runs. Once a hold with no stated end has passed, the gate's own curve hold or the group's backoff, the first call after it runs alone as a trial and every other call of the gate, or of the group, waits for its answer:

- A success, or an answer that is no limit, releases the gate or the group.
- A limit holds it again on the next step, the group's hold included for a group trial.
- A call that got no answer, because it was `Transient`, its caller left or it panicked, hands the trial to the next call.

Any class may take the trial, so a gate whose callers are only people, or only `Held` long polls, is never stuck waiting for a `Background` read. A hold with a stated end owes no trial.

## Bounds

- A key or group name of 1 to 128 bytes of lowercase ASCII letters, digits, `_`, `:` and `/`.
- Corroboration inside one minute.
- A group backoff from 1 minute to 1 hour, started over after an hour with no group hold.
- Every hold, the group's included, cut to 24 hours, with a WARN log line naming the gate.
