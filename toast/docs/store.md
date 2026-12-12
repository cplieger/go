# Implementing the store

This page is the contract a `toast.Store` implementation keeps, for a developer who stores toast's rows in a database of their own.

toast declares the `Store` and `Tx` interfaces and the row types, and stores nothing itself. `toasttest.MemStore` is the reference implementation, and `toasttest.Store` is the conformance suite every implementation passes. toaststore (`github.com/cplieger/bolttable/toaststore`, not yet tagged) is the store on bolttable. Each method's own contract is its doc comment on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/toast#Tx). This page covers what spans methods.

The `Tx` method set may still change in a later `v1.0.0-dev` tag, until a store on a real database file passes `toasttest.Store`.

## Transactions

- `Update` runs its function in one write transaction and commits only when the function returns nil. A failed `Update` writes nothing and sends no wake.
- `View` runs its function in one read transaction. A `View` transaction never writes.
- `In` answers the `Tx` of the app's own transaction, which the store package wrapped with `WrapTxn`. The calls an app makes in its own transaction, such as `Raise` and `Close`, write through it. Those writes commit or roll back with the app's.
- `In(WrapTxn(tx))` also accepts a `tx` the store's own `Update` passed to its function, and answers that same transaction. The test harness's `Commit` relies on it.
- No `Tx` method waits on the network.
- An iterator a `Tx` method returns works only inside the function of its transaction. Used after that function returns, it yields an error.
- A write that toast reads and then decides on must not be lost to a write that started in between. The suite starts a replace on another goroutine once a decision has read its row, and expects the replace to leave the row undecided again under a higher `Rev`. Running every `Update` one at a time meets this.

## Stamps, wakes and changes

- `PutToast` sets the row's `Rev` to the transaction's stamp. Every transaction has one stamp, shared by every `PutToast` in it, and each stamp is above every earlier one. toast compares stamps only for order, so they need not be consecutive.
- `PutPush` writes only the row's `Push`. It keeps `Rev`, adds nothing to `Changed` and causes no wake.
- After a commit whose transaction called `PutToast` or `PutCursorAndCheckpoint`, the store sends on its `Wake` channel without blocking. The channel holds one value, so several commits before a read give one wake.
- `Changed` answers each receiver a committed `PutToast` wrote since the last call, once, and forgets them. It lives in memory.

## Tables

The store keeps twelve tables. A `Clear` report names them by these names.

| Table | Key | Row |
| --- | --- | --- |
| `toasts` | toast id | `ToastRow` |
| `deliveries` | toast id, subscription id | `DeliveryRow` |
| `conditions` | kind, subject | `ConditionRow`, and the kind's own row under an empty subject |
| `windows` | window id | `WindowRow` |
| `window_values` | window id, 8-byte hash | none: the hashes `AddSeen` records |
| `cursors` | one row | `Cursor` |
| `checkpoint` | one row | the `Seq` `PutCursorAndCheckpoint` writes |
| `server_key` | one row | `ServerKeyRow` |
| `preferences` | account id | `PreferencesRow` |
| `installations` | installation id | `InstallationRow` |
| `subscriptions` | subscription id | `SubscriptionRow` |
| `forgotten` | account id | none: the accounts `MarkForgotten` marked |

A row read back equals the row written, field for field. `ToastRow.Facts` and `ConditionRow.Material` hold `string`, `int64`, `bool` and `time.Time` values. Each reads back as the same Go type, and a time as the same instant in any `Location`: `Sync` compares the stored `Material` with the new facts, and a value that reads back as another type counts as a change, which replaces the open toast at every pass.

### Indexes the reads need

Each read answers in the order its doc comment states, and a paged read answers a position that continues after the last row it returned.

- A paged read takes a position its last page answered, or `""` for the first page, and starts after it, so the row at the position is not answered again. It answers `""` as the next position once its page holds the last row.
- A paged read answers an error for a limit below 1.
- A store may hold a page under the limit, for example to cap every page at 1,000 rows, as long as the position it answers continues after that page. toast reads on until the position is `""`.

- Open toasts by subject and receiver, unique, so a receiver has one open toast per subject, whatever the kind. `OpenToast` reads it, and `OpenToastsByPrefix` ranges over it by subject prefix.
- Toasts by receiver and raise time for `ToastsOf`, and every toast by subject for `ToastsBySubject` and `LastToast`.
- Open toasts whose push state is `PushNew`, by `Rev`, for `Undecided`.
- Open `PushHeld` toasts by `HoldUntil` for `HeldDue`, and open `PushCapped` toasts by `HoldUntil` for `CappedDue`.
- Open toasts with a non-zero `ExpiresAt`, by `ExpiresAt`, for `ExpiringToasts`.
- Toasts by window id for `Members`.
- Pending deliveries by `NextAt` for `DueDeliveries`.
- The window with the latest `Start` per receiver, kind and group, for `LatestWindow`.
- Fold windows not yet settled, by `End`, for `DueWindows`.
- Digest windows not yet delivered, by kind, for `OpenWindows`, and delivered windows with an open member, by kind, for `CarriedWindows`.
- Preferences by filter and cleared value for `PreferencesClearing`.
- Subscriptions by endpoint for `SubscriptionByEndpoint`, unique, and by account for `SubscriptionsOf`.
- Forgotten marks by account for `Forgotten`, which the forget pass pages. It reads on past a page whose accounts all still owe a locked delivery, so those accounts never hold up the deletion of the accounts after them.

A `PutToast`, `PutPush` or close moves the row's entries in the same write, so each read sees only rows that match it at that moment.

`SubscriptionCount` answers every stored subscription without a scan, because the metrics gauge reads it at each scrape.

## The per-receiver bound

The store caps the toasts each receiver holds, counting open and closed rows until their expiry. `toasttest.MemStore` defaults to 10,000. `PutToast` of a new row whose `Locked` is false, for a receiver at the bound, answers an error matching `toast.ErrBound` before it writes anything, and the transaction stays usable. A `Locked` row and a rewrite of a stored row are never refused.

## Expiry

The store deletes these rows once their deadline passes, in a sweep of its own. toast's loops never delete them.

| Row | Deadline |
| --- | --- |
| A toast that is not open | 30 days after `ClosedAt`, with its deliveries |
| A settled delivery | 24 hours after `SettledAt` |
| A condition that is not present | 30 days after `ClearedAt` |
| An installation with an `EndedAt` | 30 days after `EndedAt`, with its subscriptions |

An open toast has no deadline. Its `ExpiresAt` only feeds `ExpiringToasts`, and toast closes it as expired itself, so the row stays and its receiver's page sees the close.

## Groups and cascades

Some tables clear together, because their rows mean nothing apart.

- `toasts`, `windows` and `window_values` form the group `toast_rows`. A clear of any one empties all three.
- `subscriptions`, `checkpoint`, `server_key` and `cursors` form the group `toast_grants`. A clear of any one empties all four, so the grants, the key pair they were made under and the reader's position reset together.
- `deliveries` is the cascade child of `toasts`, so deleting a toast by any path deletes its deliveries.
- `window_values` is the cascade child of `windows`, so `DeleteWindow` takes the window's values.
- `subscriptions` is the cascade child of `installations`, so `DeleteInstallation` takes its subscriptions. `installations` stays out of `toast_grants`, so a clear of that group keeps every installation and its stop marker.

## Clear reports

A store may empty a table without toast asking, for example when the table's stored format changes. It then reports one `Clear` per table it emptied, durably, until toast acknowledges it.

- A clear reports the table it started at, every table of that table's group and every cascade child of a table it emptied, each once.
- `Clears` answers the reports not yet acknowledged. `AckClear` acknowledges one by its token, and a token is valid only in the store open that read it. toast reads and acknowledges every report in one `Update`, and never stores a token.

toast acts on the reports in that same `Update`. After a clear that took `subscriptions`, it settles every pending delivery whose subscription is gone as expired and sets `EndedAt` on each installation left with no subscription. The next pass then finds no key pair and makes a new one. After a clear of `toasts`, it marks every condition absent, so each kind's next `Sync` takes its baseline again, as after a clear of `conditions`.

## Sealed subscriptions

`SubscriptionRow` carries `Endpoint`, `P256dh` and `Auth` in clear, and the store seals them at rest. No other row holds them. A row whose sealed fields no longer open, as after the key file was replaced, is answered by no read. `DeleteUnopenable` deletes those rows and answers how many, and toast calls it at each key open.

toast seals the VAPID private key itself, so `ServerKeyRow.Private` is already sealed when the store receives it. `InstallationRow.ProofHash` is a hash, never the proof.

## Key rotation and exports

A store whose values are sealed under the app's key file gives `rotate-key` a `sealed.ResealHook` for each table that holds them. It reseals the subscriptions' fields itself, since it sealed them.

`server_key`'s `Private` is sealed under toast's own purpose, which toast does not export. `toast.ResealServerKey(in.Sealer, row.Private)` is that table's reseal hook. It answers the value sealed again under the new key with `stale` true when only the previous key opens it, and the value unchanged with `stale` false when the current key sealed it. The hook's `Pending` counts each stale answer, and its `Reseal` writes the resealed value back to the row. An error is the open's own, unchanged. For `sealed.ErrInvalid`, a value no key opens, `Pending` lists the row as unopenable and `Reseal` leaves it; any other error, such as `sealed.ErrNoKey`, fails the hook.

A store's export leaves out every toast table, `server_key` included, so `server_key` has a reseal hook and no export or restore rewrite. A restore onto another key file therefore starts with no toast data, and toast makes a new key pair at its first key open. Each browser whose installation is not stopped then subscribes again under the new pair.

## Whole-account and whole-store deletes

- `DeleteAccount` deletes every row keyed to one account. Those are its toasts with their deliveries, its windows with their values, its installations with their subscriptions, its preferences and its forgotten mark.
- `DeletePeople` deletes every toast, delivery, condition, window, installation, subscription, preference and forgotten mark, and keeps the key pair, the cursor and the checkpoint. It is toast's own write, so it adds nothing to `Clears` or `Changed`. A store may implement it as a clear of those tables, as long as it reports none of them.

## Running the conformance suites

Run both suites from your store's own tests:

```go
func TestStorePassesToast(t *testing.T) {
    newStore := func(t *testing.T, bound int, now func() time.Time) (toast.Store, func(ctx context.Context) error) {
        s := openTestStore(t, bound, now) // your store on a temporary file, reading deadlines at now
        return s, s.Sweep                 // the expiry step, run at now
    }
    toasttest.Store(t, newStore)
    toasttest.AlwaysOn(t, newStore)
}
```

`newStore` answers a new, empty store for each case. `bound` is the per-receiver bound the case needs, and 0 means your default. The suite runs the expiry step after each advance of its clock.

`toasttest.Store` checks these, each as named subtests:

- Every row type's round trip, field for field, and a write over a stored key replacing the row.
- Each read's filter, order and paging, rows that leave a read once their state changes, and the unique indexes.
- The bound, the stamp, `PutPush`, `Wake` and `Changed`, and a failed `Update`.
- A write started between a read and the write that decides on it, `In` over the store's own transaction, and an iterator used too late.
- The cascades, `DeleteAccount`, `DeletePeople` and the expiry deadlines.
- That a second `Sync` with the same material facts, a time and an integer among them, rewrites neither the condition nor its toast.
- That no read but the subscription row answers an endpoint or a key.
- The clear reports, and a subscription that no longer opens.

toast has no call that clears a table or breaks a seal, so the last group runs only on a `MemStore` and your store's own tests cover those cases. `toasttest.AlwaysOn` runs the rules a `LockedBoth` kind keeps under every preset, on a test harness over your store. Run `go test -v` to list each case by name.
