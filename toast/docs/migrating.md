# Upgrading

This page lists, newest first, the toast changes that need an edit in an app and the edits to make. To see the steps between two pins, run `git diff toast/<old tag>..toast/<new tag> -- toast/docs/migrating.md`, and do them oldest first.

## Toasts stand in your app's SQLite file

toast brings its own tables, and the store interface is gone. Nothing is carried over from another store.

1. Put `toast.Part()` into your file and give it to toast: `Config.DB` in place of `Config.Store`. See [Toasts in your app's file](store.md).
2. `Raise`, `Close`, `ClosePrefix`, `Sync`, `DigestDue`, `ReadCursor`, `Advance`, `EndGrants`, `Forget`, `Discontinue` and `Reset` take `ctx` and the `*sqlitestore.Tx` of your open save in place of a `Txn`.
3. `Config.Authorize`, `Active`, `Muted`, `Members` and `Head` get a `*sqlitestore.Tx` behind `ctx`, and `Zone` gets both. Ask your own tables with it, never with a new `Save` or `Read`. `Head` answers the highest number your security log has ever given, also when that entry is gone.
4. `Config.SignedIn` is new and required: whether the session of a call still stands. `Subscribe`, `Resubscribe` and `Rebind` answer `ErrSignedOut` when it does not.
5. `Kinds` answers its view and an error.
6. `OnChange` is called after each save that wrote a person's toasts, and no longer once for each pass of the delivery loop.
   `Subscribe` and `Resubscribe` wait up to 10 seconds until the security log is read to its end, as `Rebind` does.
7. Gone are `Store`, `Tx`, `Txn`, `WrapTxn`, `Range`, `Clear`, `ErrBound`, `ErrNoToast`, the row types and their states beside `State` and `PushState`. For a key rotation use `ResealHook(db)` in place of `ResealServerKey`.
8. In tests, `NewHarness` takes a file of `storetest.DB(t, toast.Part())` in place of a store and its expiry step, and `Harness.Commit` a function of `ctx` and `tx`. `MemStore`, `Store` and `AlwaysOn` are gone.
9. The log line `toast.store.missing` is gone.

## Pages say what they show, and the filters are gone

1. `Service.Report` is gone, and a page sends no report every 15 seconds. Call `PageOpen(account)` where a session's live stream begins and the function it answers where the stream ends, and `Shown` with the ids and revs a page has shown. See [Tell toast what a page shows](app-toasts.md#tell-toast-what-a-page-shows).
2. `PushOffered` is a new push state. A page pops a toast in every state but `PushHeld`, unless it is `Quiet`; before, it waited on `PushNew` too. A store answers `PushOffered` rows from `HeldDue` beside the `PushHeld` ones.
3. A `LockedBoth` toast that its receiver dismisses or marks as seen still goes to the browsers it has not reached. Nothing to do.
4. The choice by server, account or owner beside a kind is gone: `Table.Filters`, `Kind.Filter`, `Filter`, `Config.FilterValues`, `FilterValue`, `DropFilterValue`, `PreferencesDoc.Filters`, `KindsView.Filters`, `FilterInfo`, `PreferencesRow.Filters` and `Tx.PreferencesClearing`. Remove them from your table, configuration and store. A fact a filter read stays a fact of its kind.
5. `Kinds` answers a `KindsView` without an error.

## VerifyProof returns an error in place of a bool

`VerifyProof` now answers `(installation string, err error)`. A header that proves no installation answers `""` and a nil error, as `false` did; a store read that fails answers `""` and its error, where it used to answer `false`.

1. Replace `id, ok := svc.VerifyProof(ctx, account, header)` with `id, err := svc.VerifyProof(ctx, account, header)`.
2. Treat a non-nil `err` as a failed store read: fail the request as you would any other store error. Test `id != ""` where you tested `ok`.

## `Config.Loops` replaces `Config.AddLoop`

These changes ship in `toast/v1.0.0-dev.16`.

1. `Config.AddLoop` is gone. Set `Config.Loops` to your `*health.Loops` (`github.com/cplieger/go/health/v2`) instead, and delete the `AddLoop` closure that copied toast's lease into `health.Lease`. `New` adds toast's six loops to `Loops` itself, with the same ids and leases as before.
2. `toast.Beat` and `toast.Lease` are gone. Code that named them was the `AddLoop` closure; use `*health.Loop` and `health.Lease` where you still need the types.
3. Call `New` before `Loops.Run`, as before. A refused add now reads `toast: Config.Loops:` followed by health's refusal, in place of `toast: AddLoop(<id>): <your error>`, still wrapping `ErrConfig`. A missing `Loops` reads `toast: Config.Loops is nil`. Update a test that matches the old text.

## Moving from github.com/cplieger/toast

toast is back in the `cplieger/go` repository at `github.com/cplieger/go/toast`. `github.com/cplieger/toast` v1.0.0-dev.1 to v1.0.0-dev.5 held the same code under that other path, and it gets no further releases.

1. Replace the import path `github.com/cplieger/toast` with `github.com/cplieger/go/toast` in every import, `toast/toasttest` included, and run `go get github.com/cplieger/go/toast@latest`.
2. Drop the old module from your `go.mod` with `go mod tidy`.
