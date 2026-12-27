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

## What an update does

1. It looks for room on the disk.
2. It copies every file that will change into the folder `before.new`.
3. It runs all missing steps, one transaction for each file.
4. It checks every link, and that each points at a table that exists.
5. `before.new` becomes `before`.

When a step fails, or the power goes, the copies are put back. So every file has the new form or none has. Then the next start tries again.

Stored data that breaks a rule of a new step, such as a new unique index, stops the update with `ErrRule`. Nothing has changed then.

A file that does not open is left out, and the others are updated. When its backup is restored, the backup goes through the same steps.

## An older version

An older version of your app refuses a file that has more steps than it knows, or a part it does not know, with `ErrNewer`.

`Back` puts the files from before the newest change in place, for the version that wrote them. What was saved since is not in them. `Back` keeps what it replaces, so a second `Back` undoes the first.

`Part.From` is the oldest step your app still opens. Raise it when a version should come after another one, and keep the steps before it: a new file goes through them.
