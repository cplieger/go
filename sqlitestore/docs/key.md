# The key of your app

This page shows how your app finds out at its start whether its key fits what is stored. It is for the developer of an app that seals passwords or tokens with a key file of [`sealed`](https://pkg.go.dev/github.com/cplieger/go/core/sealed).

Without its key no secret opens. A disk that comes late at one start looks the same as a lost key, and with a new key every stored secret is useless. The key file of another installation, such as after a mix-up of two folders, opens nothing either.

## Name what is sealed

Each part names the columns whose values your key has sealed:

```go
sqlitestore.Part{
    Name:   "connections",
    Steps:  steps,
    Secret: []string{"connections.token"}, // stays out of a backup
    Sealed: []string{"connections.token"},
}
```

A sealed column never goes into a backup, so it stands in `Secret` too, or its table in `NoBackup`. sqlitestore refuses a part where it does not. A library that seals names its own columns, as [`settings`](settings.md) does. The hash of a password is not sealed.

Seal everything with the key file itself, or with a key that you derive from it. A second key in a table of the store would stay out of every backup, as every secret does, and after a restore nothing that it has sealed opens.

## Look at the start

```go
keys, err := sealed.OpenKeyFile(ctx, "/config/notes.key") // makes no key
sealer := &sealed.Sealer{}                                // has none
if err == nil {
    sealer = keys.Sealer()
}
// open the store with that sealer, then:
k, checked := set.CheckKey(ctx, sealer)
switch {
case k.Foreign:                    // the key file of another installation
case !k.Newer.IsZero():            // the key file from before, a later one is missing
case err != nil || checked != nil: // nobody knows: make no key
case sealer.KeyIDs().Current != "": // all is well
case k.Sealed == 0:                // nothing would be lost
    if err = keys.Create(ctx); err == nil {
        err = set.NewKey(ctx, keys.Sealer()) // the store notes its name
    }
default:                           // the key file is missing
}
```

`CheckKey` looks at all files and parts of the store, and opens nothing. Call it outside of a save. Beside a damaged file it answers by the others and gives the error too. `k.Foreign` and `k.Newer` can be set then as well, so ask for them first. The store itself reports the damaged file among its [conditions](conditions.md). It takes your sealer, or what `sealed.OpenKeyFileReadOnly` returns. So an app that waits for the right file can look again and again, writes nothing meanwhile, and opens the file for good once it fits. `k.Sealed` is how many values are sealed. A sealed file beside the store is not in that number, so an app that has one makes no new key while the file is there.

Without the right key your app goes on without its secrets and says which file it needs. [`health`](../../health/docs/conditions.md) has a condition for each: `KeyFileMissing`, `KeyFileForeign`, `KeyFileOlder` with the day from `k.Newer`, and `KeyFileUnusable` for a file that is there and holds no key that your app can read. When the right file is back, everything opens as before.

What is sealed with a wrong key meanwhile would not open then. So as long as the last `CheckKey` with a key found it foreign or older, a section of [`settings`](settings.md) saves no secret: the error is `sqlitestore.ErrWrongKey`, which is `sealed.ErrNoKey` too. All else in it can be saved. In a save of your own, ask `tx.MaySeal(sealer)` before you seal something. It ends with `set.NewKey`, or with a `CheckKey` that finds the key right.

The store keeps the name of each key it was sealed with, which is no secret. So a changed key is known from the first start that has both in its file. A restore keeps the names, and a backup does not carry them to another machine.

Somebody can also find an old key file and put it in the place of the new one. `k.Newer` is the day since when the store has had the later key. What was sealed since then does not open, and what is older does. Say which file is missing. No new secret can be saved until the right file is back. When the person wants to go on with the old key, call `set.NewKey` with it: it is the last one again, and your app asks for what was sealed since.

## When the key file goes while your app runs

Your app still has the key, and a start would lose it. So do not let your app start itself again before the file is back. Give `KeyGone` in the `backup.Config`, which rests on what your condition `key_file_gone` rests on. Once it says true, let it do so until a look has found the key in its place again: a folder that your app may not enter is no sign of that. While it says true, `Backups.Ask` refuses a restore, and no run removes a backup. Give the [command on the server](commands.md) one too, or it tells a person to stop your app.

## When the key is lost

Only a person decides that. Make the new key then, and tell the store with `set.NewKey(ctx, keys.Sealer())`, or the next start takes it for that of another installation. The old values stay, and your app asks for each one again. `k.Sealed` is how many there are.
