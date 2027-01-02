# Files and errors

This page says what sqlitestore keeps in its folder, and what your app does when a file does not open. It is for the developer of an app.

## The folder

```text
sqlite-live/
  lock
  notes.db        your data
  notes.db-wal    the log: saves that are not in notes.db yet
  notes.db-shm    shared memory, made again at every start
  before-7/       the files that an update, a restore or a way back has replaced
  changing        only while files are being changed
  scratch/        only used while a backup is made
```

SQLite puts its temporary files here too, for a large sort or a large change. So your image needs no `/tmp` and can be read-only, and the disk that has to have the room is the one of your data. The setting holds for every SQLite database that your program opens, and the first store that it opens names the folder.

The folder can be a link, for data on another disk. When somebody else than your app or root can change that link, sqlitestore warns with `sqlitestore.folder.link_not_safe`: your app could open another store then.

In a container, a new store needs a data folder that somebody has mounted. When that was forgotten, `Open` and `Create` return `ErrNotMounted`, also when your image brings an empty `/data` along or declares a volume that has no name then. Without this check your app would work until its next update, and then all data would be gone. End the start with it, and log `storecmd.Explain`. A store that is there already opens wherever it lies. Whoever only wants to try your app mounts a tmpfs: `docker run --tmpfs /data`.

Give the folder nothing else to hold. Whoever backs up the machine leaves it out and saves your app's own backups.

While your app runs, the file says so in its header, with the number the file has on the disk, and the log is never empty. After an orderly close the header says that the file is whole. That is how sqlitestore tells a lost log and a copied file from a good one.

It cannot tell when a file and its log, both copied while the app ran, are written over the old ones in place. Restore a backup of your app instead.

A backup that a person copies over a file counts as it is. A log of the old file that lies beside it is thrown away. `Restore` does more than such a copy, see [Backups](backups.md). For the same reason a change that another SQLite program has made while your app was stopped counts only when that program has closed the file in order.

## Errors of opening

`Open` returns an error of the folder, of the lock or of an update. A single file that does not open leaves the others usable, and `Set.DB` returns why.

| Error | What happened | What your app does |
| --- | --- | --- |
| `ErrConfig` | your program names a file, a part or a secret in a way that cannot work | is a mistake of the developer |
| `ErrLocked` | another program has the folder open | stops, and says so |
| `ErrNotMounted` | there is no store, and the data folder is a part of the container | stops, and says so with `storecmd.Explain` |
| `ErrNetworkFolder` | the folder is on NFS or SMB | stops, and asks for a local disk |
| `ErrLost`, from `Create` | there is no store, and a backup or a key beside its place says that there was one | stops, and says so with `storecmd.Explain`, or goes on with `CreateAnew` when its setup shows the backups first |
| `ErrMissing` | the file is not there | calls `Create` at a first start, and otherwise says that the data is gone or the disk is not mounted |
| `ErrLogAlone`, with `ErrMissing` | the file is not there, and its log is | asks for the file, which belongs back beside the log. Nothing removes the log unless a person restores with `WithoutToday` |
| `ErrLogMissing` | the app was cut off and its log is gone, or a copy of a running app's file was put here | offers the newest backup, or calls `Confirm` with `withoutLog` when a person says that they opened the file with another SQLite program, which carries the log into the file |
| `ErrCopied` | the file was copied while an app had it open, or moved after a crash | calls `Confirm` when a person says that the file was moved or copied with its log, else asks for a backup |
| `ErrDamaged` | SQLite cannot read the file | offers the newest backup |
| `ErrNewer` | a newer version of your app wrote it, or added a file | says which version, and names `Back` |
| `ErrEdited` | a step it has gone through was changed afterwards | is a mistake of the developer |
| `ErrRule` | stored data breaks a rule of a new step | stops, and shows the text, which names the rows or the column |
| `ErrNoRoom` | an update needs more room | stops, and shows how much is missing |

No text of an error holds a path or a stored value. When a function of your app ends in a panic during an update, the log has what it said.

## Errors of a save

| Error | Was it saved? | What your app does |
| --- | --- | --- |
| an error of your function | no | what it meant |
| the context's error | no | nothing |
| `ErrFull`, `ErrBusy`, `ErrDisk` | no | answers "try again later". When it goes on, the condition `store_saves_failing` says so |
| `ErrGone` | no | goes on with what it can do without a save, and says that the data folder is not in its place |
| `Conflict(err)` is true | no | answers what was not unique, or what a row still points at |
| `ErrClosed` | no | nothing, it is closing |
| `ErrUnknown` | nobody knows | ends itself, or closes the set and opens it again |

### When the folder goes away while your app runs

Somebody deletes the folder, moves it, or the disk below it is gone. SQLite does not see that and would save on into a file that nobody finds again. So each save looks at its end whether the file and its log are still the ones that were opened. If not, it is `ErrGone`, nothing is kept, and the file has the condition `store_gone`.

Reads go on over the connections that are open. Nothing new is made in the old place, and nothing is read from another file that lies there. `Backup` and `Check` are `ErrGone` too. When the same file is back, saves go on by themselves. To take up another file, such as a backup, close the store and open it again.

On a file system in user space (FUSE), such as mergerfs, the number of a file can change while it is open. There only a missing file counts, and not another one in its place.

A share that somebody mounts over the folder on the host is not seen in a container, which goes on in the folder below.

### When nobody knows

After `ErrUnknown` every save and read of the file is refused, and `DB.Stopped` is closed. The reason is a disk that failed at the last step of a save. What the system then shows can differ from what the disk has. Opening again writes the log anew first, so what your app reads afterwards is on the disk.

## The room and the text of deleted rows

SQLite uses the room of deleted rows again for new ones. A file that will stay smaller gives it back to the disk with `DB.Rewrite`, and the nightly run of the package `backup` does that for you when it is worth it, see [Nightly backups](nightly-backups.md).

The text of deleted rows is written over in the file. These places can hold it longer:

- the log, until later saves have filled it again
- the index of a search table
- the files that a change has replaced, until the first start after 30 days
- the file itself, for a few remains

When something has to be gone for certain, call `DB.Rewrite`, while your app runs. It writes the file anew and empties its log. Afterwards nothing that was deleted before is left in either, nor in the index of a search table. Saves wait for it, 2 or 3 seconds for 100 MB, so call it at night. It needs room for the file twice more. The files that a change has replaced keep the old text for their 30 days, because a person can still go back to them.

No program can reach what other copies hold: your backups, snapshots of the disk, and the spare cells of an SSD.
