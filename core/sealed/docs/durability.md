# Durability and backups

This page says what a key file write leaves at the path when the power fails or a write errs. It also says how to back up and restore the key file. It is for the person who runs an app that uses sealed and for the developer who handles its errors. [The key file](key-file.md) covers where the file goes and what each error means.

## Writes that survive a power loss

Every write goes through filesafe's atomic write. It writes a new file in the key directory, syncs it, renames it over the key file and syncs the directory. A write installs its new keys only when filesafe reports it durable and the key path still names the directory the `KeyFile` opened.

Every `OpenKeyFile` that finds a key file writes it again before it hands out a key. It keeps the same bytes and asks filesafe for the same permission bits, as [Opening and creating](key-file.md#opening-and-creating) describes. No later sync can prove an earlier write. That is because fsync(2) reports a writeback error only to the descriptors open when it happened. So the open's own write decides, except on a full disk, as described below.

No write replaces a file it has not read. Directly before the rename it looks whether the path still holds that file, since the one that a person has put there meanwhile can be the only copy of a key. Some 40 microseconds are left between the look and the rename. `Create` has none where the filesystem has hard links. An open then reads the new file, but for a full disk, where it answers `ErrKeyFileChanged`. A `Create` or a key change writes nothing and answers `ErrKeyFileChanged`, from `Create` with `ErrKeyExists`.

When that write fails or cannot be reported durable, the open answers `ErrNotDurable` and holds no key and no lease. It leaves the same bytes at the path, on a new inode where the rename landed. Retry the open once the disk is fixed.

One failure does not stop the open: the disk is full or the user's quota is spent, so the new file could not be made or written. The open then confirms the file it found instead. It sets the key directory's times, syncs the key file and the directory, sets the times again and reads the file again. A disk that has given up fails one of these steps, also when it failed at an earlier write that a sync alone no longer reports. The open then answers `ErrNotDurable` with both causes. When every step succeeds, the open serves the keys, leaves the file it found at the path and logs `sealed.file.no_room`, as [What it logs](key-file.md#what-it-logs) says. No key can be made, rotated or retired until the disk has room.

So the app's user must be able to write in the key directory at every start. The lock file's creation already needs that at the first one. On a read-only filesystem or in a read-only key directory, every `OpenKeyFile` of an existing key file fails, with no key. `OpenKeyFileReadOnly` writes nothing, so it still opens the file.

A `Create`, or a key change of `rotate-key` or `RetireKey`, can have no unproven write and err before the rename. An example is `ENOSPC` while writing the new file. The call then leaves the key file and the `KeyFile` as they were, and answers that error. Retry once the cause is fixed.

When filesafe cannot report the key file write durable, or its rename fails, the call answers `ErrNotDurable`, with the consequences below. [What each error means](key-file.md#what-each-error-means) tells it apart from the other failures around a write.

- Nothing is installed. The `KeyFile` keeps its keys and its lease, and remembers the file it wrote, in memory only. Every file a crash can leave holds the key its `Sealer` seals under.
- Once the disk or the filesystem is fixed, retry a `Create` or `RetireKey` on the same `KeyFile`. For `rotate-key`, run it again. Its new open writes the file it finds again, as the item on a closed `KeyFile` below says.
- The retry reads the path. Its own file there is written again and installed. The file from before the call means the rename did not land, and the retry runs afresh. Any other file answers `ErrKeyFileChanged`, from `Create` with `ErrKeyExists` too, and nothing is written.
- Another call over that file writes nothing and answers `ErrNotDurable`. A retire answers it after an unproven rotation, since the next open would serve that file's two keys. A rotation answers it after an unproven retire. The other call answers the same on every retry, so finish the call that wrote instead. Run `rotate-key` again after its exit 5, or the app's `admin retire-key` again.
- A failed rename can leave either file at the path. POSIX rename(2) promises the old file only for an error other than `EIO`. An NFS server can make a rename and lose its reply. The retry tells the two apart by their keys and their inode.
- A retry whose read cannot tell what is at the path answers that read's error and keeps the lease and the file it wrote. That covers an ended context, a failed read and a file that changed between filesafe's check and its open. A file shorter than it was at its open counts too. It also covers a refusal of only the owner of the file the `KeyFile` wrote. A later retry still finishes the call.
- When the `KeyFile` is closed or its process dies, the next opener knows only the key file it finds. It writes that file again before it serves a key, or on a full disk has the disk confirm it. That covers a holder killed between its rename and its directory sync, and an unproven write by an earlier release.
- A write interrupted by a crash or a kill before its rename can leave a temporary file in the key directory. Its name is `.atomicfile-`, digits and `.tmp`, and it holds some or all of the bytes it was writing. No open reads it and no retire removes it, so it can keep a retired key. Treat it as key material, and remove it with the app stopped.
- A `KeyFile` writes only into the directory it opened, wherever that directory has moved since. A retry while the key path names no directory, or another directory of the app's user, whoever else can reach it, answers `ErrKeyFileChanged` and makes nothing at the path. That includes a file put in place of a directory above the key directory. A symlink, a file or another user's directory at the key directory's path answers `ErrUnsafeKeyFile` instead. In both cases the retry keeps the lease and the file it wrote, and finishes the call once the directory is back at the path.
- A `Create` that could not sync the key directory into its parent wrote no file, and a retry syncs again.
- On a filesystem that cannot sync a directory at all, every write and every open of an existing key file answers `ErrNotDurable`.
- A directory sync that succeeds can still miss a writeback error that another process already collected from that directory.

## Backup and restore

- `rotate-key` and `RetireKey` take their own copies in the rotation directory, as [The rotation directory](rotation.md#the-rotation-directory) says. Each copy is checked against the key file and the ids `KeyIDs` reports. Copy the key file to a protected backup after `Create` with the commands below, which make the same checks. Also use them for the off-host copy of each copy in the rotation directory.
- A copy holds the keys, so keep it where only the people who may read every sealed value can reach it. The lock file is not part of a backup.
- The rotation directory, the key file's path with `.rotation` added (`<KEY_PATH>.rotation/`), holds usable copies of the keys. Keep it out of every root the app serves, as the key file itself is. A backup of a data directory that holds the key file and this directory carries the keys with the values they seal. So encrypt that backup as you would an export that holds those values in clear. Make the off-host copy of each key with the commands below, kept in the protected place above.
- Keep each copy as long as any archive needs one of its keys. A value opens, and a `MAC` tag verifies, only with a key file that holds the key that made it. After the retire, an app's export archive holding a value or a tag under the retired key opens only with a copy made before it. Examples are `before-<old id>` and `after-<new id>`.
- An archive made between the rotation and the retire can hold values under both keys, and only a copy made in that window holds both. An archive made after every value was sealed again opens with any copy that holds the current key.
- To read an old archive, open its matching copy as a separate key file at another path. Or restore that copy together with the data snapshot it belongs to. Never restore an old copy over the live key file alone, since that rolls back the keys the live store is sealed under.
- Losing every copy that holds a key loses every value sealed under it, the secrets in an app's export archives included. A restore onto a new install needs the key file, or nothing it sealed opens.
- No call imports a key. Restoring is copying the file back, with the app stopped. The app must be stopped because it goes by the keys it has read, and sees another file at its next start alone.

To back up, run these commands as the app's user, with these values:

- `key` set to the key file's path.
- `copy` set to a new backup file's path.
- `ids` set to the ids `KeyIDs` reports, the current one first, then any previous one, separated by a space.

The commands need GNU coreutils, whose `sync` syncs the one file or directory it is given. Its `dd` takes `conv=excl` and `conv=fsync`, and its `stat` takes `-c`.

```sh
set -eu
umask 077
dir=$(dirname "$copy")
stage="$dir/.sealed-backup"
[ -d "$dir" ] || mkdir -m 0700 "$dir"
sync "$(dirname "$dir")"
dd if=/dev/null of="$stage" conv=excl status=none
chmod 0600 "$stage"
[ "$(stat -c %a "$stage")" = 600 ]
dd if="$key" of="$stage" conv=fsync status=none
cmp "$key" "$stage"
[ "$(cut -s -d ' ' -f 2 "$stage" | paste -s -d ' ' -)" = "$ids" ]
ln "$stage" "$copy"
rm "$stage"
sync "$dir"
```

The steps, in order:

1. The copy's directory is made where it is missing, one level only, at 0700. So its parent must already exist, with its own entry on disk. The parent is synced, which puts the directory's entry on disk.
2. An empty stage file is created in that directory, failing if one is there, then set to 0600. Its mode is checked before any key byte goes in. A default ACL on the directory can give a new file group access whatever the `umask`.
3. The key file is copied into the stage, which is synced by the descriptor that wrote it, since fsync(2) reports an error only there.
4. The stage is compared with the key file, and the ids it holds with `ids`.
5. The stage is linked to the copy's name, which fails rather than replace a file there, then removed. The directory is synced, which puts the copy's entry on disk.

`set -e` stops the commands at the first failure. A failure before the `ln` leaves nothing at the copy's name, so a copy cut short or unchecked never has it. Remove the stage that run left, which can hold key bytes, and run the commands again.

A failed `rm` or last `sync` leaves the checked copy at its name, though its entry may not be on disk yet. Remove the stage if it is still there. Then run `sync "$dir"`, with `dir` as the commands set it, until it succeeds. Until then the backup is not made, and no key change may start.

A copy cut short after its `current` line is itself a valid key file. It opens holding one key and no longer opens what the previous key sealed. So the backup checks the ids before the copy gets its name.

Restore a copy while the app and every other process that opens the key file are stopped. Run the commands as the app's user, with `key` set to the key file's path and `copy` to the backup's. On a new install, make the key directory with `mkdir -m 0700` and sync its parent first, as the backup does.

```sh
set -eu
umask 077
dir=$(dirname "$key")
stage="$dir/.sealed-restore"
dd if=/dev/null of="$stage" conv=excl status=none
chmod 0600 "$stage"
[ "$(stat -c %a "$stage")" = 600 ]
dd if="$copy" of="$stage" conv=fsync status=none
cmp "$copy" "$stage"
if [ -e "$key" ] && [ ! -e "$key.old" ]; then ln "$key" "$key.old"; fi
sync "$dir"
mv "$stage" "$key"
sync "$dir"
```

The steps, in order:

1. An empty stage file is created in the key directory, failing if one is there, then set to 0600 and checked, as in the backup. Its name does not grow with the key file's, so it fits beside a key file name of any length sealed takes.
2. The backup is copied into the stage, which is synced by the descriptor that wrote it. So it can be renamed into place even from another filesystem. `cmp` checks the staged bytes against the backup's.
3. The current key file, if one is there, is linked to the key file's name with `.old` added. No link is made when a `.old` file is already there. The link is synced into the directory. The rename removes the key file's name, as rename(2) describes, and the link keeps the old file.
4. The staged file is renamed over the key file, and the directory is synced again.

Keep the app stopped when any command fails, and fix the cause first. Keep the `.old` file a failed run left: it holds the key file from before the restore, and the commands never link over it. The steps below use `dir` and `stage` as the commands set them.

- A failure before the `mv` leaves the key file as it was. Remove the stage that run left, which holds key bytes, and run the commands again.
- When the `mv` or the last `sync` fails, the path can hold either file, and its entry may not be on disk yet. Do not run the commands again before checking which file is there with `cmp "$copy" "$key"`. Where it is the backup, remove any stage left and run `sync "$dir"` until it succeeds. Where it is the old key file, the rename did not land: remove the stage and run the commands again.
- To roll back instead, remove any stage left, then run `ln "$key.old" "$stage"`, `mv "$stage" "$key"` and `sync "$dir"`.

A restored key file without a lock file gets a new one at its first open. Remove the `.old` file once the app has opened the restored key file. Then a `.old` file at the start of a restore always holds the key file from before a run that failed.
