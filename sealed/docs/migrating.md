# Upgrading

This page lists, newest first, what each release of sealed changed in its answers and what an app does about it. It is for a developer moving an app to a newer release. Every release reads the key files earlier releases wrote and opens the values they sealed, as [Versioning](format.md#versioning) promises. So no upgrade migrates a key or a value.

## Upgrading from v1.0.0-dev.5 or earlier

No call or type changed, and no key file or value format changed. These answers did, so check the code that handles each:

- Each write first writes a write record beside the key file, the key file's name with `.pending` added, and removes it once the key file write is durable. Leave it in place, and keep it out of backups.
- `OpenKeyFile` of a key file whose write record names it writes that file again, and answers `ErrNotDurable` with no key until that write is durable. Before, it served the file as it found it.
- A write whose rename fails answers `ErrNotDurable`, not filesafe's bare error, and keeps the lease, so a retry or the next open settles which file is at the path.
- `Retire` with no previous key answers `ErrNotDurable`, not nil, while the file of a `Rotate` that answered `ErrNotDurable` is at the path. The next open would serve its two keys, so retry the `Rotate`.
- A `Create` retried after `ErrNotDurable` whose re-read fails, for a done context, an I/O error or a file cut short during the read, answers that error, not `ErrKeyExists`. So does one that finds its own file refused only for its mode or owner. It keeps the lease, so a later retry installs the key. Only another file at the path now answers `ErrKeyExists`.
- A key file or write record that is shorter at its read than at its open answers an error matching `io.ErrUnexpectedEOF`, not a ring of the bytes read or `ErrKeyFileFormat`.
- `Rotate` and `Retire` check the key directory again. They answer `ErrUnsafeKeyFile` while it is open to group or other, another user's or a symlink, also when another user took it and its lock file can no longer be looked up.
- A `Create`, `Rotate` or `Retire` retried after `ErrNotDurable` while the key path names no directory, or another than the one holding its file, answers `ErrKeyFileChanged`, makes no directory at the path, and keeps the lease and the record. Once the directory is moved back, the retry installs. Before, a `Create` made a new key in the directory the path named, and `Rotate` and `Retire` answered `ErrKeyFileChanged` over their own file until a restart.
- `OpenKeyFile` and `Create` check the key directory again after their lease wait. `Rotate` and `Retire` write only into the directory the `KeyFile` opened, and answer `ErrKeyFileChanged` once the path names another. The lease itself is still taken through the lock file's path, as [One process holds the file](key-file.md#one-process-holds-the-file) says.
- A key file another user owns, or one at a mode outside 0600, that the app's user cannot read answers `ErrUnsafeKeyFile`, which still matches `fs.ErrPermission`. After a change of the app's user id, give the files to the new user.
- A `Create`, `Rotate` or `Retire` that `Close` overtakes before its write answers an error matching `fs.ErrClosed`, where it could answer `ErrRotationPending`, `ErrKeyExists`, `ErrKeyFileChanged` or nil.
- `Sealer` on a nil `KeyFile` returns a `Sealer` that holds no key, instead of panicking.
- `Seal` reads the clock before the keys, so a value sealed under the previous key expires within its ttl of `Rotate`'s return.
- A copy of a `KeyFile` value shares its state, and `go vet` reports one. Share the `*KeyFile` that `OpenKeyFile` returns.

The documented procedure changed too:

- Stop sealing an expiring value again when `Open` answers `current == false`, since that gave the value a new life. Retire the previous key only once the longest ttl the app seals with has passed since `Rotate` returned. See [Rotating keys](key-file.md#rotating-keys).
- Copy the key file to a protected backup after every `Create`, `Rotate` and `Retire`, and keep each copy as long as an archive needs one of its keys. Sync each copy and its directory to their disk, and check it. Run key changes and backups one at a time, and call `Retire` only once a synced backup holds both key ids. See [Backup and restore](durability.md#backup-and-restore).
- Restore a backup while the app is stopped. Stage it in the key directory, check its bytes or ids, link the old key file to another name, sync the staged file, rename it into place and sync the directory. A copy cut short after its first key opens as a one-key file.
- After `ErrNotDurable`, retry the call that attempted the write. Retry `Rotate` only when `Retire` with no previous key answered it.
- Count the stored values under the previous key only after every write begun before `Rotate` returned has committed.
