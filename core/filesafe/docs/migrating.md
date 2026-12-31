# Upgrading

This page lists, newest first, each change of filesafe that asks you to edit your code, and the edits. To find the steps between your pin and the new one, run `git diff core/<your version>..core/<new version> -- core/filesafe/docs/migrating.md` in a clone of cplieger/go, and do the edits it adds oldest first. A release whose diff adds no step needs no change on your side.

## A file put aside has the time in its name

`MoveAside` and `MoveAsideInRoot` take no suffix and no limit any more. A damaged file gets the same name in every app, `<name>.unreadable-<time in UTC>`, and five of one name are kept.

1. Delete the second and the third argument of each call.
2. If a page or a log query names your old suffix, such as `.corrupt`, name `.unreadable-` instead. Files that already have the old name stay as they are and do not count.

## The message of a log line is a name

Each message was a sentence, or began with one. It is a name now, and what the sentence said beyond the name stands in the field `detail`. If a test, an alert or a log query of yours looks for an old message, look for the name.

| Old message | Name |
| --- | --- |
| `filesafe.CleanupStaleTempsInRoot: could not pin the parent directory` | `filesafe.cleanup.open_failed` |
| `filesafe.CleanupStaleTempsInRoot: skipping unreadable path` | `filesafe.cleanup.read_failed` |
| `filesafe.CleanupStaleTempsInRoot: remove failed` | `filesafe.cleanup.remove_failed` |
| `filesafe.CleanupStaleTempsInRoot: stat failed` | `filesafe.cleanup.stat_failed` |
| `filesafe: private file is not shown owner-only` | `filesafe.file.reachable` |
| `filesafe: fsync of a created directory's parent failed; write is not durable` | `filesafe.folder.sync_failed` |
| `filesafe: writability probe teardown failed` | `filesafe.probe.teardown_failed` |
| `filesafe: directory fsync after a failed rename` | `filesafe.rename.sync_failed` |
| `filesafe: pending file close during cleanup failed` | `filesafe.temp.close_failed` |
| `filesafe: temp file cleanup failed` | `filesafe.temp.remove_failed` |
| `filesafe: parent-directory fsync failed; write is not durable` | `filesafe.write.sync_failed` |

## A name that vanishes during an open is ErrRaced

`OpenRegularInRootNoFollow`, `ReadPrivateInRootNoFollow`, `OpenParentInRoot`, `RemoveFileInRoot` and the `*InRoot` leases look at a name before they open it. When the name is there at that look and gone at the open, the error now matches `ErrRaced` as well as `fs.ErrNotExist`. `CauseOf` then answers `CauseRaced`, where it answered `CauseNotFound`.

1. If you treat `fs.ErrNotExist` as "nothing is there", you need no change.
2. If you ask for `ErrRaced` first and try again, expect `fs.ErrNotExist` alone from the next call.
3. If you count or show `CauseNotFound`, a file that another program is replacing or removing at that moment is `CauseRaced` there.

When the look after a failed open fails too, the error says so, and holds both causes.

## ReadBoundedFile takes any fs.File

`ReadBoundedFile` takes an `fs.File`, so a file of an `fs.FS` can be read under a limit too. A call that passes an `*os.File` stays as it is. `FileTooLargeError` has a new field, `Grew`, which is true when the file was within the limit at first and grew past it during the read.

1. If you keep `ReadBoundedFile` in a variable or a field, change the type of its second parameter from `*os.File` to `fs.File`.
2. If you write a `FileTooLargeError` without field names, add the third value.
3. If you tell the two cases apart by the text of the error, read `Grew` instead. The text stays the same, but for a file that tells no size, such as a pipe: it no longer says that such a file grew.

## Private and data folders are opened, not only checked

`EnsurePrivateDir`, `EnsureDataDir` and their `*InRoot` forms judged a folder and closed it again, so another folder could take the name before you opened it. They are gone, and so are the names deprecated earlier. `OpenPrivateDir`, `OpenDataDir` and their `*InRoot` forms make or find the folder, judge it and hand that same folder back open ([A folder handed back open](file-modes.md#a-folder-handed-back-open)).

1. Replace `EnsurePrivateDir(dir)` with `OpenPrivateDir(dir)`, which returns an `*os.Root`, a `*Reach` and an error. Keep the root and work through it, for example with `WriteFileInRoot`, and close it after the last use, or close it at once. It takes no options, so leave out `WithLogger` and the others. `EnsurePrivateDirInRoot` becomes `OpenPrivateDirInRoot` the same way.
2. Replace `EnsureDataDir` with `OpenDataDir` and `EnsureDataDirInRoot` with `OpenDataDirInRoot`. They return the root before the `*Reach`.
3. Read the `*Reach` where you read `PrivateDirResult.Reach`. `root.Stat(".")` answers the mode. `Created` and `Repaired` have no successor. After `ErrParentNotSynced` there is neither a root nor a `*Reach`: call again.
4. Replace `CheckPrivateDir` with `CheckDataDir`, `CheckPrivateDirInRoot` with `CheckDataDirInRoot`, and `CheckPrivateFile` with `CheckDataFile`. Each returns the `*Reach` beside the error.
5. Log the warning yourself where you want one. The removed calls logged `private directory is not shown owner-only` or `private file is not shown owner-only`. The new ones log nothing, so write your own line when the `*Reach` is not nil. A `WithMode` write, pending file or probe still logs its warning.
6. Drop `WithRepairOwnedDir` and `WithOwner`, which have no successor. Change the folder's mode or owner yourself before the call. To prepare a folder for another user, make it and change its owner with package `os`, because `OpenPrivateDir` refuses a folder that another user owns with `ErrNotOwned`.
7. Delete `errors.Is(err, filesafe.ErrModeTooOpen)` and any use of `*ModeTooOpenError`. No call has returned them for a while.
8. Read `NotOwnedError.EUID` where you read `ExpectedUID`. The two were equal without `WithOwner`.
9. Remove `PrivateDirOption` from an interface of your own that embeds it. `Option` is now `WriteOption` and `SweepOption`.

## filesafe builds for Linux only

filesafe supports Linux only: its code and tests for other systems are gone, and CI builds and tests it on Linux only. Build and deploy it for Linux; a program that must build for another system keeps its current pin. A Linux build needs no change.

## OpenRegularInRootNoFollow and the directory syncs open the parent once

`OpenRegularInRootNoFollow`, `SyncDir` and `SyncDirInRoot` now open the name's parent once and run the check, the open and any refusal's second look in it, as the sweep and the leases do since the next section. A call that meets no other writer behaves as before, except for these errors:

1. Expect the file or directory the check saw, not `ErrRaced`, when an ancestor of the name is moved between the check and the open: the call stays in the parent it opened first.
2. For a missing or refused parent, read the name with `FailedName(err)` and match the reason with `errors.Is`, such as `fs.ErrNotExist` or `fs.ErrPermission`. The error no longer holds an `*fs.PathError`, since the parent is a name this package derived.
3. On macOS and the BSDs, give the parent read permission: these three calls open it for reading there, as every other call that opens a parent does, so a parent the process can search but not read now fails with `fs.ErrPermission`. `SyncDirInRoot(root, ".")` opens only the root itself. On Linux such a parent still serves.
4. Expect `ErrUnsafePath` from `OpenRegularInRootNoFollow` and `SyncDirInRoot` for a name that leaves the root, such as `..` or `../x`, before anything is opened. The root's own escape refusal used to answer it.
5. On macOS and the BSDs, expect `ErrRaced` for a link or file planted at a `SyncDir` name after its check, with `ErrSymlinkTarget` or `ErrNotDirectory` too when the look after the open still finds it. The error carries the open's errno only where the open itself failed, as for a planted file's `ENOTDIR`; a link the open followed gives none.
6. Match a `SyncDir` directory the process may look up but not open with `fs.ErrPermission`. It no longer also matches `ErrNotOwned` when another user owns it.
7. On macOS and the BSDs, report the name you passed rather than the `Name()` of the file `OpenRegularInRootNoFollow` returns, which can now hold a `.` element between the parent and the file.
8. Treat `ErrRaced` from a lease as a retry when its open of the lock file was refused with an error no regular file gives, such as `EISDIR` or a link's errno, and the next look finds the lock file back at the name. It used to be returned as that open's error, which stopped a waiting form.

## The sweep, the leases and EnsureDataDir go through the directory opened at the start

`CleanupStaleTemps`, `EnsureDataDir`, `AcquireLease`, `TryLease`, `AcquireSharedLease` and `TrySharedLease` now open the directory they work in once and run every later step through that handle, as the writes do since the next section. A call that meets no other writer behaves as before, except for these errors and log lines:

1. Expect `EnsureDataDir` to fail before it creates anything when its parent cannot be read, with an error matching `fs.ErrPermission`. It used to create the directory first and fail at the parent's sync, leaving it in place. For a missing parent, read the directory's name with `FailedName(err)` and match `fs.ErrNotExist`: the error no longer holds the `*fs.PathError` of a `mkdir` naming it. `EnsureDataDir("/")` no longer syncs `/`.
2. Match a regular file or a symlink at an `EnsureDataDir` name with `errors.Is(err, filesafe.ErrNotDirectory)` or `errors.Is(err, filesafe.ErrSymlinkTarget)`, as for `EnsureDataDirInRoot`. They no longer also match the open's errno, such as `syscall.ENOTDIR` or `syscall.ELOOP`.
3. Treat `ErrRaced` from `EnsureDataDir` as a retry, as from `EnsureDataDirInRoot`: the directory it had just made was gone, not a directory, another directory or not empty at its open, or the directory it made or found was no longer at its name in the parent it opened before it returned. It used to judge whatever it then opened at the name.
4. Read the lock file's name with `FailedName(err)` when an absolute-path lease cannot open the lock file's directory, a missing one included, and match the reason with `errors.Is`, such as `fs.ErrNotExist`. The error no longer holds an `*fs.PathError`. A directory the process can search but not read now fails there with `fs.ErrPermission`. Off Linux, a symlink at an absolute-path lease's name is `ErrSymlinkTarget` from the lease's own look, before any open, so the chain holds neither the platform's link-refusal errno (`ELOOP`, `EMLINK` or `EFTYPE`) nor an `*fs.PathError`; read the name with `FailedName(err)`.
5. Treat `ErrRaced` from an absolute-path lease as the `*InRoot` forms' answer when the lock file's path no longer reaches the file it locked before the lease returns. The waiting forms retry it.
6. Expect `CleanupStaleTemps` to return an error, named the directory you passed, for a directory the process can list but not search, matching `fs.ErrPermission`, as `CleanupStaleTempsInRoot` does. Where the filesystem gave entry types in the listing, as most local ones do, it used to count each temp there in `SweepResult.Failed`. An unrelated entry whose metadata cannot be read now fails the sweep the same way; where the listing gave entry types, it used to be skipped. Read that directory's name with `FailedName(err)` and the reason with `errors.Is`: the error no longer holds an `*fs.PathError` naming it.
7. Update a log matcher that reads `CleanupStaleTemps`' Debug lines. They are now `CleanupStaleTempsInRoot`'s: `filesafe.CleanupStaleTempsInRoot: stat failed`, `remove failed`, `skipping unreadable path` and `could not pin the parent directory`, with a `path` field relative to the swept directory instead of a `name` field.

## Each step goes through the directory opened at the start

A write, a `PendingFile`, a probe and `EnsurePrivateDir` now open the directory they work in once and run every later step through that handle, including the levels `WithMkdirMode` and `WithMkdirAll` create. A call that meets no other writer behaves as before, except for these errors:

1. Match a regular file or a symlink at an `EnsurePrivateDir` name with `errors.Is(err, filesafe.ErrNotDirectory)` or `errors.Is(err, filesafe.ErrSymlinkTarget)`, as for `EnsurePrivateDirInRoot`. They no longer also match the open's errno, such as `syscall.ENOTDIR` or `syscall.ELOOP`, and their text no longer ends in it.
2. Expect `EnsurePrivateDir` to fail before it creates anything when its parent cannot be read, with an error matching `fs.ErrPermission`. It used to create the directory first and fail at the parent's sync, leaving it in place. `EnsurePrivateDir("/")` no longer syncs `/`.
3. Expect a regular file where a rooted write needs its parent directory to fail as a `PhaseTempCreate` `*WriteError` naming the destination, or, under `WithMkdirMode` or `WithMkdirAll`, as the parent-directory `*NameError` naming that directory. It used to fail at the target's check with a `*NameError` naming the relative destination. `errors.Is(err, syscall.ENOTDIR)` matches either way, on every platform, and the absolute-path writes report it as before.
4. Treat `ErrRaced` from a write or probe under `WithMkdirAll` as you do under `WithMkdirMode`: a level its own `mkdir` made was gone, not a directory, or another directory at its open, and a retry is the right response. Under `WithMkdirMode` a level that is not empty at its open is `ErrRaced` too, unless it belongs to your user and already has the mode you asked for; `WithMkdirAll` sets no mode on a level and uses a non-empty one as found.

## Derived names no longer reach errors.As

An operating-system error about a name filesafe derived from your arguments is now reduced before filesafe wraps it, to its errno or, when it holds none, to fixed text that `errors.Is` matches as it did, so `errors.As` finds no `*fs.PathError` or `*os.LinkError` naming that name. That covers the temp of a write or `PendingFile`, the probe file, a lease's lock file and its staging name, a parent, ancestor or path component filesafe split from your name, a directory entry a walk found (its `Info` included), and a descriptor filesafe opened whose name joins the root's. Only an error about the path you passed, cleaned, can keep its path error, and some keep it, such as `ReadBoundedInRoot`'s open of your name, whose cause is still the root's own refusal of a link out of it. `FailedName` and the typed errors' `Name()` still give the name ([Durability and errors](durability.md#errors)).

1. Where you read the failing path with `errors.As` to `*fs.PathError` or `*os.LinkError` from an error filesafe produced, such as a write's `PhaseRename` cause or the error a walk hands your callback, read `FailedName(err)` or the typed error's `Name()` instead, and match the reason with `errors.Is` or `errors.As` to a `syscall.Errno`. An error your own walk callback returns comes back as you returned it, and one your `WriteReader` reader returns stays whole inside the `*WriteError`, so `errors.Is` and `errors.As` still reach it.
2. Delete code that strips the path out of such a cause yourself: it now finds none.
3. Read the destination, not the temp, from a `*NameError` inside a `*WriteError` or a `ProbeResult.Err`, and a refused `WithMkdirMode` level's `*ModeNotStoredError` by the name relative to your root for an `*InRoot` write.
4. Expect `EnsurePrivateDir` and `EnsurePrivateDirInRoot` to try to remove a folder they created and could not finish (a failed drop of its inherited list, chmod or `WithOwner` step), so after a removal that succeeds the next call creates it again; a removal that fails joins the error. Expect a folder an ensure form created that another uid owns by the check to fail with `ErrRaced` as well as `ErrNotOwned`.
5. Expect the reach warning of a `WithMode` write or `PendingFile.Commit` whose rename answered an error, and of a private ensure whose parent sync failed, on that failing call. A `Commit` still warns only a reach other than the one its `NewPendingFile` warned.
6. Read `ProbeResult.Leaked` and `Name` at `ProbePhaseCreate` too: a probe whose mode setup failed and whose unlink was refused reports the file it left.
7. Update a log or test matcher that reads `no operating system reason` after a `WriteError`'s phase: a cause that is a `*NotOwnedError`, `*NotRegularError`, `*NotDirectoryError`, `*ModeNotStoredError` or `*ModeTooOpenError`, such as the `*NotOwnedError` of a staging temp another uid owns, now renders that refusal's fixed reason, such as `not owned by the expected uid`. Any other cause with no errno, a `*FileTooLargeError` included, still renders `no operating system reason`.

## Key forms report reach and never refuse it

Every check and create form now refuses only a wrong file, a symlink, the wrong type, a name outside the root or another owner, and reports who else can reach the right one as a `*Reach`. The owner-only create forms also log a reach that is not nil as one warning through `WithLogger` ([File modes](file-modes.md#key-material-and-data)).

1. Where you handled `ErrModeTooOpen` or `ErrModeNotStored` from `EnsurePrivateDir`, a `WithMode` write, `PendingFile.Commit` or a probe, read `PrivateDirResult.Reach`, `Result.Reach` or `ProbeResult.Reach` instead. A folder or file others can reach, a list filesafe could not change or read, and a mode the filesystem did not store are reported there. Pass `WithLogger` to route the warning those calls log.
2. Move `CheckPrivateDir`, `CheckPrivateDirInRoot` and `CheckPrivateFile` to `CheckDataDir`, `CheckDataDirInRoot` and `CheckDataFile`, and raise the `*Reach` they return. The old names still compile and refuse what the new ones refuse, log a reach that is not nil as one warning through `slog.Default()`, and return nil for it. They go at the next major version, and so do `ErrModeTooOpen` and `ModeTooOpenError`, which no call returns.
3. Keep handling `ErrModeNotStored` from `EnforceMode` and `WithMkdirMode`, which still return it.
4. Expect the new `ProbePhaseChmod` where you switch on a probe's phase. Under `WithMode` or `WithDataMode` a probe now sets the final mode after its test byte and before its sync, as the write does, and a failure there is that phase.
5. Expect a `WithMode` write to fail with `ErrNotOwned` in `PhaseTempCreate` when its staging file comes out owned by another uid, such as on an NFS export that maps the writer to another user. Expect a create form to fail when dropping a created object's inherited access list fails with any errno but EPERM, and when removing a created folder's POSIX.1e default list fails with any errno, EPERM included.
6. Read `NotOwnedError.ExpectedUID` for the uid a check required. `EUID` still holds the effective uid. `ErrNotOwned` now reads `filesafe: not owned by the expected uid`, so update a test or log matcher that reads `not owned by the effective uid`.
7. Update a log matcher that waits for `created directory did not keep the requested mode; repaired`, `created directory inherited access-control entries; dropped` or `pre-existing directory was not private; repaired`. They are no longer logged: `PrivateDirResult.Repaired` reports the change, and the reach is the call's one warning.
8. Use `EnsurePrivateDirInRoot` for a private folder inside an `*os.Root` you hold, with `WithOwner` to create it for another user ([Private directories](file-modes.md#private-directories)).

## The custody hint names no Go field

1. A `*CustodyError` that names a user while `Trust.UIDs` is empty now ends `declare the user as trusted`, not `declare it in Trust.UIDs`. If your program offers `Trust.UIDs` under its own setting name, name that setting yourself when the refusal's `Principal` is `PrincipalNamedUser` and your `Trust.UIDs` is empty ([Custody](file-modes.md#custody)).

## A rooted directory check judges "." through the root's own handle

`CheckPrivateDirInRoot` now opens a name through one handle on its parent and judges `"."` through the root's own handle, never through the path the root was opened at. The new `CheckDataDirInRoot` and `EnsureDataDirInRoot` do the same ([File modes](file-modes.md#checking-without-creating)).

1. Where you tell `ErrNotOwned` from `fs.ErrPermission` after `CheckPrivateDirInRoot(root, ".")`, expect a root that no longer lets you search it to return an error matching `fs.ErrPermission` alone. It returned `ErrNotOwned`, read from the directory at the root's path. A root another user owns that you can search but not read still returns `ErrNotOwned`.
2. Expect `ErrUnsafePath`, before any lookup, for a name whose first component, once cleaned, is `..`.
3. On Linux, expect `ErrRaced` for a symlink planted at the name during the check, even one that leads back to the same directory.

## The mode-bits class is split into group bits and other bits

A data reach now tells the mode's group bits from its other bits, and counts neither beside a list it decoded ([File modes](file-modes.md#key-material-and-data)).

1. Replace `filesafe.PrincipalModeBits` with `filesafe.PrincipalGroupBits` or `filesafe.PrincipalOtherBits`, whichever you mean. A test of `r.Principals&filesafe.PrincipalModeBits != 0` becomes `r.Principals&(filesafe.PrincipalGroupBits|filesafe.PrincipalOtherBits) != 0`. On an object with no list, a 0750 folder now gives `PrincipalGroupBits`, a 0705 folder `PrincipalOtherBits`, and a 0755 folder both.
2. Read a grant on an object with an access-control list from the list's classes, such as `PrincipalOwningGroup` and `PrincipalEveryone`: neither mode class is set beside a decoded list.
3. Update a log matcher or test that reads an unproven reach's text. `reach unproven; reachable at least by mode bits` now reads `reach unproven; observed group bits`, `reach unproven; observed other bits` or `reach unproven; observed group bits, other bits`, by the classes observed.

## Off Linux a data reach is unproven

On every platform but Linux and Windows, filesafe reads no access-control list, so `CheckDataDir`, `EnsureDataDir`, `CheckDataFile` and a `WithDataMode` write's `Result.Reach` now answer `ReachUnproven` with the classes the mode shows, where they answered nil or a proven kind. The new `ReachOf` answers the same way there, and so does the new `Lease.Reach` where a lease is taken: macOS, FreeBSD, OpenBSD, NetBSD, DragonFly and illumos. Nothing changes on Linux or for the key checks.

1. Expect a non-nil `*Reach` off Linux, and raise it as a warning, as on Linux.

## Key paths refuse access-control grants and data paths report their reach

The private checks now read the access-control list as well as the mode, the lease treats its lock file as data, and new data forms report who else can reach a folder or file instead of refusing it ([File modes](file-modes.md#key-material-and-data)).

1. Match a too-open refusal with `errors.Is(err, filesafe.ErrModeTooOpen)`. Its text changed from `filesafe: mode grants group or other access` to `filesafe: wider access than a private file or directory allows`. A list that could not be read or decoded arrives as a `*NameError` of that class, not a `*ModeTooOpenError`.
2. Delete handling of `ErrModeTooOpen` and `ErrModeNotStored` from your lease calls. The lease refuses only a symlink, the wrong type and another owner, so a 0644 lock file, an access-control grant on it and a created lock file whose 0600 was not stored are all leased. If no other user may hold your lease, keep the lock file's folder closed to them, or check the lock file with `CheckDataFile` and raise its reach.
3. Move a data folder from `CheckPrivateDir` or `EnsurePrivateDir` to `CheckDataDir` or `EnsureDataDir`, a data file you opened to `CheckDataFile`, and a data write from `WithMode` to `WithDataMode`, then raise a non-nil `*Reach` (or `Result.Reach`) as a warning. Keep key material, and any folder holding a socket, on the private checks and `WithMode`.

## Upgrading to v1.3.0-dev.4

The refused name moved off every filesafe error type's exported `Name` field: `NameError`, `WriteError`, `NotRegularError`, `ModeTooOpenError`, `NotDirectoryError`, `NotOwnedError` and `ModeNotStoredError`. The cause moved off the exported `Err` field of `NameError` and `WriteError`, because the `*fs.PathError` or `*os.LinkError` it holds names the path. `json.Marshal`, `%#v` and a copied struct of these errors no longer render the path. Their other fields stay.

1. Read `e.Name()` where you read `e.Name`, or `filesafe.FailedName(err)` for any of them.
2. Read the cause of a `NameError` or `WriteError` with `errors.As` or `errors.Is` on the error, or `errors.Unwrap(we)` for a `WriteError`, where you read `e.Err`.
3. Stop building these types outside filesafe; a composite literal setting `Name` or `Err` no longer compiles. A refusal of your own wraps the sentinel instead, such as `fmt.Errorf("%w: <your reason>", filesafe.ErrNotRegular)`, or is your own error type. A test fake of a failed write, such as `&filesafe.WriteError{Phase: filesafe.PhaseRename, Err: syscall.EIO}`, becomes `filesafetest.WriteError(filesafe.PhaseRename, syscall.EIO)` from `github.com/cplieger/go/filesafe/filesafetest`.
4. Move `github.com/cplieger/go/httpserver/v3` to `v3.0.0-dev.34` or later in the same change. At `v3.0.0-dev.33` or earlier its `certfiles.go` builds a `filesafe.NotOwnedError` with the `Name` field, so a module that takes this filesafe with an older httpserver fails to compile with `unknown field Name in struct literal of type filesafe.NotOwnedError`. The error names the httpserver file, not yours.

## Upgrading to v1.3.0-dev.1

These changes ship first in `filesafe/v1.3.0-dev.1`, the next dev tag above the highest stable tag, `filesafe/v1.2.0`.

1. Read `(*filesafe.WriteError).Name` for the path a write failed on, or `filesafe.FailedName(err)` for the name any filesafe error refused. `WriteError.Error()` now renders the phase and the operating system's reason, with no path.
2. Match the operating system's reason with `errors.Is(err, fs.ErrPermission)`, `errors.Is(err, fs.ErrNotExist)`, or `errors.As` to a `syscall.Errno`. An `errors.As` to `*fs.PathError` still reaches the operating system's error, and printing that prints a path.
3. `NotRegularError`, `ModeTooOpenError`, `NotDirectoryError`, `NotOwnedError` and `ModeNotStoredError` keep their `Name` field and no longer render it. Read the field.
4. A refusal that a sentinel wrapped with a name reported before arrives as `*filesafe.NameError`. `errors.Is` against the same sentinel is unchanged. A failed operating-system call in `Lease.Close`, `Lease.Covers`, `ReadBoundedFile`, `EnforceMode`, `PendingFile.Write`, `WriteString`, `ReadFrom`, `Truncate`, `Cleanup` and `Close`, the lease's hard-link step, `ProbeResult.Err` of both probes and the walker errors `WalkDirInRoot` hands its callback arrives the same way.
5. A path error under a `NameError` keeps the original tree: `errors.As` to `*fs.PathError` finds a copy naming the caller's path first, and `errors.Is` against the original error and every errno it joined still matches.
6. `WriteError` gained a field, so a positional composite literal of it no longer compiles. Use keyed fields.
7. Delete any code that strips a path out of a filesafe error's message.
