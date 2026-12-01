# Upgrading

This page lists, newest first, what each release of sealed changed in its answers and what an app does about it. It is for a developer moving an app to a newer release. Every release reads the key files earlier releases wrote and opens the values they sealed, as [Versioning](format.md#versioning) promises. So no upgrade migrates a key or a value.

## Upgrading from v1.0.0-dev.5 or earlier

No call or type changed. These answers did, so check the code that handles each:

- `Retire` with no previous key answers `ErrNotDurable`, not nil, while the file of a `Rotate` that answered `ErrNotDurable` is at the path. The next start would adopt its two keys, so retry the `Rotate`.
- A `Create` retried after `ErrNotDurable` whose re-read fails, for a done context or an I/O error, answers that error, not `ErrKeyExists`. It keeps the lease, so a later retry installs the key. Only a file shown not to be the one that write left now answers `ErrKeyExists`.
- `Rotate` and `Retire` check the key directory again, and answer `ErrUnsafeKeyFile` while it is open to group or other, another user's or a symlink.
- A key file another user owns that the app's user cannot read answers `ErrUnsafeKeyFile`, which still matches `fs.ErrPermission`. After a change of the app's user id, give the files to the new user.
- A `Create`, `Rotate` or `Retire` that `Close` overtakes before its write answers an error matching `fs.ErrClosed`, where it could answer `ErrRotationPending`, `ErrKeyExists`, `ErrKeyFileChanged` or nil.
- `Sealer` on a nil `KeyFile` returns a nil `*Sealer`, which answers `ErrNoKey`, instead of panicking.

The documented procedure changed too:

- Stop sealing an expiring value again when `Open` answers `current == false`, since that gave the value a new life. Retire the previous key only once every value `Seal` made before `Rotate` has expired. See [Rotating keys](key-file.md#rotating-keys).
- Copy the key file to a protected backup after every `Create`, `Rotate` and `Retire`, and keep each copy as long as an archive needs one of its keys. See [Backup and restore](key-file.md#backup-and-restore).
- Count the stored values under the previous key only after every write begun before `Rotate` returned has committed.
