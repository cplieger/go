# Durability and backups

This page says what a key file write leaves at the path when the power fails or a write errs, and how to back up and restore the key file. It is for the person who runs an app that uses sealed and for the developer who handles its errors. [The key file](key-file.md) covers where the file goes and what each error means.

## Writes that survive a power loss

Every write goes through filesafe's atomic write, which writes a new file in the key directory, syncs it, renames it over the key file and syncs the directory. A write installs its new keys only when filesafe reports it durable.

Before each key file write, the module writes a write record beside the key file, the key file's name with `.pending` added, through the same atomic write at 0600. It holds the key ids installed and those of each file the write may leave at the path, never a key, as [the formats](format.md#the-write-record) give it. Once the key file write is durable, the record is removed. When the record cannot be written durably, the call answers `ErrNotDurable` or the write's error, and the key file is untouched. Leave a record in place, and never copy it into a backup.

An error before the rename, such as `ENOSPC` while writing the new file, leaves the key file and the `KeyFile` as they were, and the call answers that error. Retry once the cause is fixed.

When filesafe cannot report the key file write durable, or its rename fails, the call answers `ErrNotDurable`, with these consequences:

- Nothing is installed. The `KeyFile` keeps its keys, its lease and the record, and every file a crash can leave holds the key its `Sealer` seals under.
- Retry the call that attempted the write once the disk or the filesystem is fixed. It writes a new file over its own. After a `Retire` that answered `ErrNotDurable`, that is `Retire` again.
- A failed rename can leave either file at the path. POSIX rename(2) promises the old file only for an error other than `EIO`, and an NFS server can make a rename and lose its reply. The `KeyFile` takes either file as its own.
- The next `OpenKeyFile`, in this process or another, finds the record. When the key file holds keys the record names as written, it writes that file again, and serves its keys only once filesafe reports that write durable. Until then it answers `ErrNotDurable` and holds no key. Otherwise it removes the record and opens the file as it is.
- While the file a `Rotate` wrote is at the path, `Retire` with no previous key installed answers `ErrNotDurable` instead of nil, since the next open would serve that file's two keys. Retry the `Rotate` then.
- A retry whose re-read of the path cannot tell what is there, because its context ended, the read failed or the file was shorter than it was at its open, answers that error. The `KeyFile` keeps the lease and the record, so a later retry still writes over its file. A `Create` retry that finds its own file refused only for its mode or owner does the same, and succeeds once they are fixed.
- A retry while the key path names no directory, or another than the one the `KeyFile` opened, answers `ErrKeyFileChanged` and makes nothing at the path. While that directory, wherever it now is, may still hold the `KeyFile`'s file, the `KeyFile` keeps the lease and the record. A retry once the path names the directory again writes over its file. When the directory holds nothing at the file's name, or another key file, the record goes, and a `Create` retry then makes its key in the directory the path names.
- A `Create` retry answers `ErrKeyExists` only for a file shown to be another one. That is a key file holding other keys, a file that is not a key file, or another file than the one the `KeyFile` wrote.
- A `Create` that could not sync the key directory into its parent wrote no file, and a retry syncs again.
- On a filesystem that cannot sync a directory at all, every write answers `ErrNotDurable`, so no key file can be created there.

## Backup and restore

- Copy the key file to a protected backup after every `Create`, `Rotate` and `Retire`. Sync the copy and its directory to their disk, for example with `sync` from GNU coreutils given both, and check that the copy holds the ids `KeyIDs` reports. Start no later key change until then, so `Retire` never runs before a durable copy holds both ids. A copy holds the keys, so keep it where only the people who may read every sealed value can reach it. The lock file and the write record are not part of a backup.
- Keep each copy as long as any archive needs one of its keys. A value opens, and a `MAC` tag verifies, only with a key file that holds the key that made it. After `Retire`, an app's export archive that holds a value or a tag under the retired key opens only with a copy made before `Retire`. An archive made between `Rotate` and `Retire` can hold values under both keys, and only a copy made in that window holds both. An archive made after every value was sealed again opens with any copy that holds the current key.
- To read an old archive, open its matching copy as a separate key file at another path, or restore that copy together with the data snapshot it belongs to. Never restore an old copy over the live key file alone, since that rolls back the keys the live store is sealed under.
- Losing every copy that holds a key loses every value sealed under it, the secrets in an app's export archives included. A restore onto a new install needs the key file, or nothing it sealed opens.
- No call imports a key. Restoring is copying the file back.

A copy cut short after its `current` line is itself a valid key file, which opens holding one key and no longer opens what the previous key sealed. So restore a copy in these steps:

1. Stop the app.
2. Copy the backup into the key directory under a temporary name, at 0600 and owned by the app's user. A copy made in the same directory can be renamed into place, even when the backup is on another filesystem.
3. Check that the staged file's bytes equal the backup's, or that it holds both ids you expect.
4. Link the current key file, if one is there, to another name in the key directory, such as `ln sealing.key sealing.key.old`. Keep that name until step 5 is done, since the rename removes the key file's name, as rename(2) describes, and the link keeps the old file.
5. Sync the staged file to disk, rename it over the key file, and sync the key directory. `sync` from GNU coreutils syncs the one file or directory it is given.
6. Start the app. A restored key file without a lock file gets a new one at its first open.
