# Toasts in your app's file

This page is for the developer of an app that uses toast. It says what toast keeps in the app's SQLite file, what a backup of the app holds of it, and what happens after a restore.

toast keeps its rows with [sqlitestore](https://github.com/cplieger/go/tree/main/sqlitestore). It brings its own tables and changes them by its own numbered steps. Your app never reads or writes them: the tables are no API, and a later version of toast may change them.

## Add the part

Put `toast.Part()` into the file that holds the rows your toasts are about, before your own part:

```go
set, err := sqlitestore.Open(ctx, sqlitestore.Config{
    Dir: dir, Version: version,
    Files: []sqlitestore.File{{Name: "app", Parts: []sqlitestore.Part{toast.Part(), tables()}}},
})
```

`Config.DB` takes that file. A toast and the fact it reports are then one save: both are on the disk, or neither is.

## The functions your app gives toast

`Authorize`, `Active`, `Muted`, `Members` and `Head` run inside a save or a read that toast has open. Each gets it as `tx`.

- Read your own tables in the same file with that `tx` and the `ctx` that comes with it.
- Do not call `Save` or `Read` of the same file inside them. sqlitestore refuses that with `ErrNested`, and toast then takes the answer for a no.
- Reading another file, such as the one with the accounts, is allowed.
- Keep them quick. While toast has a save open, every other save of the file waits.

A statement that fails ends the whole save. When `Raise` or another call inside your save returns an error, return it from your save too.

## What tells your pages

Each save that writes toasts says that it changed `toast.KindMessages`, with the accounts it wrote for as keys. `DB.OnSaved` hears it, and `Tx.Numbers` gives its number. `Service.OnChange` calls your function once for each account after such a save. `toast.KindSends` is for toast's own delivery loop, and no page needs it.

## What is kept, and for how long

| What | Until |
| --- | --- |
| A closed toast, with what is known of its pushes | 30 days after it closed |
| A device whose last grant ended | 30 days after that |
| A condition that no longer holds | 30 days after it cleared |
| What a person has set | the account is deleted |

toast deletes them itself, once an hour. One person has at most 10,000 toasts, open and closed. At that bound a new toast is dropped, counted and logged, but never one of a `LockedBoth` kind.

`Forget` marks a deleted account. Its rows go once every security notice owed to it is out, a thousand toasts in each save, so an account with many toasts never holds up your app. A stop in the middle goes on at the next start.

## Backups and restores

A backup of your app holds what people have set in their notification settings, and nothing else of toast. Everything else would do harm when it comes back, because a browser that was shut out since the backup would be let in again.

- **After a restore** nobody is told of what the backup already knew. People keep their settings. Toasts begin anew, and each device has to press "Turn on" again, because the server no longer knows it. Your page sees it: the browser has given its permission, and `Resubscribe` answers `Unknown`.
- **A condition that still holds** is recorded by the first `Sync` and raises nothing, as after a first start. A kind with `RaiseAfterClear` raises again.
- **After `sqlitestore.Back`**, which returns to the state before an update, the toasts of that state are there again. The devices and the place in the security log are not, for the same reason.

## Sealed values

The address and the two keys of each browser, and the private push key, are sealed under your app's key file (`Config.Sealer`) before they reach the file. For `rotate-key`, give the app's key rotation toast's hook:

```go
hooks := map[string]sealed.ResealHook{"toast": toast.ResealHook(db)}
```

A key file that was replaced without a rotation opens nothing any more. toast then makes a new push key pair at its start, deletes the devices it can no longer open and logs `toast.key.replaced`. Raising toasts goes on as before.
