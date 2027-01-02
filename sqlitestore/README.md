# sqlitestore

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/sqlitestore.svg)](https://pkg.go.dev/github.com/cplieger/go/sqlitestore) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=sqlitestore%2Fgo.mod)](https://github.com/cplieger/go/blob/main/sqlitestore/go.mod)

sqlitestore keeps your Go app's data in SQLite files that survive power cuts, failing disks, updates of your app and backup tools that copy files while they are in use. It supports Linux only.

You write your own SQL. sqlitestore opens the files, changes their tables with an update, runs your saves and reads, and makes backups while your app runs. It uses [modernc.org/sqlite](https://pkg.go.dev/modernc.org/sqlite), which needs no C compiler, and one module by the same author. It is licensed under Apache-2.0.

## Why use it

sqlitestore is built for self-hosted apps: one program, its own files, and users who pull the plug, move folders and skip versions.

- When `Save` returns nil, the save is on the disk. When nobody can know that, the error says so.
- A lost log and a copy of a running app's file are refused by name. SQLite alone opens them and shows an older or a mixed state.
- An update changes all files of your app or none of them, and one call returns to the state before it.
- A backup is one checked file without a secret. Three more packages make it every night, keep your app's settings, and add a command for a bad day.
- Its tests cut the power around every sync and let each disk call fail.

Consider the driver alone if your data can be made again. Consider [Litestream](https://litestream.io) if you want every change copied to another place within seconds.

## Install

```sh
go get github.com/cplieger/go/sqlitestore@latest
```

## Usage

```go
c := sqlitestore.Config{
    Dir:     "/data/sqlite-live",
    Version: "1.0.0",
    Files: []sqlitestore.File{{
        Name: "notes",
        Parts: []sqlitestore.Part{{Name: "app", Steps: []sqlitestore.Step{
            {SQL: `create table notes(id integer primary key autoincrement, body text not null) strict`},
        }}},
    }},
}
set, err := sqlitestore.Open(ctx, c)
if errors.Is(err, sqlitestore.ErrMissing) && firstStart {
    set, err = sqlitestore.Create(ctx, c)
}
if err != nil {
    return err
}
defer set.Close(context.Background())
notes, err := set.DB("notes")
if err != nil {
    return err
}

err = notes.Save(ctx, func(ctx context.Context, tx *sqlitestore.Tx) error {
    _, err := tx.ExecContext(ctx, "insert into notes(body) values(?)", "buy milk")
    return err
})
```

One `Save` can hold thousands of rows: loop over `ExecContext`, or pass them as one JSON text to SQLite's [`json_each`](https://www.sqlite.org/json1.html#jeach). Temporary tables work too. SQLite writes over what is deleted, so delete values of several megabytes in saves of their own.

A read inside a save of the same file is refused with `ErrNested`, because it would not see what the save has done. So a library that asks your app something in the middle of a save hands over the open transaction: `func(ctx context.Context, tx *sqlitestore.Tx) error`.

`Open` never makes a file that was there before, because a disk that is not mounted looks like a first start. Your app decides that, and calls `Create`, which refuses when a backup or a key says that there was a store. A file that is new in a version of your app is made by the update.

## API

- Files: `Config`, `File`, `Part`, `Step`, `Open`, `Create`, `Left`, `Set`, `Back`, `Earlier`, `Confirm`.
- Work: `DB.Save`, `DB.Read`, `Tx`, and `One`, `All` and `Each`, which read rows into your types.
- Live pages: `Tx.Changed`, `Tx.Numbers`, `DB.OnSaved`.
- Backups: `DB.Backup`, `Restore`, `DB.Check`.
- Tests: the package `storetest`.
- Nightly backups: the package [backup](https://pkg.go.dev/github.com/cplieger/go/sqlitestore/backup), `DB.BackupWith` and `Look`.
- Commands: the package [storecmd](https://pkg.go.dev/github.com/cplieger/go/sqlitestore/storecmd), `Examine`, `ReadClosed` and `Reset`.
- Settings: the package [settings](https://pkg.go.dev/github.com/cplieger/go/sqlitestore/settings).
- How the store and a file are: `Set.Conditions`, `DB.State`, `ConditionCodes`, `Metrics`, `DB.Stopped`, `DB.Limit`, `DB.SoftLimit`, `DB.Rewrite`.
- The key of the app: `Set.CheckKey`, `Set.NewKey`, `Set.AnnounceKey`.
- For the memory limit of a container: `MemoryPerFile`, which is not Go's memory.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/sqlitestore).

## What to tell your users

- The folder of the live files belongs on a local disk. On NFS or SMB sqlitestore refuses to start, because SQLite's log does not work there.
- A backup tool saves your app's own backups and leaves the live folder out. A copy of the live folder made while the app ran is refused, except on FUSE.
- Moving the app means: stop it, move the whole folder, start it.

## Unsupported by design

sqlitestore writes no SQL for you, builds no lists or pages, deletes no old rows by itself and repairs no single row. Its one schedule is the hour of the nightly backups. Two programs cannot share a file. No save covers two files, and no save runs inside another.

## Documentation

- [Files and errors](docs/files.md): the folder, and what each error asks of your app.
- [Updates](docs/updates.md): the steps, and the way back.
- [Backups](docs/backups.md): what one holds, and restoring.
- [Nightly backups](docs/nightly-backups.md): every night, and by a button.
- [Commands for the server](docs/commands.md): the command `store`, for the day your app does not start.
- [Settings](docs/settings.md): stored, checked and sealed.
- [Conditions](docs/conditions.md): what is wrong with the store or its backups, for your status, metrics and log.
- [Testing your app](docs/testing.md): failing saves, your queries and tables, and the last release's files.
- [The key of your app](docs/key.md): a key file that is missing, or that of another installation.
- [Metrics](docs/metrics.md): the figures of the store and its backups, ready for your registry.
- [Log lines](docs/log-lines.md): each line that sqlitestore writes, for the page on monitoring of your app.
- [Upgrading](docs/migrating.md): what to edit for a newer version.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
