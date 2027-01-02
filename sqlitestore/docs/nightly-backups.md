# Nightly backups

This page shows how your app makes backups every night and by a button with the package `backup`. It is for the developer of an app. What a backup holds is on the page [Backups](backups.md).

## Setting it up

```go
backups, err := backup.New(backup.Config{
    Store: config, // the one you open the store with
    Open:  func() *sqlitestore.Set { return app.store() },
    App:   "notes",
    Keep:  map[string]backup.Keep{"archive": {Nightly: 2, ByHand: 2, ByKey: backup.None}},
})
```

The backups go into the folder `backups` beside the one of the store, until a person chooses another. If yours lies elsewhere, name it in `Dir`.

A file keeps 7 nightly backups, 7 by hand and 3 by an API key. `Keep` names what is different, and `backup.None` makes none of a kind. What is beyond the number goes when the next one of its kind is made, and in each night, also when the nightly backups are off.

How many stay is a setting for your users too. Call `SetKeep` at your start and when that setting changes. With `Nightly: backup.None` for every file the nightly backups are off, and nothing is late. Those that are there stay until a person removes them.

A lower number removes backups with the next run. Where nobody could take that back, give `KeepAll`: all backups stay while it returns true, and for 24 hours after that. An app with accounts returns true while they do not open, since nobody can sign in then. An app with a key file also gives `KeyGone`, which says that the file has gone while the app runs, and then no backup is removed either. It says only what is so now. Let `Nights` run on meanwhile, or `Next` at least once an hour, also when the accounts did not open at the start: a backup of what is there does no harm, and only they write down that nobody can sign in. The library writes it down in `keep-all.json` beside the live files, so the 24 hours hold over a restart too, as when somebody puts the key file back and starts the app. The next run after them removes all that is beyond the number.

When your app needs something in the store that another program keeps in a file, `Before` puts it there before each run that has a backup to make. An error in it makes the run a failed one. It must not call `Run`.

Then start it beside your app. It ends with the context. If a share no longer answers, that takes a few seconds:

```go
go backups.Nights(ctx, func() (int, *time.Location) { return 2, zone }) // both from your settings
```

With a `nil` zone the hour is that of the container, `TZ`. A time zone such as `Europe/Paris` needs the list of time zones, which a small image may not have. Import `time/tzdata` then. An app with a schedule of its own asks `Next` when a backup is due, at least once an hour, and calls `Run`.

A night that was missed is due at once after the next start. After a failure the next try is due 15 minutes later. A file that has its backup of this night is left out of such a try.

## What a run does

- It makes one file for each file of the store, `notes-20261227T010000Z.db`. The time is UTC. All files of one run have the same time. When a stop cuts a night short, the files that are missing are made up for after the next start, with the time of then.
- It writes under a name that begins with `.partial-`. Tell your users to leave such names out of their own backup program.
- It removes the oldest backups of the same kind when the new one is there. It never removes a file it has not made, nor the backups of another store: a new store in the place of a lost one does not push out what is left of that. So after a restore on an empty server the older backups stay until a person removes them.
- It reads what it has written back and compares it. A backup that does not come back as it was written, or that cannot be read, counts as a failure and removes no other one.
- One date has one nightly backup, by the date in the name of the file. When a person moves the hour, the second one of a date takes the place of the first. So neither a new hour nor another time zone pushes out older ones.
- When nothing has changed since the night before, the new backup takes the place of that one. So the ones you keep reach further back. `Backup.Since` says since when nothing has changed.
- After a nightly run it reads each file of your app and checks it with `DB.Check`, also when the nightly backups are off. If something is wrong, `DB.State` has the condition `store_damaged` until a later check finds nothing, also after a restart. Tell a person to bring back a backup. No good backup is lost meanwhile, because a damaged file makes no new one.
- Before that it gives the room of deleted rows back to the disk, when at least half of a file is free and that is 64 MB or more. It writes the file anew for that with `DB.Rewrite`, and saves wait for 2 or 3 seconds for each 100 MB that stay.
- It makes no backup when the room is short, and says how much is missing. The disk of the live folder needs room for up to two more copies of the largest file.

## The list and a restore

`List` reads the folder. Each backup says when, why and by whom it was made, by which version of your app, what it does not hold, and how many rows each table has. That stands in the backup itself, so the list is right after the live folder is lost, and after a person has given a file another name. What you hand in as `who` stands there as it is.

`SameDisk` says that the backups lie on the same file system as the live files. One broken disk takes both then, so tell the person to choose another folder.

A file with the name of a backup that cannot be read is in the list as `store_damaged`, and one that your app may not read as `store_no_access`, as after a copy made by root. No run removes either. Damage further in shows only at a restore, which then changes nothing.

`OthersCanChange` and `OthersCanRead` say what the rights of the file and its folders let other people do. Show it in one line, and leave the rest to the person: how they keep their backups is theirs to decide, and no restore is refused because of it. A backup in which somebody has added a table or a trigger is refused, as `foreign`.

`Fits` is empty when this version can take a backup back. `OtherKey` says that your app seals with another key now, so a person has to give every sealed secret again. A backup that names no key does not say it, such as one by the command.

A store that is open cannot be replaced. So your app writes down what a person wants, starts again, and carries it out before it opens the store:

```go
// in the handler, while the app runs
err := backups.Ask(ctx, backup.Choice{Names: names, Who: "Alice"}) // names of the list
// without an error: end the process, or start again inside it

// at every start
err := backups.CarryOut(ctx) // without a wish it does nothing
store, err := sqlitestore.Open(ctx, config) // whatever CarryOut has returned
```

`Last` says afterwards what was asked for, by whom, when, and how it went. Your app often ends before its page has heard the answer to `Ask`: give each wish a name of its own in `Choice.Wish`, and the page finds it in `Last`. `Refused` is empty when it was done. Otherwise it has a code, and nothing has changed.

- A wish counts for one hour. A server that was off for days does not replace its data by surprise.
- When the store is still open, `CarryOut` returns `sqlitestore.ErrLocked`, and the wish waits for the next start.
- When the context ends in the middle, as at a stop, `CarryOut` puts everything back, and the next start tries once more.
- A share that no longer answers holds up no start: after a minute without an answer, or 2 minutes for 1 MB of a backup, everything is put back and `Refused` is `folder_gone`.
- Otherwise a wish that was begun is never tried again by itself. After a power cut in the middle `Last` looks into the store: either it was done, or `Refused` is `cut_short`, and a person can ask again.
- `Choice.Back` names a state from before an update or a restore, from `sqlitestore.Earlier`, or is `backup.Newest`.
- `Change.File` names the file a refusal is about: losing today's notes and losing today's people are two questions.
- While one wish waits, a second `Ask` is `backup.ErrAsked`. `Withdraw` takes back the one that waits, and `Refused` is `withdrawn` then. `Backups.Reset` and the command `store reset` do that too: who begins anew does not want an old backup an hour later.

An app that can close its store and open it again while it runs calls `Restore` between the two. The command `store restore` does the same. `Last` knows of both when they were done. Their refusals are only returned.

Backups of one run have the same `Run` and belong together. Show them as one line, and name one for each file. Do not put them together by `Made`: two servers can use one folder, and both begin at the same second. Only a backup by an older version has no `Run`. Those with the same `Made` belong together when no file is there twice. They come back all together or not at all.

`Ask` refuses at once what can be seen before. It is `backup.ErrNoAccess` for a backup that your app may not read, and `backup.ErrKeyGone` while `Config.KeyGone` says true: your app alone still has the key then, and the start that carries out the wish would lose it. Say that the key file has to be put back first. The other errors come from `CarryOut` and `Restore`, and `Last` has the code:

| Error | Code | What it means | What your app does |
| --- | --- | --- | --- |
| `sqlitestore.ErrToday` | `today_unreadable` | what only today's file has would be lost, such as keys, and with `Back` what was removed since is there again | asks a person, and names the file in `WithoutToday` |
| `sqlitestore.ErrNewer` | `newer` | a newer version of your app made it | says which version |
| `sqlitestore.ErrOlder` | `older` | it is the state before an update, and only the version from before goes back to it | does not offer it: `Past.Fits` says so |
| `sqlitestore.ErrDamaged` | `damaged` | the backup is damaged | names another one |
| `sqlitestore.ErrForeign` | `foreign` | somebody has changed the backup: it has tables or triggers your app does not make | says so, and names another one |
| `sqlitestore.ErrNoRoom` | `no_room` | the disk is too full | says so |
| `backup.ErrNotOurs`, `sqlitestore.ErrNothingBefore` | `unknown` | it is no longer there | shows the list again |
| `backup.ErrFolderGone`, `sqlitestore.ErrSilent` | `folder_gone` | the folder of the backups is not there, or a share no longer answers | says so, and that nothing has changed |
| any other | `failed` | the log has it | says so |

Look for `ErrToday` first. It can hold one of the last two, and then that is about the file of today.

A restore replaces everything since the backup. Let only an admin start it, say what will be gone, and ask for a fresh sign-in first. What it has replaced stays for 30 days: `sqlitestore.Earlier` lists it, and `sqlitestore.Back` returns to it. Then tell the person what they have to give again: the secrets that [Settings](settings.md) calls `again`, and those of your own tables.

`Source` says from which backup a file was restored and when, also when that was done by the command on the server. Use it to tell the person once what they see now.

An app that has lost its store and still has backups is not new. `Create` returns `sqlitestore.ErrLost` then: when the folder `backups` beside the live one has a backup or names another folder, and when one of `Config.Signs` is there. Name the file with your key in `Signs`, and your folder for the backups if it lies elsewhere:

```go
config.Signs = []string{"/config/notes.key"}
```

Make the key of a first start after `Create`, as [The key of your app](key.md) has it. A key that is made before is a sign itself, and the app would say at its very first start that its data is gone. Where other apps can have their backups in the same folder, name yours alone: `/backups/notes-*.db`. A person can mount several folders there and choose one for the backups. Then name `/backups/*/notes-*.db` too: the store looks into each of them.

`sqlitestore.Left(ctx, config)` names the folders and the key file that it has found, for your log and for a setup that offers the backups. `backups.From(folder)` lists those in one of them.

End the start with that error, and log `storecmd.Explain`. It names the commands to take a backup back and to begin with nothing. An app whose setup shows the backups to whoever sets it up goes on with `CreateAnew`.

The store remembers that then, so the next start knows it too. `Set.Lost` says so, each file has the condition `store_lost`, and no backup is made or late. A restore ends it, also for a file that had no backup. When the person chooses to begin with nothing, call `Set.StartFresh`.

## The settings of a backup alone

A person can bring back the settings of a backup and keep the data of today. `Settings` reads them out of a backup as a file, and `Import` of [settings](settings.md) takes it into your app while it runs:

```go
text, err := backups.Settings(ctx, name, all, map[string]settings.GiveRows{"connections": nil}) // as for Export
```

`name` is the backup of the file that has your settings. `Settings` copies that file to the disk of your app, takes the copy through the steps it lacks, and removes it again. With some gigabytes that takes minutes, and no backup is made meanwhile. What cannot be brought back is refused with the same errors as a restore. A backup has no secrets, so `Import` says which ones a person has to give again.

To read something else out of a backup, use `Set.InBackup`.

## Another folder

`MoveTo` sends the backups to a folder a person has chosen, such as a network share. Call it when a person changes the folder, and never at a start. Do not keep the folder among your settings too: they are gone with the store, and your app would send its backups back to its own folder. `Folder.Dir` has it for your page. Your own folder keeps a small file, `elsewhere`, with the path. So your app finds its backups after it has lost the store.

`MoveTo` also puts a small file, `.backups-of-notes`, into the chosen folder. When it is missing, or is not the one `elsewhere` knows, the share is not mounted. A run fails with `ErrFolderGone` then and writes nothing elsewhere. `Folder.Dir` names the folder. A person whose share was replaced chooses the folder once more.

`From` reads another folder, for a person who has brought backups from elsewhere or whose share is gone. The command [`store`](commands.md) uses it. Never give it a path from a request.

Two machines or two apps can have their backups in the same folder. Each counts and removes only its own.

## How it stands

`State` has the time of the last good and the last failed backup of each file, and which one is being made. `Running` has no `File` while `Before` runs. `Reach` says who else can read the folder. On a share that is often everybody, so your app decides whether to tell its admin. `Config.Changed` is called when a run has changed that, so an open page needs no timer. What is wrong stands in `Conditions`, see [Conditions](conditions.md#those-of-the-backups).
