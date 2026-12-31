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
case err != nil || checked != nil: // nobody knows: make no key
case sealer.KeyIDs().Current != "": // all is well
case k.Sealed == 0:                // nothing would be lost
    err = keys.Create(ctx)         // the next start notes its name
default:                           // the key file is missing
}
```

`CheckKey` looks at all files and parts of the store, and opens nothing. Call it outside of a save. Beside a damaged file it answers by the others and gives the error too. `k.Foreign` can be true then as well, so ask for it first. The store itself reports the damaged file among its [conditions](conditions.md). `k.Sealed` is how many values are sealed. A sealed file beside the store is not in that number, so an app that has one makes no new key while the file is there.

With a missing or a foreign key your app goes on without its secrets and says which file it needs. [`health`](../../health/docs/conditions.md) has a condition for each, `KeyFileMissing` and `KeyFileForeign`. Save no new secret with a foreign key, or one store has values of two keys. When the right file is back, everything opens as before.

The store keeps the name of each key it was sealed with, which is no secret. So a changed key is known from the first start that has both in its file. A restore keeps the names, and a backup does not carry them to another machine.

## When the key is lost

Only a person decides that. Make the new key then, and tell the store with `set.NewKey(ctx, keys.Sealer())`, or the next start takes it for that of another installation. The old values stay, and your app asks for each one again. `k.Sealed` is how many there are.
