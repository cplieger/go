# Nightly backups

This page shows how your app makes backups every night and by a button with the package `backup`. It is for the developer of an app. What a backup holds is on the page [Backups](backups.md).

## Setting it up

```go
backups, err := backup.New(backup.Config{
    Store: config, // the one you open the store with
    Open:  func() *sqlitestore.Set { return app.store() },
    App:   "notes",
    Dir:   "/data/backups",
    Keep:  map[string]backup.Keep{"archive": {Nightly: 2, ByHand: 2, ByKey: backup.None}},
})
```

A file keeps 7 nightly backups, 7 by hand and 3 by an API key. `Keep` names what is different, and `backup.None` makes none of a kind.

Then start it beside your app. It ends with the context:

```go
go backups.Nights(ctx, func() int { return 2 }) // the hour, from your settings
```

The hour is that of the container's clock, `TZ`. An app with a schedule of its own asks `Next` when a backup is due, at least once an hour, and calls `Run`.

A night that was missed is due at once after the next start. After a failure the next try is due an hour later. A file that has its backup of this night is left out of such a try.

## What a run does

- It makes one file for each file of the store, `notes-20261227T010000Z.db`. The time is UTC. All files of one run have the same time.
- It writes under a name that begins with `.partial-`. Tell your users to leave such names out of their own backup program.
- It removes the oldest backups of the same kind when the new one is there. It never removes a file it has not made, nor the backups of another store: a new store in the place of a lost one does not push out what is left of that. So after a restore on an empty server the older backups stay until a person removes them.
- It reads what it has written back and compares it. A backup that does not come back as it was written, or that cannot be read, counts as a failure and removes no other one.
- When nothing has changed since the night before, the new backup takes the place of that one. So the ones you keep reach further back. `Backup.Since` says since when nothing has changed.
- After a nightly run it gives the room of deleted rows back to the disk, when at least half of a file is free and that is 64 MB or more. It writes the file anew for that with `DB.Rewrite`, and saves wait for 2 or 3 seconds for each 100 MB that stay.
- It makes no backup when the room is short, and says how much is missing. The disk of the live folder needs room for up to two more copies of the largest file.

## The list and a restore

`List` reads the folder. Each backup says when, why and by whom it was made, by which version of your app, what it does not hold, and how many rows each table has. That stands in the backup itself, so the list is right after the live folder is lost, and after a person has given a file another name. What you hand in as `who` stands there as it is.

A file with the name of a backup that cannot be read is in the list as `store_damaged`. No run removes it. Damage further in shows only at a restore, which then changes nothing.

`Fits` is empty when this version can take a backup back. `OtherKey` says that your app seals with another key now, so a person has to give every sealed secret again.

```go
// close the store
err := backups.Restore(ctx, backup.Choice{Names: names}) // names of the list
// open the store again
```

Backups of one run have the same `Made` and belong together. `Restore` takes one for each file you name, all of them or none.

| Error | What it means | What your app does |
| --- | --- | --- |
| `backup.ErrOthersCanChange` | the rights of the file or its folder let somebody else change it | asks a person, and sets `Trusted` |
| `sqlitestore.ErrToday` | what only today's file has would be lost, such as keys | asks a person, and sets `WithoutToday` |
| `sqlitestore.ErrNewer` | a newer version of your app made it | says which version |
| `sqlitestore.ErrDamaged` | the backup is damaged | names another one |
| `sqlitestore.ErrForeign` | somebody has changed the backup: it has tables or triggers your app does not make | says so, and names another one |

Look for `ErrToday` first. It can hold one of the last two, and then that is about the file of today.

A restore replaces everything since the backup. Let only an admin start it, say what will be gone, and ask for a fresh sign-in first. What it has replaced stays for 30 days: `sqlitestore.Earlier` lists it, and `sqlitestore.Back` returns to it. Then tell the person what they have to give again: the secrets that [Settings](settings.md) calls `again`, and those of your own tables.

`Source` says from which backup a file was restored and when, also when that was done by the command on the server. Use it to tell the person once what they see now.

Before a first start look into the list. An app that has lost its store and still has backups is not new: offer them, and do not call `Create`.

## Another folder

`MoveTo` sends the backups to a folder a person has chosen, such as a network share. Call it when that setting changes. Your own folder keeps a small file, `elsewhere`, with the path. So your app finds its backups after it has lost the store, where the setting was.

`MoveTo` also puts a small file, `.backups-of-notes`, into the chosen folder. When it is missing, or is not the one `elsewhere` knows, the share is not mounted. A run fails with `ErrFolderGone` then and writes nothing elsewhere. `Folder.Dir` names the folder. A person whose share was replaced chooses the folder once more.

`From` reads another folder, for a person who has brought backups from elsewhere or whose share is gone. The command [`store`](commands.md) uses it. Never give it a path from a request.

Two machines or two apps can have their backups in the same folder. Each counts and removes only its own.

## How it stands

`State` has the time of the last good and the last failed backup of each file, and which one is being made. `Config.Changed` is called when a run has changed that, so an open page needs no timer. Of several conditions the one that says most comes first:

| Code | What it means |
| --- | --- |
| `backup_folder_gone` | the chosen folder was not there at the last try |
| `backup_failed` | the last try has failed |
| `backup_late` | a nightly backup is two hours late |
| `backup_old_stay` | the last run could not remove a backup that is too old, so the folder grows |
