# Upgrading

This page lists, newest first, what each breaking release of toast changed and the edits an app makes for it. Do the edits of every release between your version and the new one, oldest first.

## Upgrading to v1.0.0-dev.4

`SavePreferences` names each locked kind a document turns off as a field, and `Tx.Forgotten` is paged. A store implementation also gives its `server_key` table a reseal hook through the new `toast.ResealServerKey`.

A locked kind is now an `errcode.Field` with the code `kind_locked` on `custom[<kind>]`, returned in the same `errcode.FieldErrors` as every other refused field, and the error still matches `errors.Is(err, toast.ErrKindLocked)`. Before, the error named only the first locked kind, in its text, and only when no other field was refused. A caller makes this edit:

1. Read the locked kinds from the fields instead of the error's text: `errors.As(err, &fields)` into an `errcode.FieldErrors`, then each field whose `Code` is `kind_locked`, whose `Path` is `custom[<kind>]`. The error's text no longer holds a kind name. Every refusal that matches `ErrKindLocked` now carries the other refused fields too, so test `errors.As(err, &fields)` before `errors.Is(err, toast.ErrKindLocked)`, or drop the separate locked branch.

`Tx.Forgotten` is paged like `Installations` and `Subscriptions`. Without a position, a first batch of forgotten accounts that all still owed a locked delivery hid every account after it, so a deleted account's rows waited behind unrelated accounts until one of them settled. This changes only the store seam, so an app that uses `toasttest.MemStore` or another package's store makes no edit for it. A store implementation makes these edits:

1. Change `Forgotten(limit int) ([]string, error)` to `Forgotten(from string, limit int) ([]string, string, error)`. Answer the marked accounts in account order after `from`, where `""` starts at the first, and answer the last account of the page as the next position, or `""` once the page holds the last mark. A limit below 1 answers an error.
2. Run `toasttest.Store` again. It now pages `Forgotten`, refuses a limit below 1 on every paged read, expects `""` as the next position of a full page that holds the last row of `Forgotten`, `Installations` and `Subscriptions`, and runs a forget pass over more than one page of accounts that still owe a locked delivery.

`ResealServerKey` is new. A store gives `rotate-key` a reseal hook for its `server_key` table through it, so the rotation reseals the VAPID private key in place and `retire-key` counts it. [Implementing the store](store.md#key-rotation-and-exports) shows the hook. Without that hook, `retire-key` does not count the row, and only toast's next key open after the rotation reseals it.
