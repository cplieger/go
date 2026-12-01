# The key file

This page covers where to put the key file, how one process holds it and how to rotate its keys. It also lists what each error means and where a key file works, for a developer wiring sealed into an app and for the person who runs that app.

## Where to put it

- Pass an absolute path from your app's own setting. The module reads no environment variable.
- Put the file in a directory only the app's user can enter, owned by that user, with no group or other access. `Create` makes a missing directory, one level, at 0700. It also syncs the directory's entry into its parent, so the app's user must be able to read the parent at the start that creates the file.
- Pass the directory itself, not a symlink to it. A key directory that is a symlink is refused with `ErrUnsafeKeyFile`, while a symlink higher up the path is followed.
- The file is written at 0600, owned by the app's effective user. An open accepts a mode with no permission bit outside 0600, such as 0600 or 0400. It refuses any other bit (group or other access, owner execute, setuid, setgid or sticky), another user's file, a symlink and anything that is not a regular file.
- The directory must be on a writable filesystem, since the lock file and every rotation are written there.

## Opening and creating

`OpenKeyFile` never creates the key file or a directory. For an existing key file it creates the lock file beside it when that is missing, as [One process holds the file](#one-process-holds-the-file) describes.

Where nothing is at the path, it returns a `KeyFile` holding no key, whose `Sealer` answers `ErrNoKey` from every call that needs a key. Any error from `OpenKeyFile` is a key outage, never a reason to make a new key. An app that keeps running through one hands its stores a nil `*Sealer`, which answers `ErrNoKey` too, and shows its key-file state. The nil `KeyFile` returned with the error gives that nil `*Sealer` from its `Sealer` method.

Call `Create` only at the app's first start, or when the app gives up what a lost key file sealed, since a new key opens nothing sealed before it. Create the file only when the app's store holds no sealed value. A lost key file then shows as an outage instead of a silent new key. `Create` answers `ErrKeyExists` and writes nothing when the `KeyFile` holds a key or anything is at the path. The one exception is a file this `KeyFile` wrote that answered `ErrNotDurable`, as [Writes that survive a power loss](#writes-that-survive-a-power-loss) describes.

## One process holds the file

Beside the key file, the module keeps an empty lock file, the key file's name with `.lock` added. `Create`, or an `OpenKeyFile` of an existing key file, creates it at 0600 when it is missing, and nothing removes it. Leave it in place at that mode. A lock file that is a symlink, not a regular file, another user's or open to group or other is refused with `ErrUnsafeKeyFile`.

A `KeyFile` that holds a key holds an exclusive lease on the lock file, from `OpenKeyFile` or `Create` until `Close`. A second `KeyFile` on the same path, in the same process or another, waits for the lease until its context ends, then answers `ErrKeyFileInUse`. So:

- Open each key file once per process, and share the `KeyFile`.
- Run `Rotate` and `Retire` in the process that serves the key file, from the app's own admin command. A second process that opens the file waits, then is refused.
- When an old and a new instance overlap during a restart, the new one waits for the lease within the context it passes to `OpenKeyFile`. The wait ends when the old process exits.
- Close the `KeyFile` last at shutdown, after the stores that use its `Sealer`. `Close` never waits on another holder: a `Create` still waiting for another holder's lease stops at once with an error matching `fs.ErrClosed`. It waits for a `Create`, `Rotate` or `Retire` whose filesystem step is running, such as the key directory's check or sync, the re-read or the write, until filesafe returns. Such a call that has not begun its write then answers an error matching `fs.ErrClosed` and writes nothing. After `Close`, the `Sealer` answers `ErrNoKey`.

## Rotating keys

1. Call `Rotate`, then copy the key file to a new backup. The new key seals from the moment `Rotate` returns, and the previous key still opens. While a previous key is held, `Rotate` answers `ErrRotationPending`.
2. Seal again every stored value that opens with `current == false`. A housekeeper that walks the store does this.
3. Never seal an expiring value again. `Open` does not return its expiry, so a new `Seal` would give a cookie or a cursor a new life, and a sign-in cookie a longer sign-in. Wait instead until every value `Seal` made before `Rotate` returned has expired, which takes the longest ttl the app seals with.
4. Take a new `Subkey` and rebuild what holds the old one, or restart. A `Subkey`, and a sealer `New` builds over it, keep the old key after `Rotate` and `Retire`. Any rotation that answers a leaked key needs this step.
5. Count the stored values still under the previous key only once every write begun before `Rotate` returned has committed. A `Seal` that read the keys just before `Rotate` can store its value after a count that found none.
6. Call `Retire` behind a person's step, once every stored value under the previous key is sealed again and step 3's wait is over. Then copy the key file to a new backup. Nothing retires a key on its own. A value still under the previous key stops opening, in the store and in every archive, unless a backup that holds that key is kept.

Keep the one `Sealer` the `KeyFile` gave you for the life of the process, since it reads the keys at each call. Keep values a store holds on that `Sealer`, never on a `Subkey`.

`Rotate` and `Retire` answer `ErrKeyFileChanged` when the file is missing, holds keys this `KeyFile` neither installed nor wrote, or its lock file was replaced. They check this first, so a changed file answers `ErrKeyFileChanged` even where `Rotate` would answer `ErrRotationPending` or `Retire` nil. A person or another tool changed it, so nothing is written. Once someone decides which file is right, restart the app. Or close the `KeyFile`, open the path again, and hand every holder of the old `Sealer` the new one.

Before the file, they check the key directory again. While it is open to group or other, another user's or a symlink, they answer `ErrUnsafeKeyFile` and write nothing. Once it is private again, the same call succeeds.

## Writes that survive a power loss

Every write goes through filesafe's atomic write, which syncs the new file and then its directory. A write installs its new keys only when filesafe reports it durable. Otherwise the call answers `ErrNotDurable`, with these consequences:

- The new file is at the path, and nothing is installed. The `KeyFile` keeps its keys and its lease, and every file a crash can leave holds the key its `Sealer` seals under.
- The next `OpenKeyFile` adopts whatever is at the path. So fix the disk or the filesystem and reboot the host before the app starts again. Or retry the call through the same `KeyFile` once the cause is fixed.
- A retry whose re-read of the path cannot tell what is there, because its context ended or the read failed, answers that error. The `KeyFile` keeps the lease and its record of the file it wrote, so a later retry still writes over that file. A `Create` retry answers `ErrKeyExists` only for a file shown to be another one. That is a key file holding other keys, a file that is not a key file, or one another user could read or replace.
- While the file a `Rotate` wrote is at the path, `Retire` with no previous key installed answers `ErrNotDurable` instead of nil. The next start would adopt that file and its two keys, so retry the `Rotate`.
- A `Create` that could not sync the key directory into its parent wrote no file, and a retry syncs again.
- On a filesystem that cannot sync a directory at all, every write answers `ErrNotDurable`, so no key file can be created there.

## What each error means

| Error | When | What to do |
| --- | --- | --- |
| `ErrNoKey` | No key file exists yet, or the `KeyFile` is closed | Call `Create` at a first start, or show the missing-key state |
| `ErrUnsafeKeyFile` | Another user could read or replace the key file, its directory or its lock file. Another user's key directory the app cannot enter, or key file it cannot read, also matches `fs.ErrPermission` | Fix the owner and mode, or remove the symlink. After a change of the app's user id, give the files to the new user |
| `ErrKeyFileFormat` | Not a key file this release reads, or over 512 bytes | Restore the key file from a backup, or run the release that wrote it |
| `ErrKeyFileInUse` | Another `KeyFile` held the lease until the context ended | Stop the other holder, or wait longer |
| `ErrKeyExists` | `Create` found a key in the `KeyFile`, or a file at the path other than the one its own `ErrNotDurable` write left | Open the existing file instead |
| `ErrRotationPending` | `Rotate` while a previous key is held | Seal again, then call `Retire` |
| `ErrKeyFileChanged` | Someone changed or removed the key file or its lock file | Decide which file is right, then restart |
| `ErrNotDurable` | filesafe could not report a write durable, or `Retire` found the file of such a `Rotate` | Fix the disk and reboot, or retry once fixed. For `Retire`, retry the `Rotate` |
| `fs.ErrClosed` | A write on a `KeyFile` whose `Close` has begun | Nothing at shutdown, since nothing was written |
| `fs.ErrPermission` | The app's user cannot read a directory on the path, such as the parent `Create` syncs | Make it readable by the app's user |
| `filesafe.ErrModeNotStored` | The filesystem did not keep the 0600 of a new key file or lock file | Move the key file to a filesystem that keeps modes |
| `filesafe.ErrEmptyPath`, `filesafe.ErrUnsafePath` | The path is empty, relative or holds a NUL byte | Pass an absolute path |

An error from a done context wraps the context's error. A key-file error names the path, and no error shows a key or a line of the file.

## Filesystems and hosts

- The lease is an exclusive `flock(2)` on the lock file, opened for writing, which works on local filesystems, NFS and SMB.
- One host only. In three setups the lease excludes only processes on the same host, as flock(2) and nfs(5) describe:
  - SMB before Linux 5.5.
  - An NFS mount with `local_lock=flock` or `local_lock=all`.
  - An NFS mount with `nolock`.
- An NFS server exported with `async` may lose a key file it reported written, as exports(5) warns.
- On a read-only filesystem, `OpenKeyFile` of an existing key file fails with the filesystem's error, because the lock file is opened for writing. In a directory the app's user cannot write, it needs the lock file to be there already.
- On NFS, a write that answers an error may still have replaced the file. The server can make the rename and lose its reply, as rename(2) warns. The next `Rotate` or `Retire` then answers `ErrKeyFileChanged`, and a `Create` retry `ErrKeyExists`. The file holds the key the `KeyFile` sealed under, if it held one, so restart the app to adopt it.
- On an NFS `hard` mount whose server is down, a running sync, re-read or write holds `Close` until the server answers.

## Systems

A key file works on Linux and macOS, which CI tests. It also runs, untested, on DragonFly BSD, FreeBSD, NetBSD, OpenBSD and illumos, which have file owners, modes and `flock(2)`. Windows, AIX and Solaris refuse a key file with an error matching both `ErrUnsafeKeyFile` and `filesafe.ErrModeUnsupported`, and CI tests that refusal on Windows. The module cannot check owners and modes or take the lease there. `New`, `NewEphemeral` and every `Sealer` call work on all of them. js, wasip1 and Plan 9 are unsupported, since filesafe does not build there.

## Backup and restore

- Copy the key file to a protected backup after every `Create`, `Rotate` and `Retire`. A copy holds the keys, so keep it where only the people who may read every sealed value can reach it. The lock file is not part of a backup.
- Keep each copy as long as any archive needs one of its keys. A value opens, and a `MAC` tag verifies, only with a key file that holds the key that made it. After `Retire`, an app's export archive that holds a value or a tag under the retired key opens only with a copy made before `Retire`. An archive made between `Rotate` and `Retire` can hold values under both keys, and only a copy made in that window holds both. An archive made after every value was sealed again opens with any copy that holds the current key.
- Restore a copy only while the app is stopped. A restored key file without a lock file gets a new one at its first open. It is as durable as the copy that made it.
- Losing every copy that holds a key loses every value sealed under it, the secrets in an app's export archives included. A restore onto a new install needs the key file, or nothing it sealed opens.
- No call imports a key. Restoring is copying the file back.
