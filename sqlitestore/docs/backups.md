# Backups

This page explains what a backup of sqlitestore holds, and how it comes back. It is for the developer of an app.

## What a backup holds

`DB.Backup` writes one SQLite file of one moment while saves go on. It appears under its name only when it is whole, checked and on the disk. Until then its name begins with `.partial-`.

A backup holds all tables. Two lists of a `Part` say what stays out:

- `NoBackup` names tables whose rows are left out: what a scan gives again, and what must not come back to life, such as sessions.
- `Secret` names columns that are `NULL` in a backup. They have to allow that.

The index of an FTS5 search table is left out as well when its text lies in another table.

Put your backups beside the live folder, never into it. For each backup the disk needs up to twice the size of the file for a moment.

## Restoring

`Restore` puts a backup in the place of a file while the set is closed. It does this:

1. It refuses a file that was copied while an app ran.
2. It keeps the file of today in `before`, so `Back` returns to it.
3. It runs the steps the backup lacks.
4. It raises the highest number given in each table to that of today, so no number is given twice.
5. It fills the search tables.
6. It calls `Part.Restored`, which can read the file of today.

Use `Part.Restored` for what only today's file has: keys to other services, or what your app has made elsewhere since the backup.

When the file of today cannot be read, `Restore` returns `ErrToday` and changes nothing. Ask a person, and set `WithoutToday` when they want to go on.

A power cut during `Restore` leaves the old file or the new one.
