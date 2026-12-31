# Upgrading

This page lists, newest first, each change of sealed that asks you to make an edit, and the edit. A section is named by its change, not by a release. To read the steps between the version you pin and the one you move to, run `git diff core/<old tag>..core/<new tag> -- core/sealed/docs/migrating.md` in a clone of cplieger/go; a change not listed asks nothing of you. Every release reads the key files earlier releases wrote and opens the values they sealed, as [Versioning](format.md#versioning) promises, so no upgrade migrates a key or a value.

## What to do stands in `detail`

The log lines `sealed.file.reachable` and `sealed.file.no_room` have the advice in the field `detail`, where it was `fix`. If a test or a log query of yours reads `fix`, read `detail`.

## The warning about a key directory is sealed's own

`Create` and `rotate-key` tell of a directory they make or find with `sealed.file.reachable`, as an open does, and only when everybody can reach it. It was filesafe's line, also for a group.

1. If a log query or an alert looks for `filesafe: private directory is not shown owner-only` on the app's lines, look for `sealed.file.reachable` with `file` set to `key_dir` or `rotation_dir`.

## sealed builds for Linux only

sealed supports Linux only: its code and tests for other systems are gone, and CI builds and tests it on Linux only. Build and deploy it for Linux; a program that must build for another system keeps its current pin. A Linux build needs no change.

## Key files and directories report who else can reach them

sealed now builds on filesafe v1.3.0-dev.16 and reports reach instead of refusing it. A key file, key directory, rotation directory, rotation record or copy that someone besides the app's user can read or enter no longer fails `OpenKeyFile`, `OpenKeyFileReadOnly`, `Create`, `rotate-key` or `RetireKey`. sealed logs each one an open or a rotation finds as a `sealed.file.reachable` warning, once per call. filesafe warns, as each happens, about a file `Create`, `rotate-key` or `RetireKey` writes that others can reach ([What it logs](key-file.md#what-it-logs)).

1. Pass the app's logger to `OpenKeyFile` and `OpenKeyFileReadOnly` with `WithLogger`, as in `sealed.OpenKeyFile(ctx, path, sealed.WithLongestTTL(ttl), sealed.WithLogger(logger))`. The `KeyFile` keeps it for `Create`, `rotate-key` and `RetireKey`. Without it, or with a nil logger, the lines go to `slog.Default()`, read again for each line.
2. Watch for the warning `sealed.file.reachable`, with its `file` attribute (`key_file`, `key_dir`, `rotation_dir`, `rotation_record` or `rotation_copy`) and its `reach` attribute. The warnings of the filesafe calls sealed makes go to the same logger. On macOS and the BSDs filesafe reads no access-control list, so every reach there is unproven and logs, as [What it logs](key-file.md#what-it-logs) lists.
3. Remove any handling of the refusals that are gone. `ErrUnsafeKeyFile` no longer matches `filesafe.ErrModeTooOpen`, and the texts `mode <mode>, want 0600 or narrower` and `wider access than a private file or directory allows` no longer appear. A key file the app's user owns but cannot open answers the open's own `fs.ErrPermission`, without `ErrUnsafeKeyFile`.
4. `OpenKeyFile` writes a key file it finds at a wider mode, such as 0640, again, asking for the same permission bits ([Opening and creating](key-file.md#opening-and-creating)). Its read logs the file's reach, and the new file gets a second line only when its reach differs.
5. `OpenKeyFileReadOnly` now takes `...KeyFileOption`. A program that stores it in a variable of the type `func(context.Context, string) (*sealed.Opener, error)` no longer compiles: change the variable's type, or call it from a function literal of that type.

## Key directories refuse access-control grants

sealed now checks its directories through filesafe v1.3.0-dev.8, which reads a directory's access-control list on Linux as well as its mode. It judges a lock file as filesafe's lease does: a symlink, a file that is not regular and another user's file are refused, never the mode.

1. Before taking this version on Linux, read the access-control lists of the key directory and of the rotation directory (`<key>.rotation`), with `getfacl` for POSIX.1e or `nfs4xdr_getfacl` on OpenZFS, and remove any entry that grants another user, a group or everyone more than read-attributes, read-named-attributes, read-ACL and synchronize. The opens, `Create`, `rotate-key` and `RetireKey` now refuse such a directory with `ErrUnsafeKeyFile`, matching `filesafe.ErrModeTooOpen`, and so they do on a filesystem whose list filesafe cannot read or decode.
2. Update any test or alert that matches the too-open reason. `mode grants group or other access` now reads `wider access than a private file or directory allows`, as in `sealed: key file not private: key directory: wider access than a private file or directory allows`.

## `Error.Path` removed, derived causes reduced

`Error.Path` is removed. `File` names which file failed, and the lock file (`<key>.lock`) and the rotation directory (`<key>.rotation`) sit at fixed paths beside the key file. An operating system error at a path the app did not pass is reduced to its sentinels and errnos: the lock file's, the rotation directory's and its files', a write's temporary file and rename, and the key directory's parent. `errors.As` no longer reaches its `*fs.PathError`, `*os.LinkError` or filesafe error type, and `filesafe.FailedName` finds no name in it. An error at the key file's or the key directory's own path keeps its `*fs.PathError`. `errors.Is` matches every class, sentinel and errno as before. Make these edits:

1. Where the app reads `Path()` from a `*sealed.Error`, log its own key-path setting's name and the error's `File` instead, such as `KEY_PATH` and `lock file`.
2. Where the app reaches an `*fs.PathError`, an `*os.LinkError` or a filesafe error type through a sealed error that can come from one of those reduced causes, match the errno or sentinel with `errors.Is` instead, such as `errors.Is(err, syscall.EROFS)`. `File` does not tell the causes apart: a failed write's temporary file or rename reads `key file`, and a lock file refused for permission can read `key directory`.

## Key-file error messages hold no path, and `Path()` names the failing file

Key-file errors no longer hold a path in their text. Each is a `*sealed.Error` whose message is the class, the file and the operating system's reason, with the path behind `Path()`. `errors.Is` and `errors.As` match as before, so error-matching code needs no change.

1. Where the app logs or shows a key-file error, log its own setting's name beside it, such as `KEY_PATH`, or read `Path()` when an operator needs the path.
2. Update any test or alert that matches an error's text. The new texts, where `<reason>` is the operating system's, such as `permission denied`, or a fixed phrase such as `mode grants group or other access`:
   - `sealed: key file not private: mode 0644, want 0600 or narrower`, `sealed: key file not private: owned by uid <n>, not the effective uid <n>` and `sealed: key file not private: its owner could not be read`.
   - `sealed: key file not private: <reason>`, and `sealed: key file not private: key directory: <reason>`, `lock file: <reason>` or `rotation directory: <reason>` for the other files. A refused copy reads `sealed: key file not private: rotation directory: copy <name>: <detail or reason>`.
   - `sealed: not a key file this release reads: line <n>: <what is wrong>`, and `sealed: not a key file this release reads: file too large`.
   - `sealed: key file in use: lock file: lease held by another holder`.
   - `sealed: key file changed: missing`, `sealed: key file changed: not a file this KeyFile installed or wrote`, `sealed: key file changed: lock file: not the lock file this KeyFile locked`, `sealed: key file changed: key directory: missing: <reason>`, `sealed: key file changed: key directory: gone: <reason>` and `sealed: key file changed: key directory: not the key directory this KeyFile opened`.
   - `sealed: key file write not durable`, alone or followed by `: <reason>`, `: holds a write of another call this KeyFile did not install`, `: holds a write this KeyFile did not install`, `: key directory: parent directory not synced` or `: rotation directory: <record or copy>`.
   - `sealed: key file exists`, followed by `: <a key-file error>` when the file at the path is refused, such as a symlink. A `Create` retried over another file answers `sealed: key file changed: sealed: key file exists`, with the same suffix.
   - `sealed: key file copy does not match: rotation directory: copy <name>: <what is wrong>`, such as `missing` or `differs from the key file`, and `sealed: key file copy does not match: sealed: not a key file this release reads: rotation directory: copy <name>: line <n>: <what is wrong>` for a copy that is not a key file.
   - `sealed: key file: <reason>`, `sealed: lock file: <reason>`, `sealed: key directory: <reason>`, `sealed: rotation directory: <reason>`, `sealed: rotation directory: record: <reason>` and `sealed: rotation directory: copy <name>: <reason>` for a failure with no sentinel, such as `sealed: key file: read-only file system`. A file cut short or changed during its read answers `sealed: key file: cut short during the read` or `sealed: key file: changed during the read`.
   - `sealed: key file: file already closed` for a call that `Close` overtook, and `sealed: key file: empty path`, `sealed: key file: not absolute: unsafe path` or `sealed: key file: contains a NUL byte: unsafe path` for a path `OpenKeyFile` refuses.
   - On Windows, AIX and Solaris, `sealed: key file not private: <why this system is refused>: file modes are not supported on this platform`.
3. For a key directory, lock file, rotation directory, record or copy failure, `Path()` returns its path, not the key file's.

## Derive replaces Subkey

`Sealer.Subkey` is replaced by `Sealer.Derive`, which returns a `Sealer` that follows its parent's key instead of a copy of one derived key.

1. Replace `sealed.New(key)` over `s.Subkey(label)` with `s.Derive(label)`. Call it once, at construction, even while `s` holds no key. The derived `Sealer` answers `ErrNoKey` until the key file has a key, and takes the new key after `rotate-key`. It answers `ErrNoKey` once the key file closes. The derivation is unchanged, so every value sealed under `New(s.Subkey(label))` opens under `s.Derive(label)`.
2. In a re-seal hook or pending count whose holder keeps values on a derived `Sealer`, replace the two subkeys with `in.Before.Derive(label)` and `in.Sealer.Derive(label)`.
3. Delete any code that re-derives a subkey at each call or caches one by its bytes to follow a key created later or a close.

## The module moves to sealed/v2, with expiry bounds and two key verbs

sealed moves to a v2 module in which an app changes its keys only through two verbs. They are the `rotate-key` command, run with the app stopped, and the running app's retire. No key file or value format changed, so v2 reads every key file v1 wrote and opens every value it sealed. Make these edits, in order:

1. Move each library you hand the key file's `Sealer` to onto its sealed v2 release first, such as httpwire for `WithSealer`. A v2 `*Sealer` is another type than a v1 `*Sealer`, so a library still on v1 does not take it.
2. Change every import of `github.com/cplieger/go/sealed` to `github.com/cplieger/go/sealed/v2`, and the require in `go.mod` with it.
3. Pass `sealed.WithLongestTTL(d)` to every `OpenKeyFile`, the running app's and the host command's. Take `d` from the app's configuration, covering every expiring value sealed on the key file's `Sealer`. That is the app's own values, those of every library it hands that `Sealer` to, and those the v1 build sealed before the upgrade. The key file's `Sealer` now refuses a `Seal` over `d` with `ErrLongTTL`, and every `Seal` when no bound is passed. So an app that seals no expiring value passes none.

   Put a value a client holds for long, such as a trusted-device cookie, on a `Sealer` built with `New` from a `Subkey` instead. `SealAtRest` is unchanged.
4. Replace each call to `KeyFile.Rotate`, which is no longer exported, with a host command that runs `RunRotateKey` with the app stopped. Pass it the open `KeyFile`, the command's arguments, its stdout and stderr, and a `ResealHook` for each store that holds sealed values. Each hook goes under a holder name of a-z, 0-9 and `._/-`. Return its exit code. [Rotating and retiring keys](rotation.md) gives its cases, output and exit codes, and what a hook must do.
5. Replace each call to `KeyFile.Retire`, which is no longer exported, with the running app's admin verb calling `RetireKey`. Pass it the same `KeyFile` and each store's `PendingCount` under the holder name its hook has. It waits for the larger of the bound `rotate-key` recorded and the key file's own. Answer a `*RetireRefusalError` by its `Code()` and its facts. Answer a `key_copy_mismatch` also by its `Copy`, `before`, `after` or `retired`, since each copy has its own fix in [rotation.md](rotation.md#retiring-the-previous-key).
6. Delete every match on `ErrRotationPending`, which is removed. `rotate-key` makes a new key only while the key file holds one, and otherwise resumes or checks again the rotation already made.
7. A v1 build may have rotated a key file in process, which then still holds two keys and has no rotation record. Before the first `rotate-key` on such a key file, place the backup taken before that rotation at `before-<old key id>` in the rotation directory. That backup holds the old key alone. The rotation directory is the key file's path with `.rotation` added. The command adopts the rotation from that backup, and refuses with `ErrRotationUnknown` without it.
8. Move a test that rotated and retired in process onto the same two calls over the test's key file. Call `RunRotateKey` with `RotateInput{KeyFile: kf, Hooks: ...}`, the hook of the store the test holds, and nil arguments, and check that it answers 0. Then, inside a `testing/synctest` bubble, sleep one second, and call `RetireKey` with that store's count. The sleep is there because the recorded rotation time is rounded up to the second. A key file opened with no `WithLongestTTL` adds no wait.

   In manade that is `internal/enrol/ca_test.go` lines 92 and 100, where the CA key is sealed again and still opens after the retire. It is also `internal/settings/secrets_test.go` lines 70 and 81. There a key under the previous key opens not current until it is sealed again, and opens no more after the retire.

This release adds the rotation directory beside the key file, with no edit needed. Both verbs keep the record of a rotation there, with its time and bound. They also keep checked copies of the key file there, from before the rotation, after it and after the retire. Keep an off-host copy of each copy beside the data backups it opens.

## Key files are proven durable at open, which changes retries and rollbacks

No call or type changed, and no key file or value format changed. Upgrade by stopping the old binary and then starting the new one. A rollback to v1.0.0-dev.5 or earlier needs no step after a clean stop, once every write that answered `ErrNotDurable` was retried until it succeeded.

A rollback can follow an unclean stop of this release, such as a crash or a kill, or come with a write still unproven. It then needs one step first. Open and close the key file once with this release, with no other process opening it. For example, start the app on this release and stop it cleanly.

Start the older release only once that open succeeds. That open writes the key file again and proves it durable, which the older release does not do before it serves a key.

These answers changed, so check the code that handles each:

- `OpenKeyFile` of an existing key file writes it again, with the same bytes and mode, a file at 0000 at 0400. It hands out its keys only once that write is durable. Before, it served the file as it found it. Each start now replaces the key file's inode and modification time.
- When that write fails or filesafe cannot report it durable, `OpenKeyFile` answers `ErrNotDurable`, with no key and no lease. It wraps the write's error where it returned one, as [What each error means](key-file.md#what-each-error-means) lists. So a key directory the app's user cannot write refuses every open of an existing key file. Once its lock file is there, the refusal is `ErrNotDurable` matching `fs.ErrPermission`.
- A `Create`, `Rotate` or `Retire` retried after its own `ErrNotDurable` installs the file it wrote, after writing it again. Before, a retry wrote a new key over it. The file from before the call means the rename did not land, and the retry runs afresh.
- A write whose rename fails answers `ErrNotDurable`, not filesafe's bare error, and keeps the lease. A retry whose second write of its file fails before the rename answers `ErrNotDurable` wrapping that error.
- Another call over a write that answered `ErrNotDurable` writes nothing and answers `ErrNotDurable`. This holds for `Retire` with no previous key after a `Rotate`, where it answered nil. It holds for `Rotate` after a `Retire` too, where it answered `ErrRotationPending`. The other call answers it on every retry, so retry the call that wrote.
- A `Create` retried over another file answers `ErrKeyFileChanged` as well as `ErrKeyExists`. A retry whose read cannot tell what is there answers that error, not `ErrKeyExists`, and keeps the lease. That covers a done context, an I/O error and a file cut short or changed during the read. It also covers its own file refused only for its mode or owner.
- `Rotate` and `Retire` answer `ErrKeyFileChanged` over a copy of the installed file on another inode, where they took it for the installed one.
- A read that filesafe answers with `ErrRaced` is an error, never a missing key file. A key directory removed during `OpenKeyFile`, after its first look found the key file, answers `ErrKeyFileChanged` matching `fs.ErrNotExist`, not a `KeyFile` holding no key. A file put in place of a directory above it answers the same, matching `syscall.ENOTDIR`. A key directory the check cannot read answers that check's error.
- A key file that is shorter at its read than at its open answers an error matching `io.ErrUnexpectedEOF`. It answers neither a ring of the bytes read nor `ErrKeyFileFormat`.
- `Rotate` and `Retire` check the key directory again. They answer `ErrUnsafeKeyFile` while it is open to group or other, another user's or a symlink. They also answer it when another user took it and its lock file can no longer be looked up. `OpenKeyFile` and `Create` answer the same for a lease refused there.
- A `Create`, `Rotate` or `Retire` can be retried while the key path names no directory, or another private directory than the one holding its file. It then answers `ErrKeyFileChanged`, makes no directory at the path, and keeps the lease. Where nothing is there, the error also matches the lookup's `fs.ErrNotExist`, or `syscall.ENOTDIR` for a file in place of a directory above it. A symlink, a file or a directory open to group or other at the key directory's path answers `ErrUnsafeKeyFile`, and keeps the lease too.

  Once the directory is moved back, the retry installs. Before, a `Create` made a new key in the directory the path named, and a file in the directory's place answered an unclassified error.
- Every call, `OpenKeyFile` included, writes only into the directory the `KeyFile` opened. It answers `ErrKeyFileChanged`, installing nothing, when the path names another private directory or none before or during its write. It answers `ErrUnsafeKeyFile` when the path names a symlink, a file or a directory open to group or other. For `OpenKeyFile` that holds once its first look found the key file.

  At that first look, a missing key directory gives a `KeyFile` holding no key. A file on the way to the key file answers the OS error, matching `syscall.ENOTDIR`. `OpenKeyFile` and `Create` answer the same when the key directory leaves its path while they open it or wait for the lease. Before, they answered the bare OS or filesafe error there. The lease itself is still taken through the lock file's path, as [One process holds the file](key-file.md#one-process-holds-the-file) says.
- A key file another user owns, or one at a mode outside 0600, that the app's user cannot read answers `ErrUnsafeKeyFile`, which still matches `fs.ErrPermission`. After a change of the app's user id, give the files to the new user.
- A `Create`, `Rotate` or `Retire` that `Close` overtakes before its write answers an error matching `fs.ErrClosed`, where it could answer `ErrRotationPending`, `ErrKeyExists`, `ErrKeyFileChanged` or nil.
- `Sealer` on a nil `KeyFile` returns a `Sealer` that holds no key, instead of panicking.
- `Seal` reads the clock before the keys, so a value sealed under the previous key expires within its ttl of `Rotate`'s return.
- A copy of a `KeyFile` value shares its state, and `go vet` reports one. Share the `*KeyFile` that `OpenKeyFile` returns.

The documented procedure changed too:

- Stop sealing an expiring value again when `Open` answers `current == false`, since that gave the value a new life. Retire the previous key only once the longest ttl the app seals with has passed since `Rotate` returned. See [Rotating keys](key-file.md#rotating-keys).
- Copy the key file to a protected backup after every `Create`, `Rotate` and `Retire`, with the commands in [Backup and restore](durability.md#backup-and-restore). They stage the copy at a checked 0600, sync it, and compare it with the key file and the ids `KeyIDs` reports. Only then do they give it its name and sync its directory, checking every exit status. Keep each copy as long as an archive needs one of its keys. Run key changes and backups one at a time, and call `Retire` only once a synced backup holds both key ids.
- Restore a backup while the app is stopped, with the documented commands. They stage it in the key directory under a name of fixed length, at a checked 0600, and check its bytes. They link the old key file to another name, a link a retry keeps, and sync the directory. Then they rename the staged file into place and sync the directory again.

  When the rename or the last sync fails, check which file is installed, then finish the sync or roll back from the link. A copy cut short after its first key opens as a one-key file.
- After an error from `OpenKeyFile`, `ErrNotDurable` included, open again once the cause is fixed. After `ErrNotDurable` from a `Create`, `Rotate` or `Retire` that wrote, retry that same call on the same `KeyFile`. A call that answers it over another call's write, such as `Retire` after a `Rotate` that answered it, answers the same on every retry. Retry the call that wrote instead.
- Keep the key directory, the directories above it and the lock file in place while any process holds the key file or waits for it.
- Count the stored values under the previous key only after every write begun before `Rotate` returned has committed.
