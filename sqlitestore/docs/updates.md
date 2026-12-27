# Updates

This page explains how tables change with a new version of your app. It is for the developer of an app.

## Steps

A `Part` is the tables of one owner: your app, or a library that brings its own. Each part has numbered steps, and a step's number is its place in the list.

```go
Steps: []sqlitestore.Step{
    {SQL: "create table notes(id integer primary key autoincrement, body text not null) strict"},
    {SQL: "alter table notes add column done int not null default 0"},
}
```

A step that somebody's data has gone through is never edited. A change is a new step. sqlitestore keeps a checksum of each step and refuses a file whose steps read differently now. White space does not count.

`Step.Do` is for what SQL cannot say, such as reading a text with your own parser. Its text has no checksum.

To replace a table, make the new one, copy the rows, drop the old one and rename the new one. Foreign keys rest while steps run. Before the change counts, sqlitestore checks every link.

`File.Gone` names a part you give up, such as that of a library your app no longer uses. Drop its tables in a step of your own.

## What an update does

1. It looks for room on the disk.
2. It copies every file that will change into a folder of its own, such as `before-7`.
3. It runs all missing steps, one transaction for each file.
4. It checks every link, and that each points at a table that exists.
5. It adds a list to the copies. From then on they are a state that you can go back to.

When a step fails, or the power goes, the copies are put back. So every file has the new form or none has. Then the next start tries again.

Stored data that breaks a rule of a new step, such as a new unique index, stops the update with `ErrRule`. Nothing has changed then.

A damaged or missing file is left out, and the others are updated. When its backup is restored, the backup goes through the same steps. A file of another version stops the whole update.

## An older version

An older version of your app refuses a file that has more steps than it knows, or a part it does not know, with `ErrNewer`.

`Back` with an empty name puts the files from before the newest change in place. The older version calls it, because it wrote them. What was saved since is not in them: a sign-in to another service that was renewed since has to be made again.

A person or a key that was removed since would be there again. `Part.WentBack` runs before your app does and decides about them. A part gets the file of today when that has gone through the same steps of this part. A part that an update has changed gets nothing of it, so end every sign-in then.

`Back` keeps what it replaces, so a second `Back` undoes the first. The newer version calls that one.

## What a change has replaced

The files that a change replaces stay in the live folder, in `before-1`, `before-2` and so on. A name never changes and is never given twice while the state is there. `Earlier` lists them, the newest first, and `Back` returns to one by its name.

- What an update has replaced goes with the next update. The updated files have its rows.
- What a restore, a `Back` or a reset has replaced stays for 30 days, or for `Config.KeepOld`. What was saved in it is nowhere else. So a person who took back the wrong backup, and then another one, still gets to where they began.
- A change that only brings files, such as a restore on an empty server, has replaced nothing.

These files take room on the disk, and they hold what was deleted since. Whoever wants that gone deletes the folder while your app is stopped.
