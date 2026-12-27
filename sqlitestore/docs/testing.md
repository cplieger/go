# Testing your app

This page shows what the package `sqlitestore/storetest` checks for you. It is for the developer of an app. Import it in tests only.

## A store for a test

```go
db := storetest.DB(t, appPart) // one file with your tables, closed when the test ends
```

`storetest.Open` does the same for several files. For your app's own opening function, give it a folder below `t.TempDir()`.

## A save or a read that fails

| Call | What your app sees |
| --- | --- |
| `RefuseSaves(t, db, sqlitestore.ErrFull)` | Every save fails with this error at its end, and nothing is stored |
| `FailReads(t, db, err)` | Every read fails before it runs |
| `LoseTrack(t, db, storetest.Stored)` | The next save ends with `ErrUnknown` and the file stops. After opening it again, the save is there |
| `LoseTrack(t, db, storetest.Lost)` | The same, and the save is not there |
| `AtCommit(t, db, before, after)` | Your functions run right before and right after each commit |

The first two and `AtCommit` return a function that ends them. All end with the test.

Test both ends of `LoseTrack`. An app that saves again after `ErrUnknown` must not store the same thing twice.

`AtCommit` is for a test that kills your program. The test starts itself again as a second process. That process writes a line in `before` or `after` and waits, and the test kills it there. Killed in `before`, the save must be gone. Killed in `after`, it must be there.

## Your queries

```go
storetest.Queries(t, db, ".", "../jobs")
```

This reads the Go files of these folders and compiles every constant text that begins as an SQL statement. SQLite then finds a wrong table, a wrong column or a mistake, and nothing runs. Hand a statement that your code puts together to `storetest.Compile`.

Both refuse `insert or replace`. It deletes the row that is in the way, with everything that hangs on it. Write `on conflict ... do update` instead.

```go
storetest.NoScan(t, db, "select id from notes where body = ?", "notes")
```

This fails when SQLite would read all of `notes` for the statement. Use it for the tables that grow.

## Your tables

```go
storetest.Rules(t, toastPart, appPart)
storetest.Schema(t, db, "testdata/schema.sql")
```

`Rules` reports what no start checks:

- a table that is not `strict`
- a table of a library that does not begin with the name of its part
- a key column `id` without `autoincrement`, so that a new row can get the number of a deleted one
- a name in `NoBackup` or `Secret` that is not there, a secret column that may not be `NULL`, and a link from a table in the backup to one that the backup empties
- a search table that keeps its own copy of the text, or keeps deleted words

`Schema` compares the tables with a file in your repository, so that whoever reads a change sees what happens to them. Write the file with `UPDATE_GOLDEN=1 go test ./...`.

## The last release

Keep the live folder of your last release in the repository, with a row in every table. Close the store first, then copy its `.db` and `.db-wal` files.

```go
dir := storetest.Folder(t, "testdata/release-1.4") // a copy, the kept folder stays as it is
store, err := app.OpenStore(ctx, dir)              // your own function, so its new steps run
// ...
storetest.Rows(t, db, "testdata/release-1.4.rows", "notes", "users")
```

`Rows` compares the rows with a file, one line for each. It shows what an update keeps and what it changes.
