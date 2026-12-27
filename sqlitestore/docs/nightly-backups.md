# Nightly backups

This page shows how your app makes backups every night and by a button with the package `backup`. It is for the developer of an app. What a backup holds is on the page [Backups](backups.md).

## Setting it up

```go
backups, err := backup.New(ctx, backup.Config{
    Store: config, // the one you open the store with
    App:   "notes",
    Dir:   "/data/backups",
    Keep:  map[string]backup.Keep{"archive": {Nightly: 2, ByHand: 2}},
})
```

A file that `Keep` does not name keeps 7 nightly backups, 7 by hand and 3 by an API key. A file that it names keeps exactly what it says, and 0 is none.

The package has no clock. Your own schedule asks it when the next backup is due:

```go
for {
    timer.Reset(time.Until(backups.Next(time.Now().In(zone), 2)))
    select {
    case <-timer.C:
        _, err := backups.Run(ctx, set, backup.Nightly, "")
        // log err, State has it too
    case <-ctx.Done():
        return
    }
}
```

A night that was missed is due at once after the next start. After a failure the next try is due an hour later.

## What a run does

- It makes one file for each file of the store, `notes-20261227T010000Z.db`. The time is UTC. All files of one run have the same time.
- It writes under a name that begins with `.partial-`. Tell your users to leave such names out of their own backup program.
- It removes the oldest backups of the same kind when the new one is there. It never removes the newest good one, and never a file it has not made.
- When nothing has changed since the newest backup, a nightly run makes none. The newest one counts as made tonight, and `Backup.Seen` says so.

While it runs, the disk of the live folder needs room for up to two more copies of the largest file.

## The list and a restore

`List` reads the folder. Each backup says when, why and by whom it was made, by which version of your app, what it does not hold, and how many rows each table has. That stands in the backup itself, so the list is right after the live folder is lost.

`Fits` is empty when this version can take a backup back. `OtherKey` says that your app seals with another key now, so a person has to give every sealed secret again.

For a restore take the name from the list, close the store, and call `sqlitestore.Restore` with `backups.Path(ctx, name)`.

## Another folder

`MoveTo` sends the backups to a folder a person has chosen, such as a network share. Call it when that setting changes. Your own folder keeps a small file, `elsewhere`, with the path. So your app finds its backups after it has lost the store, where the setting was.

When the folder is not there, a run fails with `ErrFolderGone` and writes nothing elsewhere.

## How it stands

`State` has the time of the last good and the last failed backup of each file, and which one is being made. Its conditions are:

| Code | What it means |
| --- | --- |
| `backup_late` | the nightly backup is two hours late |
| `backup_failed` | the last try has failed |
| `backup_folder_gone` | the chosen folder is not there |
