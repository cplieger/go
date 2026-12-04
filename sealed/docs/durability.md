# Durability and backups

This page says what a key file write leaves at the path when the power fails or a write errs, and how to back up and restore the key file. It is for the person who runs an app that uses sealed and for the developer who handles its errors. [The key file](key-file.md) covers where the file goes and what each error means.

## Writes that survive a power loss

Every write goes through filesafe's atomic write, which writes a new file in the key directory, syncs it, renames it over the key file and syncs the directory. A write installs its new keys only when filesafe reports it durable and the key path still names the directory the `KeyFile` opened.

Every `OpenKeyFile` that finds a key file writes it again, with the same bytes and mode, before it hands out a key. No later sync can prove an earlier write, because fsync(2) reports a writeback error only to the descriptors open when it happened, so the open's own write decides. When that write cannot be reported durable or fails, the open answers `ErrNotDurable` wrapping the cause, holds no key and no lease, and leaves the file as it was. Retry the open once the disk is fixed.

So the app's user must be able to write in the key directory at every start, which the lock file's open already needs. On a read-only filesystem or in a read-only key directory, every open of an existing key file fails, with no key.

A call with no unproven write that errs before the rename, such as `ENOSPC` while writing the new file, leaves the key file and the `KeyFile` as they were, and answers that error. Retry once the cause is fixed.

When filesafe cannot report the key file write durable, or its rename fails, the call answers `ErrNotDurable`, with these consequences:

- Nothing is installed. The `KeyFile` keeps its keys and its lease, and remembers the file it wrote, in memory only. Every file a crash can leave holds the key its `Sealer` seals under.
- Retry the same call on the same `KeyFile` once the disk or the filesystem is fixed. The retry reads the path. Its own file there is written again and installed. The file from before the call means the rename did not land, and the retry runs afresh. Any other file answers `ErrKeyFileChanged`, from `Create` with `ErrKeyExists` too, and nothing is written.
- Another call over that file writes nothing and answers `ErrNotDurable`. `Retire` with no previous key answers it after an unproven `Rotate`, since the next open would serve that file's two keys, and `Rotate` answers it after an unproven `Retire`.
- A failed rename can leave either file at the path. POSIX rename(2) promises the old file only for an error other than `EIO`, and an NFS server can make a rename and lose its reply. The retry tells the two apart by their keys and their inode.
- A retry whose read cannot tell what is at the path answers that read's error and keeps the lease and the file it wrote. That covers an ended context, a failed read, a file that changed between filesafe's check and its open, and a file shorter than it was at its open. It also covers a refusal of only the mode or owner of the file the `KeyFile` wrote. A later retry still finishes the call.
- When the `KeyFile` is closed or its process dies, only the key file and its lock file stay on disk. The next opener writes whatever file survived again before it serves a key, which covers a holder killed between its rename and its directory sync, and an unproven write by an earlier release.
- A `KeyFile` writes only into the directory it opened, wherever that directory has moved since. A retry while the key path names no directory, or another private directory, answers `ErrKeyFileChanged`, keeps the lease and the file it wrote, and makes nothing at the path. That includes a file put in place of a directory above the key directory. A symlink, a file or a directory open to group or other at the key directory's path answers `ErrUnsafeKeyFile` instead, and keeps the lease and the file too. Once the directory is back at the path, the retry finishes the call.
- A `Create` that could not sync the key directory into its parent wrote no file, and a retry syncs again.
- On a filesystem that cannot sync a directory at all, every write and every open of an existing key file answers `ErrNotDurable`.
- A directory sync that succeeds can still miss a writeback error that another process already collected from that directory.

## Backup and restore

- Copy the key file to a protected backup after every `Create`, `Rotate` and `Retire`, with the commands below. Then check that the copy holds the ids `KeyIDs` reports. Start no later key change until then, so `Retire` never runs before a durable copy holds both ids. A copy holds the keys, so keep it where only the people who may read every sealed value can reach it. The lock file is not part of a backup.
- Keep each copy as long as any archive needs one of its keys. A value opens, and a `MAC` tag verifies, only with a key file that holds the key that made it. After `Retire`, an app's export archive that holds a value or a tag under the retired key opens only with a copy made before `Retire`. An archive made between `Rotate` and `Retire` can hold values under both keys, and only a copy made in that window holds both. An archive made after every value was sealed again opens with any copy that holds the current key.
- To read an old archive, open its matching copy as a separate key file at another path, or restore that copy together with the data snapshot it belongs to. Never restore an old copy over the live key file alone, since that rolls back the keys the live store is sealed under.
- Losing every copy that holds a key loses every value sealed under it, the secrets in an app's export archives included. A restore onto a new install needs the key file, or nothing it sealed opens.
- No call imports a key. Restoring is copying the file back.

To back up, run these commands as the app's user, with `key` set to the key file's path and `copy` to a new backup file's path. They need GNU coreutils, whose `sync` syncs the one file or directory it is given and whose `dd` takes `conv=fsync`. The copy is synced by the descriptor that wrote it, since fsync(2) reports an error only there. Its directory, made if missing, is synced into its parent, and the copy's entry is synced into its directory.

```sh
set -eu
umask 077
dir=$(dirname "$copy")
mkdir -p -m 0700 "$dir"
sync "$(dirname "$dir")"
dd if="$key" of="$copy" conv=fsync,excl status=none
sync "$dir"
```

`set -e` stops the commands at the first failure. Then the backup is not made, and no key change may start until a later run succeeds.

A copy cut short after its `current` line is itself a valid key file, which opens holding one key and no longer opens what the previous key sealed. So restore a copy with the app stopped, as the app's user, with `key` set to the key file's path and `copy` to the backup's. On a new install, make the key directory with `mkdir -m 0700` and sync its parent first, as the backup does.

```sh
set -eu
umask 077
dir=$(dirname "$key")
stage="$key.restore"
dd if="$copy" of="$stage" conv=fsync,excl status=none
cmp "$copy" "$stage"
[ ! -e "$key" ] || ln "$key" "$key.old"
sync "$dir"
mv "$stage" "$key"
sync "$dir"
```

The steps, in order:

1. The backup is staged in the key directory at 0600, so it can be renamed into place even from another filesystem, and synced by the descriptor that wrote it.
2. `cmp` checks that the staged bytes equal the backup's.
3. The current key file, if one is there, is linked to the key file's name with `.old` added, and that link is synced into the directory. The rename removes the key file's name, as rename(2) describes, and the link keeps the old file.
4. The staged file is renamed over the key file, and the directory is synced again.

Keep the app stopped when any command fails, and fix the cause before running the restore again. Remove a staged or `.old` file a failed run left first, since `dd` and `ln` refuse to overwrite one. A restored key file without a lock file gets a new one at its first open. Keep the `.old` file until the app has opened the restored key file.
