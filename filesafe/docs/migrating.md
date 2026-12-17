# Upgrading

This page lists, newest first, each change of filesafe that asks you to edit your code, and the edits. To find the steps between your pin and the new one, run `git diff filesafe/<your version>..filesafe/<new version> -- filesafe/docs/migrating.md` in a clone of cplieger/go, such as `git diff filesafe/v1.3.0-dev.1..filesafe/v1.3.0-dev.4 -- filesafe/docs/migrating.md`, and do the edits it adds oldest first. A release whose diff adds no step needs no change on your side.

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
2. Before taking this version, check the access-control lists of every folder you pass to `CheckPrivateDir`, `CheckPrivateDirInRoot` or `EnsurePrivateDir`, with `nfs4xdr_getfacl` on OpenZFS or `getfacl` for POSIX.1e, and remove any entry granting another user, a group or everyone more than read-attributes, read-named-attributes, read-ACL and synchronize. Those calls now refuse such a folder with `ErrModeTooOpen`. They, and writes under `WithMode`, refuse the same way on a filesystem whose list filesafe cannot read or decode, such as an NFS client mount serving string principals. A folder `EnsurePrivateDir` creates and a file written under `WithMode` have their inherited entries dropped, so they pass.
3. Delete handling of `ErrModeTooOpen` and `ErrModeNotStored` from your lease calls. The lease refuses only a symlink, the wrong type and another owner, so a 0644 lock file, an access-control grant on it and a created lock file whose 0600 was not stored are all leased. If no other user may hold your lease, keep the lock file's folder closed to them, or check the lock file with `CheckDataFile` and raise its reach.
4. Move a data folder from `CheckPrivateDir` or `EnsurePrivateDir` to `CheckDataDir` or `EnsureDataDir`, a data file you opened to `CheckDataFile`, and a data write from `WithMode` to `WithDataMode`, then raise a non-nil `*Reach` (or `Result.Reach`) as a warning. Keep key material, and any folder holding a socket, on the private checks and `WithMode`.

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
