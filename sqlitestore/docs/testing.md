# Testing your app

This page shows what the package `sqlitestore/storetest` checks for you. It is for the developer of an app. Import it in tests only.

## A store for a test

```go
db := storetest.DB(t, appPart) // one file with your tables, closed when the test ends
```

`storetest.Create` does the same for several files. For your app's own opening function, give it a folder below `t.TempDir()`.

A store also works inside a bubble of `testing/synctest`. There your test moves the clock on by days without waiting, for what your app does each night or drops after a month.

## A save or a read that fails

| Call | What your app sees |
| --- | --- |
| `RefuseSaves(t, db, sqlitestore.ErrFull)` | Every save fails with this error at its end, and nothing is stored |
| `FailReads(t, db, err)` | Every read fails before it runs |
| `LoseTrack(t, db, storetest.Stored)` | The next save ends with `ErrUnknown` and the file stops. After opening it again, the save is there |
| `LoseTrack(t, db, storetest.Lost)` | The same, and the save is not there |
| `AtCommit(t, db, before, after)` | Your functions run right before and right after each commit |

The first two and `AtCommit` return a function that ends them. All end with the test. Several can stand at one file at the same time.

For a statement inside a save that finds the disk full, give the file a small limit with `db.Limit`. SQLite then fails as it does on a full disk.

Test both ends of `LoseTrack`. An app that saves again after `ErrUnknown` must not store the same thing twice.

`AtCommit` is for a test that kills your program. The test starts itself again as a second process. That process writes a line in `before` or `after` and waits, and the test kills it there. Killed in `before`, the save must be gone. Killed in `after`, it must be there.

## Your queries

```go
storetest.Queries(t, db, ".", "../jobs")
```

This reads the Go files of these folders and compiles every SQL statement in them, joined from your constants too. SQLite then finds a wrong table, a wrong column or a mistake, and nothing runs. It does not find a statement that your code puts together from variables or with `fmt.Sprintf`. Hand such a statement to `storetest.Compile`. The SQL of your steps is left out, because an old step is right for the tables of its time.

Both refuse `insert or replace`. It deletes the row that is in the way, with everything that hangs on it. Write `on conflict ... do update` instead.

```go
storetest.NoScan(t, db, "notes", "select id from notes where body = ?")
storetest.NoScan(t, db, "notes", "select id from notes where body like ?", "milk%")
```

This fails when the statement walks through all of `notes` or of one of its indexes, in a trigger of yours too. Use it for the tables that grow. Give the values where the plan hangs on them, as with `like` or with an index on some rows only. A walk that `limit` ends early is reported as well, so leave such a statement out.

## Your tables

```go
storetest.Rules(t, toastPart, appPart)
storetest.Schema(t, db, "testdata/schema.sql")
```

`Rules` reports what no start checks:

- a table that is not `strict`
- a table of a library that does not begin with the name of its part
- a key column `id` without `autoincrement`, so that a new row can get the number of a deleted one
- a search table that keeps its own copy of the text

`Schema` compares the tables with a file in your repository, so that whoever reads a change sees what happens to them. Write the file with `UPDATE_GOLDEN=1 go test ./...`.

## Your backups

```go
fill(t, db)                                     // a row in every table, a value in every column
storetest.Backup(t, db, "testdata/backup.txt")
```

`Backup` makes a backup and compares what is in it with a file in your repository:

```text
notes: id, body, done
sessions: no rows
users: id, name, token = NULL
```

So whoever adds a column sees that it goes into the backups of your users, and asks whether it is a secret. An empty table fails the test. A column without a value reads `never filled`, because nobody can tell then what the backup makes of it. The file tells whether a column has a value in the backup, not in how many rows, and it does not list the columns of a table that is left out.

An FTS5 search table stands there as the tables SQLite makes for it. `<name>_content` holds a text of its own, and `<name>_docsize` has rows when the backup keeps its index.

The test also fails when a rule of a table does not take what a backup changes, such as a `check` on a secret column. It finds that only for the rows you filled, so fill one of each kind.

## The last release

Keep the live folder of your last release in the repository, with a row in every table. Close the store first, then copy its `.db` and `.db-wal` files.

```go
dir := storetest.Folder(t, "testdata/release-1.4") // a copy, the kept folder stays as it is
store, err := app.OpenStore(ctx, dir)              // your own function, so its new steps run
// ...
storetest.Rows(t, db, "testdata/release-1.4.rows", "notes", "users")
```

`Rows` compares the rows with a file, one line for each. It shows what an update keeps and what it changes.
