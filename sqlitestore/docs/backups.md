# Backups

This page explains what a backup of sqlitestore holds, and how it comes back. It is for the developer of an app.

## What a backup holds

`DB.Backup` writes one SQLite file of one moment while saves go on. It appears under its name only when it is whole, checked and on the disk. Until then its name begins with `.partial-`.

A backup holds all tables. Two lists of a `Part` say what stays out:

- `NoBackup` names tables whose rows are left out: what a scan gives again, and what must not come back to life, such as sessions.
- `Secret` names columns that are `NULL` in a backup. They have to allow that.

`Open` refuses a list that cannot work: a table or column that is not there, a column that must have a value, or a table left out that another one points at.

The index of an FTS5 search table is left out as well when its text lies in another table. One with `content=''` has only an index, and the store cannot fill it again. To keep it out of your backups, name it in `NoBackup` and fill it after `Part.Restored`.

Put your backups beside the live folder, never into it. While a backup is made, the disk of the live folder holds up to two more copies of the file. The first one still has the secrets, so it never lies in the folder of the backups. That folder can be on a network share: only the finished file goes there.

## Restoring

`Restore` puts a backup in the place of a file while the set is closed. Give it one for each file that has to come back: it takes all of them or none. For each it does this:

1. It refuses a file that was copied while an app ran, and a backup of another file. It also refuses one with a table, a trigger or a view that your steps do not make, with `ErrForeign`. A backup can come from anybody, and a trigger in it would act during the restore. To know that, it runs your steps on an empty file, as `Create` does.
2. It keeps the file of today beside the new one, so `Back` returns to it.
3. It runs the steps the backup lacks.
4. It raises the highest number given in each table to that of today, so no number is given twice.
5. It empties what `NoBackup` and `Secret` name, for a file that somebody made by hand.
6. It fills the search tables. On one server, 90 MB of text took 45 seconds, and 200 seconds for an index of parts of words (`trigram`).
7. It calls `Part.Restored`, which can read the file of today. Foreign keys hold then, so a row you delete takes along what hangs on it.

Use `Part.Restored` for what only today's file has: keys to other services, or what your app has made elsewhere since the backup.

When the file of today is damaged, has not gone through the steps of this version, or is gone while its log is still there, `Restore` returns `ErrToday` and changes nothing. `FileOf` names the file. Ask a person, and set `WithoutToday` when they want to go on. A part whose own steps are the same still gets that file, if it can be read.

When `Restore` returns an error, the old files are in place. A power cut during `Restore` leaves the old files or the new ones, never one of each. If the disk also fails while the old files are put back, the next start leaves all files old or all files new.
