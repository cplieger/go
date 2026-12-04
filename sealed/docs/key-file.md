# The key file

This page covers where to put the key file, how one process holds it and how to rotate its keys. It also lists what each error means and where a key file works, for a developer wiring sealed into an app and for the person who runs that app. What a write leaves when the power fails, and how to back up and restore the file, are in [Durability and backups](durability.md).

## Where to put it

- Pass an absolute path from your app's own setting. The module reads no environment variable.
- Put the file in a directory only the app's user can enter, owned by that user, with no group or other access. `Create` makes a missing directory, one level, at 0700. It also syncs the directory's entry into its parent, so the app's user must be able to read the parent at the start that creates the file.
- Pass the directory itself, not a symlink to it. A key directory that is a symlink is refused with `ErrUnsafeKeyFile`, while a symlink higher up the path is followed when the `KeyFile` opens the directory.
- The file is written at 0600, owned by the app's effective user. An open accepts a mode with no permission bit outside 0600, such as 0600 or 0400. It refuses any other bit (group or other access, owner execute, setuid, setgid or sticky), another user's file, a symlink and anything that is not a regular file.
- The app's user must be able to write in the directory at every start, on a writable filesystem, since the lock file, every open of an existing key file and every rotation write there. A read-only key directory refuses every open of an existing key file, with no key.
- Keep the directory for the key file alone. A `Create` checks that nothing is at the path just before it writes, and only another writer running as the app's user could put a file there in between.

## Opening and creating

`OpenKeyFile` never creates the key file or a directory. For an existing key file it creates the lock file beside it when that is missing, as [One process holds the file](#one-process-holds-the-file) describes. It writes an existing key file again, with the same bytes and the same mode, except that a file at 0000, which only a privileged user can read, is written at 0400. It hands out its keys only once that write is durable, as [Writes that survive a power loss](durability.md#writes-that-survive-a-power-loss) describes. So change the key file only while every process that opens it is stopped: a file written to the key path by anything but sealed while the app runs can be overwritten by the next open, with the file that open read.

Where nothing is at the path, it returns a `KeyFile` holding no key, whose `Sealer` answers `ErrNoKey` from every otherwise valid call that needs a key. Any error from `OpenKeyFile` is a key outage, never a reason to make a new key. An app that keeps running through one hands its stores a nil `*Sealer`, which also answers `ErrNoKey` from every otherwise valid call that needs a key, and shows its key-file state. The nil `KeyFile` returned with the error gives a `Sealer` that holds no key from its `Sealer` method.

Call `Create` only at the app's first start, or when the app gives up what a lost key file sealed, since a new key opens nothing sealed before it. Create the file only when the app's store holds no sealed value. A lost key file then shows as an outage instead of a silent new key. `Create` answers `ErrKeyExists` and writes nothing when the `KeyFile` holds a key or anything is at the path. The one exception is a file this `KeyFile` wrote that answered `ErrNotDurable`, as [Writes that survive a power loss](durability.md#writes-that-survive-a-power-loss) describes.

## One process holds the file

Beside the key file, the module keeps an empty lock file, the key file's name with `.lock` added. `Create`, or an `OpenKeyFile` of an existing key file, creates it at 0600 when it is missing, and nothing removes it. Leave it in place at that mode. A lock file that is a symlink, not a regular file, another user's or open to group or other is refused with `ErrUnsafeKeyFile`.

A `KeyFile` that holds a key holds an exclusive lease on the lock file, from `OpenKeyFile` or `Create` until `Close`. While the key directory and its lock file stay in place, a second `KeyFile` on the same path, in the same process or another, waits for the lease until its context ends, then answers `ErrKeyFileInUse`. So:

- Open each key file once per process, and share the `*KeyFile` it returns. A copy of the `KeyFile` value is unsupported, and `go vet` reports one.
- Run `Rotate` and `Retire` in the process that serves the key file, from the app's own admin command. A second process that opens the file waits, then is refused.
- When an old and a new instance overlap during a restart, the new one waits for the lease within the context it passes to `OpenKeyFile`. The wait ends when the old process exits. It then checks the key directory again, since the directory can change during the wait.
- The lease is taken through the lock file's path. So when the key directory or its lock file is swapped while a process holds the key file or waits for it, an opener can take the lease on another directory's lock file, while its reads and writes go only to the directory it opened. Two `KeyFile`s can then hold the same key file. A `Retire` by one can remove the key the other seals under, and the opener's write of the file it read can undo a rotation the other completed, or overwrite a key file restored in the meantime.
- So keep the key directory, every directory above it and the lock file in place while any process holds the key file or waits for it.
- Close the `KeyFile` last at shutdown, after the stores that use its `Sealer`. `Close` never waits on another holder, and a `Create` still waiting for another holder's lease stops at once with an error matching `fs.ErrClosed`. `Close` waits for a `Create`, `Rotate` or `Retire` whose filesystem step is running, such as the key directory's check or sync, the read or the write, until filesafe returns. Such a call that has not begun its write then answers an error matching `fs.ErrClosed` and writes nothing. After `Close`, the `Sealer` holds no key, as after an open where nothing is at the path.

## Rotating keys

1. Call `Rotate`. Then, before any other key change, copy the key file to a new protected backup with the commands in [Backup and restore](durability.md#backup-and-restore), which sync the copy and its directory to their disk and check that it holds both ids `KeyIDs` reports. The new key seals from the moment `Rotate` returns, and the previous key still opens. While a previous key is held, `Rotate` answers `ErrRotationPending`.
2. Seal again every stored value that opens with `current == false`. A housekeeper that walks the store does this.
3. Never seal an expiring value again. `Open` does not return its expiry, so a new `Seal` would give a cookie or a cursor a new life, and a sign-in cookie a longer sign-in. Wait instead until the longest ttl the app seals with has passed since `Rotate` returned. `Seal` reads the clock before the keys, so every value it made under the previous key has expired by then.
4. Take a new `Subkey` and rebuild what holds the old one, or restart. A `Subkey`, and a sealer `New` builds over it, keep the old key after `Rotate` and `Retire`. Any rotation that answers a leaked key needs this step.
5. Count the stored values still under the previous key only once every write begun before `Rotate` returned has committed. A `Seal` that read the keys just before `Rotate` can store its value after a count that found none.
6. Call `Retire` behind a person's step, once every stored value under the previous key is sealed again, step 3's wait is over, and step 1's synced backup holds both key ids. Then back up the key file again the same way. Nothing retires a key on its own. A value still under the previous key stops opening, in the store and in every archive, unless a backup that holds that key is kept.

Run key changes and backups one at a time. Start no `Rotate` or `Retire` until the backup of the change before it is taken, synced and checked. A copy not yet synced can be lost to a crash after the next change. An archive exported between `Rotate` and `Retire` can hold values under both keys, and only the two-key file holds both.

Keep the one `Sealer` the `KeyFile` gave you for the life of the process, since it reads the keys at each call. Keep values a store holds on that `Sealer`, never on a `Subkey`.

`Rotate` and `Retire` answer `ErrKeyFileChanged` when the file is missing, is not a file this `KeyFile` installed or wrote, such as a copy of it, or its lock file was replaced. They tell a copy from the file by its inode number. A file system such as ext4 can give a freed number to the next file it makes, so a copy made after the file it copies was replaced or removed can get that file's number, and is then taken for it. They also answer it when the path names no directory, or another private directory than the one the `KeyFile` opened, because a symlink higher up now points elsewhere, a file took the place of a directory above it, or the key directory was moved or made again. They check this first, so a changed file answers `ErrKeyFileChanged` even where `Rotate` would answer `ErrRotationPending` or `Retire` nil.

A `Create` retried over its own file after `ErrNotDurable` answers it in the same case, and makes no directory at the path, so the moved directory can be put back. Every call, `OpenKeyFile` included, also answers it when the directory moves during its write. It then installs nothing, though the file it wrote can already be in the moved directory. A call that answers it before its write writes nothing. A person or another tool made the change, so once someone decides which file is right, restart the app. Or close the `KeyFile`, open the path again, and hand every holder of the old `Sealer` the new one.

They check the key directory too, and answer for it before the file and before which directory it is. While the key directory's path names a directory open to group or other, another user's directory, a symlink or a file, they answer `ErrUnsafeKeyFile` and write nothing, keeping the lease and any file they wrote. That includes a directory another user took, which the app's user can no longer enter. Once it is private again, the call gives its own answer, which can be `ErrRotationPending`.

## What each error means

| Error | When | What to do |
| --- | --- | --- |
| `ErrNoKey` | An otherwise valid call needs a key, and no key file exists yet or the `KeyFile` is closed | Call `Create` at a first start, or show the missing-key state |
| `ErrUnsafeKeyFile` | Another user could read or replace the key file, its directory or its lock file. One the app's user cannot open also matches `fs.ErrPermission` | Fix the owner and mode, or remove the symlink. After a change of the app's user id, give the files to the new user |
| `ErrKeyFileFormat` | Not a key file this release reads, or over 512 bytes | Restore the key file from a backup, or run the release that wrote it |
| `ErrKeyFileInUse` | Another `KeyFile` held the lease until the context ended | Stop the other holder, or wait longer |
| `ErrKeyExists` | `Create` found a key in the `KeyFile`, or another file at the path than its own `ErrNotDurable` write, which on a retry also matches `ErrKeyFileChanged` | Open the existing file instead |
| `ErrRotationPending` | `Rotate` while a previous key is held | Seal the stored values again, let the expiring ones expire, then call `Retire` |
| `ErrKeyFileChanged` | Someone changed, moved or removed the key file, its lock file, its directory or a directory above it | Decide which file is right, then restart |
| `ErrNotDurable` | filesafe could not report a write durable, a rename failed, or the write again of a file already at the path failed, as in the write `OpenKeyFile` makes of the file it found | Fix the disk. After `OpenKeyFile`, open again. Otherwise retry the call that wrote, on the same `KeyFile` |
| `io.ErrUnexpectedEOF` | The key file was shorter at the read than at its open | Open again, or retry. If it stays short, restore the key file |
| `fs.ErrClosed` | A write on a `KeyFile` whose `Close` has begun | Nothing at shutdown, since nothing was written |
| `fs.ErrPermission` | The app's user cannot read a directory on the path, such as the parent `Create` syncs | Make it readable by the app's user |
| `filesafe.ErrModeNotStored` | The filesystem did not keep the 0600 of a new key file or lock file | Move the key file to a filesystem that keeps modes |
| `filesafe.ErrEmptyPath`, `filesafe.ErrUnsafePath` | The path is empty, relative or holds a NUL byte | Pass an absolute path |

Three failures around a write answer differently:

- The lease failed: the lock file could not be created or opened, as on a read-only filesystem. The call answers the lease's error, never `ErrNotDurable`, and wrote no key file.
- The write returned an error, before its rename, such as `ENOSPC` or `EACCES` while making the new file, or at the rename. The call answers `ErrNotDurable` wrapping that error. A `Create`, `Rotate` or `Retire` with no unproven write answers an error before the rename bare, since the key file is as it was.
- filesafe could not report the write durable, because the directory sync after the rename failed. The call answers `ErrNotDurable` alone. The sync's own error, such as `EIO`, is not in it: filesafe logs it at Warn through `slog.Default()`.

An error from a done context wraps the context's error. A key-file error names the path, and no error shows a key or a line of the file.

## Filesystems and hosts

- The lease is an exclusive `flock(2)` on the lock file, opened for writing, which works on local filesystems, NFS and SMB.
- One host only. In three setups the lease excludes only processes on the same host, as flock(2) and nfs(5) describe:
  - SMB before Linux 5.5.
  - An NFS mount with `local_lock=flock` or `local_lock=all`.
  - An NFS mount with `nolock`.
- An NFS server exported with `async` may lose a key file it reported written, as exports(5) warns.
- On a read-only filesystem, `OpenKeyFile` of an existing key file fails with the filesystem's error, `EROFS`, because the lock file is opened for writing. In a directory the app's user cannot write, it fails with an error matching `fs.ErrPermission`: the lock file's creation error where no lock file is there yet, else `ErrNotDurable`, because it writes the key file again.
- On NFS, a rename whose reply the server lost may have taken effect, as rename(2) warns. The call answers `ErrNotDurable`, and the `KeyFile` and the next open treat the file at the path as described in [Writes that survive a power loss](durability.md#writes-that-survive-a-power-loss).
- On an NFS `hard` mount whose server is down, a running sync, read or write holds `Close` until the server answers.

## Systems

A key file works on Linux and macOS, which CI tests. It also runs, untested, on DragonFly BSD, FreeBSD, NetBSD, OpenBSD and illumos, which have file owners, modes and `flock(2)`. Windows, AIX and Solaris refuse a key file with an error matching both `ErrUnsafeKeyFile` and `filesafe.ErrModeUnsupported`, and CI tests that refusal on Windows. The module cannot check owners and modes or take the lease there. `New`, `NewEphemeral` and every `Sealer` call work on all of them. js, wasip1 and Plan 9 are unsupported, since filesafe does not build there.
