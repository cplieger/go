# Upgrading

This page lists, newest first, what each release of sealed changed in its answers and what an app does about it. It is for a developer moving an app to a newer release. Every release reads the key files earlier releases wrote and opens the values they sealed, as [Versioning](format.md#versioning) promises. So no upgrade migrates a key or a value.

## Upgrading from v1.0.0-dev.5 or earlier

No call or type changed, and no key file or value format changed. Upgrade by stopping the old binary and then starting the new one. A rollback to v1.0.0-dev.5 needs no step, since only the key file and its lock file are on disk. These answers changed, so check the code that handles each:

- `OpenKeyFile` of an existing key file writes it again, with the same bytes and mode, and hands out its keys only once that write is durable. It answers `ErrNotDurable` wrapping the cause, with no key and no lease, when that write fails, and so on a read-only filesystem or in a key directory the app's user cannot write. Before, it served the file as it found it. Each start now replaces the key file's inode and modification time.
- A `Create`, `Rotate` or `Retire` retried after its own `ErrNotDurable` installs the file it wrote, after writing it again. Before, a retry wrote a new key over it. The file from before the call means the rename did not land, and the retry runs afresh.
- A write whose rename fails answers `ErrNotDurable`, not filesafe's bare error, and keeps the lease. A retry whose second write of its file fails before the rename answers `ErrNotDurable` wrapping that error.
- Another call over a write that answered `ErrNotDurable` writes nothing and answers `ErrNotDurable`: `Retire` with no previous key after a `Rotate`, where it answered nil, and `Rotate` after a `Retire`, where it answered `ErrRotationPending`. Retry the call that answered it first.
- A `Create` retried over another file answers `ErrKeyFileChanged` as well as `ErrKeyExists`. A retry whose read cannot tell what is there answers that error, not `ErrKeyExists`, and keeps the lease. That covers a done context, an I/O error, a file cut short or changed during the read, and its own file refused only for its mode or owner.
- `Rotate` and `Retire` answer `ErrKeyFileChanged` over a copy of the installed file on another inode, where they took it for the installed one.
- A read that filesafe answers with `ErrRaced` is an error, never a missing key file. A key directory removed during `OpenKeyFile`, after its first look found the key file, answers `ErrKeyFileChanged` matching `fs.ErrNotExist`, not a `KeyFile` holding no key.
- A key file that is shorter at its read than at its open answers an error matching `io.ErrUnexpectedEOF`, not a ring of the bytes read or `ErrKeyFileFormat`.
- `Rotate` and `Retire` check the key directory again. They answer `ErrUnsafeKeyFile` while it is open to group or other, another user's or a symlink, also when another user took it and its lock file can no longer be looked up. `OpenKeyFile` and `Create` answer the same for a lease refused there.
- A `Create`, `Rotate` or `Retire` retried while the key path names no directory, or another than the one holding its file, answers `ErrKeyFileChanged`, makes no directory at the path, and keeps the lease. Once the directory is moved back, the retry installs. Before, a `Create` made a new key in the directory the path named.
- Every call, `OpenKeyFile` included, writes only into the directory the `KeyFile` opened, and answers `ErrKeyFileChanged`, installing nothing, when the path names another before or during its write. The lease itself is still taken through the lock file's path, as [One process holds the file](key-file.md#one-process-holds-the-file) says.
- A key file another user owns, or one at a mode outside 0600, that the app's user cannot read answers `ErrUnsafeKeyFile`, which still matches `fs.ErrPermission`. After a change of the app's user id, give the files to the new user.
- A `Create`, `Rotate` or `Retire` that `Close` overtakes before its write answers an error matching `fs.ErrClosed`, where it could answer `ErrRotationPending`, `ErrKeyExists`, `ErrKeyFileChanged` or nil.
- `Sealer` on a nil `KeyFile` returns a `Sealer` that holds no key, instead of panicking.
- `Seal` reads the clock before the keys, so a value sealed under the previous key expires within its ttl of `Rotate`'s return.
- A copy of a `KeyFile` value shares its state, and `go vet` reports one. Share the `*KeyFile` that `OpenKeyFile` returns.

The documented procedure changed too:

- Stop sealing an expiring value again when `Open` answers `current == false`, since that gave the value a new life. Retire the previous key only once the longest ttl the app seals with has passed since `Rotate` returned. See [Rotating keys](key-file.md#rotating-keys).
- Copy the key file to a protected backup after every `Create`, `Rotate` and `Retire`, with the commands in [Backup and restore](durability.md#backup-and-restore), which sync the copy and its directory and check every exit status. Keep each copy as long as an archive needs one of its keys. Run key changes and backups one at a time, and call `Retire` only once a synced backup holds both key ids.
- Restore a backup while the app is stopped, with the documented commands. They stage it in the key directory and check its bytes. They link the old key file to another name and sync the directory, then rename the staged file into place and sync the directory again. A copy cut short after its first key opens as a one-key file.
- After `ErrNotDurable` from `OpenKeyFile`, open again. After it from a `Create`, `Rotate` or `Retire`, retry that same call on the same `KeyFile`.
- Keep the key directory, the directories above it and the lock file in place while any process holds the key file or waits for it.
- Count the stored values under the previous key only after every write begun before `Rotate` returned has committed.
