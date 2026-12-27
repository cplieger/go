# Durability and errors

This page describes the steps every filesafe write takes, what its `Result` reports and every error it can return, for a developer deciding how to handle each outcome.

## The write sequence

Every write, from `WriteFile` to `PendingFile.Commit`, follows the same steps:

1. Create a temp file in the target's own directory, on the same mount, so the rename is atomic. Under `WithMode` it is created 0600, refused if another uid owns it, and made owner-only where the filesystem allows; under `WithDataMode` it is created at that mode.
2. Write the data.
3. Under `WithMode` or `WithDataMode`, set the final mode on the open file and read back who can reach it.
4. Sync the temp file.
5. Close it.
6. Rename it over the target.
7. Sync the parent directory.

After a crash the target holds the complete old content or the complete new content, never a partial write. The directory sync in step 7 makes the rename itself survive a power loss right after the call returns.

### On Windows

Windows has no directory sync, and `WithMode` is refused before step 1, so the steps differ after the write:

1. Create a temp file in the target's own directory.
2. Write the data.
3. Sync the temp file, and keep it open.
4. Rename it over the target with one `FileRenameInformationEx` call that uses POSIX semantics. A refusal caused by another process's handle is retried 7 times over about 0.6 seconds.
5. Flush the published file through the handle still open on it, then close it.

NTFS journals the rename but writes its journal lazily, so a power loss right after the rename could still roll it back to the old content. The flush in step 5 closes that window. A flush of a file also persists the directory structure ([MS-FSA 2.1.5.7](https://learn.microsoft.com/openspecs/windows_protocols/ms-fsa/0de7dc40-9627-437e-a4df-c4696cdc3d02)), and the specification's product notes say only NTFS implements that, while other filesystems report success and do nothing.

## What Result reports

```go
type Result struct {
	Reach   *Reach // under WithMode or WithDataMode, who besides the owner can reach the file; nil otherwise
	Path    string // the cleaned final path
	Durable bool   // true only when the file and every directory its path depends on were synced
}
```

`Path` is absolute for the package-level writes. For the `*InRoot` writes it is the root's directory joined with the cleaned relative name.

`Reach` is set under `WithMode` and `WithDataMode`, read from the staged file just before the rename, as `CheckDataFile` reports it. Nil there means the owner alone can reach the published file. It describes the file as published, not a later change to it. [File modes](file-modes.md#key-material-and-data) explains its values.

A nil error means the data reached its final name in the directory the write opened at its start, which is the final path unless a directory on that path moved during the call. The write either fully succeeded, or its rename completed while a directory sync failed, for example with an `EIO` from a failing disk. In that case the data is at the path, and the write logs the sync failure at `Warn`. `Result.Durable` tells the two outcomes apart, so a caller that cares about crash durability reads it rather than decoding error types.

On Windows `Durable` is true only on a local NTFS volume, when both the temp sync and the flush after the rename succeeded. A failed flush is logged at `Warn`. On ReFS, FAT, exFAT and network shares every write reports `Durable == false`, because nothing documents that a flush persists a rename there. A share or mapped drive reports the server's filesystem name, often NTFS, so the package asks whether the volume is remote rather than trusting the name. The package logs that once per volume, at `Info`, rather than warning on every write.

A caller that needs strict durability treats `Durable == false` as a failure to act on, by retrying or alerting. A caller that only needs atomicity can ignore it. An error from any step before the rename means the data did not reach its final path. An error from the rename itself leaves the outcome unknown, as [Errors](#errors) explains.

`WithMkdirMode` and `WithMkdirAll` are covered by the same guarantee. Each directory the write creates has its own parent synced as it is made, except on Windows, which has no directory sync: there the write's flush of the published file stands for it on local NTFS, and `Result.Durable` is false on the volumes listed above. A directory entry that was never synced into its parent can vanish in a crash and take the whole subtree with it, including a file that was itself synced and renamed. On Linux and macOS a write that creates three directory levels therefore syncs four directories, and `Result.Durable` is false if any of those syncs failed. A level another writer created between the write's check and its own `mkdir` is synced too.

`EnsurePrivateDir`, `EnsureDataDir` and their `*InRoot` forms sync the parent of their directory on every call, whether they created the directory or found it, so a file a write reports as durable inside that directory does not vanish with it. A failed sync returns `ErrParentNotSynced`, which is safe to retry. All four open the parent before they create anything, so a parent they cannot read is refused first, with an error matching `fs.ErrPermission` that a retry does not cure, and nothing is created. The `*InRoot` forms' `ErrParentNotSynced` names that parent relative to the root. With `"."`, and the absolute forms with `/`, they sync nothing. Before they return, all four look the directory up again, so one, created or found, that is no longer where they judged it is `ErrRaced`. The absolute forms look in the parent they opened and do not read the whole path again. The `*InRoot` forms resolve the parent again from your root, compare it with the one they opened, then look at the directory in it. With `"."` or `/` there is no such look.

## Flushing a directory you populated yourself

`SyncDir` and `SyncDirInRoot` flush one directory's entries, for a name this package did not publish: a link, or a file another library created in a directory you own. The atomic writes already flush the directories they publish into, so a caller that only writes through this package never needs either.

They flush the directory named and no ancestor. A directory never flushed into its parent can vanish in a crash and take everything below it, so a caller that created a chain flushes each level, which `WithMkdirAll` does for a write.

The directory flushed is the one you named. On Unix both forms open its parent once, its ancestors resolving as they do for any path, or through the root for `SyncDirInRoot`, and run the check, the open and any refusal's second look in that one parent, so an ancestor moved meanwhile moves no step. They then confirm that the directory opened is the one the check inspected, so a real directory moved into the name while it was opening is `ErrRaced` rather than a flush reported against the name you gave. On Linux the parent is opened for lookups alone, so a parent you can search but not read serves, and the final component is opened on its descriptor, so the kernel refuses a link there. On macOS and the BSDs the parent is opened for reading, so it needs read permission, and the component is opened through it, which follows a link there inside the parent: the identity check refuses another directory, and a link still at the name after the open is refused rather than followed. Both refuse a symlink with `ErrSymlinkTarget` and anything that is not a directory with `ErrNotDirectory`. An occupant planted at the name after that check is `ErrRaced`, in either form, since a retry can cure it, and also carries its own class when the second look still finds it, and a name that stops resolving in that window is `ErrRaced` alone. A refused open whose second look finds the same directory comes back as that refusal, named by the name you gave, when the directory itself gives it, such as the `EACCES` of one the process may look up but not read, and is `ErrRaced`, keeping the cause, when only another object gives it, such as the root's refusal of a link.

That confirmation compares the device and inode number. It cannot tell the directory you named from another directory that reused the number the original released, the residual [Leases](leases.md) states for a lock file.

`SyncDirResult.Durable` says that this directory's own entries were synchronized, as far as the backing filesystem's persistence reaches. A tmpfs holds them in RAM, so a `true` there is a successful `fsync` and no more. It covers neither file contents nor any ancestor.

A failed flush is an error, not `Durable == false`, and it leaves the durability of those entries unknown. A write reports the same failure the other way, with a nil error and `Durable == false`, because its data did reach its final path and only the crash guarantee is missing. A flush is the whole of `SyncDir`, and a nil error would hide an `EIO` behind a boolean the caller may not read. With a nil error, `Durable == false` means one thing only, that this platform has no directory sync.

On Windows that is the whole story. Windows has no directory sync, so a call that validates the name flushes nothing, returns a nil error with `Durable == false`, and logs the reason at `Info`. The directory is left exactly as found. A missing directory, a regular file, a reparse point at the name or a name that escapes the root is still an error there, as it is on unix. A caller that needs crash durability for a name on Windows gets it the way a write does, by flushing the published file on a local NTFS volume.

## Concurrent writers

Each write stages its own temp file under a random name, created exclusively. Two writers on one path each publish a whole file, and the last rename wins. A write takes no lock, so a caller that must not lose an update holds a lease around each read and write, as [Leases](leases.md) explains.

## Errors

Every error matches with `errors.Is` or `errors.As`.

| Error | Meaning |
| --- | --- |
| `ErrEmptyPath` | The path or name argument was empty |
| `ErrUnsafePath` | The path is not absolute, holds a NUL byte or names no entry (`.`, `..`), or a root-relative name is absolute. `CheckDataDirInRoot`, `EnsureDataDirInRoot`, `EnsurePrivateDirInRoot` and the deprecated `CheckPrivateDirInRoot` also refuse a name whose first component, once cleaned, is `..`, by its spelling, before any lookup. A symlinked ancestor that leads out of the root is not this error: `os.Root` refuses it while it resolves the name, with an error of its own. On Windows a rooted path (`\data`) or a drive-relative one (`C:data`) is not absolute. See [Confinement](confinement.md). A nil `*os.Root` or `*os.File` is refused with it too |
| `ErrInvalidArgument` | An argument no call could mean: a non-positive sweep `maxAge`, a negative read `maxBytes`, `WithMode(0)`, `WithDataMode(0)` or `WithMkdirMode(0)`, or a nil reader or walk function. Nothing is created, read or removed first |
| `ErrFileTooLarge` | A file exceeded the read limit, or content exceeded a `WithMaxBytes` cap. On a write it may arrive inside a `*WriteError` |
| `ErrSymlinkTarget` | The target of a write is a symlink, `OpenRegularNoFollow`, `OpenRegularInRootNoFollow`, `EnsurePrivateDir`, a `CheckPrivateDir` call, `CheckDataDir`, `EnsureDataDir`, their `*InRoot` forms or a lease refused one, or `OpenParentInRoot` found a symlinked ancestor |
| `ErrRaced` | `OpenRegularInRootNoFollow` saw the name change identity between its symlink check and its open, `SyncDir` or `SyncDirInRoot` saw the directory at the name change between its check and its open, `EnsureDataDir`, `EnsurePrivateDir`, `CheckDataDirInRoot`, `EnsureDataDirInRoot`, `EnsurePrivateDirInRoot` or the deprecated `CheckPrivateDirInRoot` saw it change or vanish between its check and its open, found the directory its own `mkdir` had just made or found gone or replaced, or no longer found the opened directory in the same parent at the name before it passed, `TryLease`, `TrySharedLease` or their `*InRoot` forms found the lock file replaced between its look and its lock, an open of it refused for another object that was at the name for an instant, or the name no longer reaching the locked file, `AcquireLease` or `AcquireSharedLease` saw the context end while it kept being replaced (wrapping the context's error), `OpenParentInRoot` saw an ancestor directory do so, or a write or probe under `WithMkdirMode` or `WithMkdirAll` found a level its own `mkdir` had just made gone, not a directory, or another directory at its open, or, under `WithMkdirMode` before proving its mode, already holding entries with another mode or owner; the four directory ensures refuse a directory they just made that holds entries the same way. A retry is the right response |
| `ErrNotRegular` | The name resolved to a directory, FIFO, device node or socket. Refused on read, on remove, on write, as a lock file, and by `CheckPrivateFile` and `CheckDataFile` |
| `ErrNotDirectory` | `EnsurePrivateDir`, a `CheckPrivateDir` call, `CheckDataDir`, `EnsureDataDir` or their `*InRoot` forms found a file, FIFO, device node or socket at the name, or `OpenParentInRoot` found one in an ancestor's place |
| `ErrNotOwned` | `EnsurePrivateDir`, `CheckDataDir`, `EnsureDataDir`, their `*InRoot` forms or a deprecated `CheckPrivateDir` call found a directory, `CheckDataFile` or `CheckPrivateFile` a file, a `WithMode` write its staging file, or a lease a lock file, not owned by the expected user (the effective user, or `WithOwner`'s), or could not tell. A directory or lock file whose owner's mode refused the lookup or open is this error too, wrapping that refusal, so it also matches `fs.ErrPermission`. A parent the process cannot search or read is not this error: it matches `fs.ErrPermission` alone |
| `ErrModeTooOpen` | Deprecated: no call returns it. Reach is reported as a `*Reach` ([File modes](file-modes.md#key-material-and-data)) |
| `ErrLeaseHeld` | `TryLease` or `TrySharedLease` found the lease held by another holder, or `AcquireLease` or `AcquireSharedLease` saw the context end while it was, wrapping the context's error |
| `ErrParentNotSynced` | `EnsureDataDir`, `EnsurePrivateDir` or their `*InRoot` forms could not fsync the parent of the directory after every check passed; its `FailedName` is that parent, relative to the root for the `*InRoot` forms. The private forms log the directory's reach warning on that failing call too. An fsync that fails with a permission errno after the open succeeded is this error too, and still matches `fs.ErrPermission`. The directory stays where it is, whether the call created it or found it, so a retry finds it and syncs again. Safe to retry, as `ErrRaced` is, unlike their other errors. A parent the process cannot read is not this error: it matches `fs.ErrPermission` and fails every retry |
| `ErrModeNotStored` | `EnforceMode`, or a write or probe under `WithMkdirMode`, found the filesystem stored a different mode than asked. A directory level refused this way, or one whose open failed right after its create, is removed again through the handle on its parent that the create used, while it is still the empty directory this call created, so a retry fails the same way. One another writer put in its place before the call compared it stays, with no removal tried. One another writer has filled stays too, and the error then also carries the failed removal's errno. A lease, `EnsurePrivateDir`, `EnsureDataDir` and a write under `WithMode` or `WithDataMode` never return it: there a mode not stored is a `ReachUnproven` reach |
| `ErrNoReplaceUnsupported` | For `RenameNoReplace`, `MoveAside` or their `*InRoot` forms the filesystem refused both a rename that replaces nothing and, for a regular file, a hard link, or a folder was to move into itself. Nothing was moved |
| `ErrAborted` | `PendingFile.Commit` was called after `Cleanup` or `Close` aborted the write |
| `ErrFileBusy` | Windows only. Another handle refused the replace on every retry, or the context ended while waiting to retry. It arrives inside a `*WriteError` with `PhaseRename`, wrapping the last `syscall.Errno`: a sharing or lock violation means a handle held the file, and access denied is either such a handle or an ACL refusal |
| `ErrModeUnsupported` | `EnforceMode`, `EnsurePrivateDir`, `EnsurePrivateDirInRoot`, a deprecated `CheckPrivateDir` call, `CheckPrivateFile`, `CheckDataDir`, `EnsureDataDir`, their `*InRoot` forms, `CheckDataFile`, or a write or probe given a nonzero `WithMode`, `WithDataMode` or `WithMkdirMode`, on Windows only. A zero mode is `ErrInvalidArgument` on every platform. A lease returns it with `errors.ErrUnsupported` too, on Windows for every form, and on macOS, FreeBSD, OpenBSD, NetBSD, DragonFly and illumos for the four `*InRoot` forms (see [Leases](leases.md#platforms)). Returned before anything is created |
| `ErrNoCustody` | `Trust.CheckCustody` or `Trust.CheckCustodyEntry` refused, as a `*CustodyError`, or was given an empty path, alongside `ErrEmptyPath` |
| `ErrCustodyUnsupported` | `Trust.CheckCustody` or `Trust.CheckCustodyEntry` off Linux. It wraps `errors.ErrUnsupported` |

Each refusal that found something worth naming arrives as a typed error carrying what the check read, so a caller can report it with `errors.As` instead of parsing the message or looking at the path again, by which time it may have changed. Each unwraps to its sentinel, so `errors.Is` still matches.

No message holds the path, the root-relative name or the path component it refused, and none holds the wrapped operating-system error's own text, which names the path too. A message carries this package's words plus, when the cause is a `syscall.Errno`, that errno's text, such as `no space left on device`. The refused name is behind the error's `Name()` method and the cause behind `Unwrap`, so `json.Marshal` and `%#v` of the error leave both out too, and `FailedName(err)` reads the name from any of them in one call.

An operating-system failure a public call hands back arrives inside a `*NameError` for the same reason, carrying the operation this package was performing and that errno's text. The cause stays in the chain, so `errors.Is(err, fs.ErrPermission)` and `errors.As(err, &errno)` reach it. `errors.As(err, &pathError)` reaches a `*fs.PathError` only when the failing operation named the path you passed, cleaned, or the name of the `*os.File` you passed. A failure on a name this package derived is reduced as `ReduceOSError` does, so `errors.As` finds no `*fs.PathError` or `*os.LinkError` in it: a temp it staged for a write, a probe file, a lease's staging name or the base name of a nested `*InRoot` lock file, a parent, ancestor or path component it split from your name, a directory entry a walk found, and a descriptor it opened whose name joins the root's or adds `"."`. A configured path is operator-chosen text that can carry a deployment's own secret name, and the caller already holds the path it passed. `FailedName` still gives the name the refusal was about: the name you passed, relative to the root for the `*InRoot` forms, the destination for a write, and for `ErrParentNotSynced`, `OpenParentInRoot` and a walk, the parent, the component or the entry.

`ReduceOSError` applies the same rule to an operating-system error your own code wraps. Pass it an error about a path your code derived itself, such as a lock file, a temp name or a rotation file, before you wrap or return it. A path your own caller passed may stay whole, since that caller already holds it.

It returns the `syscall.Errno` held by the first `*fs.PathError`, `*os.LinkError` or `*os.SyscallError` that `errors.As` would find in the error's tree, so `errors.Is` still matches that errno and the `fs` sentinels it stands for. An error holding none of those types comes back unchanged, and nil stays nil.

When that type's cause holds no errno, such as an `*os.Root` refusal or `fs.ErrInvalid`, it returns an error of fixed text that `errors.Is` matches as the cause does. Neither `errors.As` nor `Unwrap` reaches the cause, so its type, fields and methods are out of reach and `==` against it is false. Match it with `errors.Is`.

For a name that leads out of its `os.Root`, the text is `path escapes from parent`. Otherwise it is the one fixed for the first of `fs.ErrInvalid`, `fs.ErrPermission`, `fs.ErrExist`, `fs.ErrNotExist`, `fs.ErrClosed`, `errors.ErrUnsupported` and `os.ErrDeadlineExceeded` that the cause matches, such as `invalid argument` for `fs.ErrInvalid`, else `filesafe: operating-system error`. A nil one of those three types, or one with no cause, gets that last text and matches no error.

Only the first of those types counts. For an `errors.Join` of two operating-system errors, reduce each one before joining them. Add your own sentinel, or a context error joined beside it, after the reduction:

```go
f, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE, 0o600)
if err != nil {
	return fmt.Errorf("%w: %w", ErrLockUnavailable, filesafe.ReduceOSError(err))
}
```

```go
if _, err := filesafe.WriteFile(ctx, path, data); err != nil {
	var we *filesafe.WriteError
	if errors.As(err, &we) {
		slog.Error("write failed", "phase", we.Phase, "error", err)
	}
	return err
}
```

| Sentinel | Typed error | Accessors |
| --- | --- | --- |
| any of the sentinels above | `*NameError` | `Name()`, the path, root-relative name or path component refused, `Class`, the sentinel or typed error that refused it, `Detail`, this package's own fixed reason, and the cause, which `Unwrap` returns |
| `ErrNotRegular` | `*NotRegularError` | `Name()`, and `Mode`, whose `Type()` names what was there |
| `ErrNotDirectory` | `*NotDirectoryError` | `Name()`, and `Mode`, the full mode of what was there. `Type()` names a special file and is 0 for a regular file, which has no type bits. For `OpenParentInRoot`, `Name()` is the ancestor component. |
| `ErrNotOwned` | `*NotOwnedError` | `Name()`, `Owner`, the uid that owns it or -1 when that could not be read, `ExpectedUID`, the uid it was compared with, and `EUID`, the effective uid |
| `ErrModeNotStored` | `*ModeNotStoredError` | `Name()`, `Requested` and `Stored`, in the same bits |
| `ErrNoCustody` | `*CustodyError` | `Kind`, `Depth`, the components below `/` of the refused directory or link, `Principal`, `ID` and `Mode`. It holds no name, so `FailedName` reports none |
| `ErrFileTooLarge` | `*FileTooLargeError` | `Limit`, the cap, and `Size`, how large the content was found or would have grown. For a file read or committed, `Size` is a lower bound on its full size. For a rejected write or truncate, it is the size the content would have reached. |

A failure inside the write itself is a `*WriteError` with the field `Phase`, whose cause `errors.Is` matches and whose `Name()` is the destination the write targeted, the value `Result.Path` would have carried. Every phase's operation names the temp or the parent this package opened, so the cause is reduced and `errors.As` finds no `*fs.PathError` or `*os.LinkError` in it; a `WriteReader` reader's own error is kept as the reader returned it. `Phase` is one of `PhaseTempCreate`, `PhaseTempWrite`, `PhaseTempChmod`, `PhaseTempSync`, `PhaseTempClose` or `PhaseRename`. `PhaseTempCreate` covers opening the target's directory, so a missing parent without `WithMkdirMode` or `WithMkdirAll(true)` surfaces there, as well as creating the temp file. `PhaseTempChmod` occurs only under `WithMode` or `WithDataMode`. On Windows the temp stays open until after the rename, so `PhaseTempClose` does not occur there, and `PhaseRename` includes the retry of a busy target. A failed directory sync after the rename has no phase, because `Result.Durable` reports it, and neither has the flush that replaces it on Windows.

Failures before the write starts keep their own types. A parent directory the write cannot reach, such as a regular file in its place, is a `PhaseTempCreate` failure naming the destination, or, under `WithMkdirMode` or `WithMkdirAll`, a `*NameError` naming that directory; a probe reports it at `ProbePhaseCreate`, or at `ProbePhaseMkdir` under those options. Path and symlink failures use the values in the table. On Windows a target with the read-only attribute is refused before the temp file is created, with a `*NameError` matching `fs.ErrPermission`. Context failures wrap `context.Canceled` or `context.DeadlineExceeded`. A `WithMkdirMode` or `WithMkdirAll` directory creation failure is a `*NameError` whose `Name()` is the directory, wrapping the underlying `os` error.

Two failures after the data is staged keep their own types as well, so a caller that only checks for a `*WriteError` misses them. The barrier that runs on the staged temp file before the rename checks the context again, and a `PendingFile.Commit` whose context is already done fails there wrapping `context.Canceled` or `context.DeadlineExceeded`. The same barrier checks a `WithMaxBytes` cap against the staged file's own size, so content written straight to the `*os.File` a `PendingFile` embeds fails with `ErrFileTooLarge` and a `*FileTooLargeError`. Neither publishes, and both leave the temp file to be removed.

A `*WriteError` in any phase before `PhaseRename` means this write did not publish. The data did not reach its final path, and this write changed nothing there. That is not a claim that the path still holds the file it held before, because another writer can publish over it while this write is failing.

A `PhaseRename` error leaves publication unknown. The rename can fail after it took effect, so a `WithMode` write logs its final reach warning before it returns that error, as it does for a write that reports publication; `PendingFile.Commit` logs it only when the final reach differs from the one `NewPendingFile` warned. The destination may then hold the new file, the old one, nothing, or a version another writer published in between. A caller whose next step depends on the contents reads the destination back under its own concurrency protocol. Reading the intended bytes establishes the current contents only, not that this write placed them. To decide whether a write needs this reconciliation, use `errors.As` for a `*WriteError` and check whether its `Phase` is `PhaseRename`. Every earlier phase, and every plain error the write returns, means this write did not publish.

Read back through the same directory handle as the write. After a write of `base` through a parent you pinned with `OpenParentInRoot`, read `base` back through that same parent, with `ReadBoundedInRoot`, or with `OpenRegularInRootNoFollow` and `ReadBoundedFile` when a final symlink must be refused. If an ancestor was repointed since the write, a read that resolves the whole name again can reach another directory. [Leases](leases.md) has the full sequence. `Identify` with `FileIdentity.Matches` compares file identity and modification time, not content. It tells a caller the file changed, never that the caller's bytes are the ones present.

The destination survives a failed rename less often than its error list suggests. POSIX excepts `EIO` from the clause that promises an unaffected destination for the errors [rename(2)](https://man7.org/linux/man-pages/man2/rename.2.html) lists, so an `EIO` can arrive once the new name is in place. On NFS a rename whose reply is lost is retransmitted by the client. The second call can return `ENOENT` after the temp file is already gone, while the new content sits at the path, and a server that replays its cached success can answer a nil error instead.

## The cause in one word

`CauseOf(err)` says why an operation on a file failed, for an error of filesafe, of package `os` or of a system call, wrapped or not. `String()` is a word for a log field, and `Describe()` is one sentence for a person. Neither holds a path.

```go
if err != nil {
	cause := filesafe.CauseOf(err)
	slog.Error("backup not saved", "cause", cause) // cause=full
	return cause.Describe()                        // The disk is full, or its quota is used up.
}
```

| Word | What it stands for |
| --- | --- |
| `not_found` | Nothing has this name, or the folder it belongs in is missing |
| `exists` | Something has the name already, or a folder is not empty |
| `permission` | The app is not allowed to do this |
| `full` | The disk is full, or a quota is used up |
| `too_large` | The file is over the limit of a call such as `ReadBounded`, or of the disk |
| `read_only` | The disk is mounted read-only |
| `not_directory`, `not_regular` | Something else stands where a folder or a file is expected |
| `symlink` | A link stands where none is followed, or links lead in a circle |
| `not_owned` | Another user owns it than expected |
| `mode` | The disk does not keep the permissions asked for |
| `raced` | It changed between the check and the act. A second try is right |
| `busy` | A program holds it, a lease included, or something is mounted there |
| `exhausted` | The machine has no open files, processes or memory left |
| `io` | The disk or the network share failed |
| `unsupported` | The disk does not know how to do this |
| `canceled` | The context or a deadline ended first |
| `unknown` | None of these |

Of several faults in one error it names the most telling: a verdict of filesafe before one of the system, and any fault before the end of a context, which is often its consequence. `CauseOf` asks `errors.Is` and never reads a text, so an error that only prints a cause is `unknown`. A lock you take yourself with `flock` answers `EAGAIN` while another holds it, which reads `exhausted`, as for a process that could not start. Look for that one first, or take the lock with `TryLease`. The words stay as they are, and a release can add one. Keep an answer for a word you do not know.
