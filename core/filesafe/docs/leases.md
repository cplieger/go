# Leases

This page explains how a filesafe lease lets one process at a time work on a file, what it refuses and where it holds, for a developer coordinating processes that share files on one host.

## What a lease is

A lease is a `flock(2)` lock on a lock file, held until `Close`. `AcquireLease` waits for it and `TryLease` gives up at once with `ErrLeaseHeld`. Both take an exclusive lease, which one holder has at a time. `AcquireSharedLease` and `TrySharedLease` take a shared lease, which any number of readers hold together while no exclusive holder has it.

`AcquireLease` and `AcquireSharedLease` retry every 50 ms until the lease is free or the context ends. A released lease is seen within one retry. No attempt starts once the context is done, and a context already done at the call returns its error. An attempt already running when the context ends finishes, and a lease it takes is returned. A context that ends while another holder has the lease returns `ErrLeaseHeld`, wrapping the context's error, and one that ends while the lock file keeps being replaced returns `ErrRaced` instead.

The kernel ties the lock to the open file, so it drops it when the holder closes it or exits, a crash included. Two leases on one path in one process exclude each other as two processes do, so a process takes each lease once and shares it. Keep the `*Lease` reachable until `Close`: one the garbage collector reclaims closes its descriptor, which releases the lease.

## The lock file

Name the lock file after what it guards, `<path>.lock`, in the same directory. The exclusive forms create it at 0600, owned by the process's user, when it is missing. They create no directory, so a missing parent is an error matching `fs.ErrNotExist`. They make the file under a temporary name in the same directory, set its mode, and only then link it to its path, so no other process can open it there before its mode is set. A filesystem that stores another mode does not stop the lease, since the lock file is data, as below. A filesystem without hard links cannot create one that way, but a lock file made there beforehand works. A crash between the create and the link leaves a temp file that `CleanupStaleTemps` reclaims. The shared forms never create it: a missing file is an error matching `fs.ErrNotExist`, which a reader can take to mean no exclusive holder has run yet.

Exclusive creation requires the other writers in that directory to leave staging entries alone. The temporary name is created exclusively and carries a random suffix. Nothing stops a writer that can create entries in the same directory from replacing that entry before the link. The mode would then be set on this process's own file while the link publishes the replacement, and the cleanup would unlink it. The attempt names that staging entry twice more, to link it to the lock file's path and then to remove it, so the requirement covers the whole attempt and not only the moment of creation.

So keep the lock file's directory writable only by the users of its lease, which is what makes the owner check meaningful too. A caller that must tolerate hostile writers in that directory stages its lock file in a directory it controls on the same filesystem, then links it from that directory's own descriptor. The absolute-path forms open the lock file's directory once by its path and run every step through that handle, then read the path again to confirm it still reaches the locked file, so an ancestor moved meanwhile is `ErrRaced`, never a lock on another file.

The lock file is data, judged as `CheckDataFile` judges a file: its reach is never refused. `Reach` reports it, read again at each call on the descriptor the lease holds, so a mode or list widened or narrowed after the take shows, and a file no longer owned by the current effective uid is `ErrNotOwned`. After `Close` it returns an error matching `fs.ErrClosed`, and a `Close` waits for a `Reach` in progress. It answers for the locked file, not its name, which `Covers` checks. Another user who can open the lock file can take a `flock` on it and hold the lease against you, and your own attempts then report `ErrLeaseHeld` for as long as that descriptor lives. Who may do that is the operator's call: keep the lock file and its directory closed to other users when nobody else should hold the lease, and raise a non-nil `Reach` as a warning. On a filesystem whose inherited ACL widens new files, a created lock file carries what it inherits. Use the `*Lease` a form returns, never a copy of the value: a copy has a lock of its own, so its `Reach` and `Close` stop waiting for each other (`go vet` reports such a copy).

Never remove a lock file, even after `Close`. A holder that waited on the removed file would lock it while a newcomer locks the new one, and both would believe they hold the lease. `Covers` tells a holder whether the file it locked is still at its path.

Before it locks, every form refuses, from its look at the name or from the open descriptor:

- a symlink at the path, with `ErrSymlinkTarget`, without touching the file it points to;
- a directory, FIFO, socket or device, with `ErrNotRegular` (a `*NotRegularError`);
- a file another user owns, with `ErrNotOwned` (a `*NotOwnedError`), since its owner could swap it. When somebody holds that file's lock, the error matches `ErrLeaseHeld` as well. `ErrNotOwned` alone does not show that nobody holds it, because a file you may not open cannot be asked, and a shared form does not see another shared holder. So do not start a second server on it. The look takes the lock for an instant where it is free, and a `TryLease` of the rightful owner at that instant answers `ErrLeaseHeld`.

A wider mode, an access-control grant, a list that cannot be read and a created file whose 0600 the filesystem did not store are all leased.

Each of those errors carries the lock file's path, or its root-relative name as you passed it, cleaned, on the error rather than in the message. Read it with `filesafe.FailedName(err)`, or with `errors.As` and the typed error's `Name()` method. [Durability and errors](durability.md#errors) explains why no message holds a name.

Only the final component is checked. The absolute-path forms open the lock file's directory once by its path and name only the lock file and its temp inside it, so an ancestor repointed after that open moves no step. On Linux the lock file is opened on that directory's descriptor with `openat(2)` and `O_NOFOLLOW`. On the other platforms it is opened through that directory with `os.Root`, which follows a link at the name inside it, so a link the directory's lstat sees is refused with `ErrSymlinkTarget` before any open. A link planted after that look is followed inside the directory only: the compare of the opened file with that look refuses another file as `ErrRaced`, and a link that still leads to the same file is refused by the final look at the name while it is still there. Before the lease is returned, the path is read again and must reach the locked file, or the answer is `ErrRaced`. A waiting form starts each attempt from the path again, so after a directory on the path is replaced it waits for, and takes, the lock file the path then reaches: the one every other process using that path locks. The directory requirements above are what keep those refusals meaningful.

A lock file replaced between its open and its lock is `ErrRaced` from `TryLease` and `TrySharedLease`, and a retry from the waiting forms. So is an open refused with an error no regular file there gives, such as `EISDIR` from a directory or the errno a no-follow open answers for a link, when the next look finds the lock file the attempt read back at the name: the open met another object for an instant. An access refusal of that same file, such as `EACCES`, is returned as it stands. A waiting form whose context ends while the file keeps being replaced returns `ErrRaced` wrapping the context's error, since nobody held the lease.

A directory, FIFO, socket or device that is stable at the name is refused before anything is opened, and so is the target of a final symlink: on Linux the kernel refuses the link itself, and elsewhere the attempt refuses the link its look sees. One case is not. A special file substituted at the name between that read and the open is opened, with `O_NONBLOCK` so a FIFO with no writer cannot stall the call. Once that open succeeds, the substitute is refused on the descriptor with `ErrRaced`, because the identity check runs before the type check, or `ErrNotRegular` where it holds the inode number the original released. An open of it that fails is classed as above.

Contention is reported as `ErrLeaseHeld` only while the file the attempt locked is still the one at the name. When the name has moved to another file, the answer is `ErrRaced`, because the holder of the file that was opened is not the holder of the lock file you named. A second name for one file, made with `link`, is the same lock, so that case is reported as contention.

## Taking a lease through an os.Root

`AcquireLeaseInRoot`, `TryLeaseInRoot`, `AcquireSharedLeaseInRoot` and `TrySharedLeaseInRoot` take the same four leases on a name inside a root you opened with `os.OpenRoot`. Use them when several steps must act on one file. A lease, a privacy check, a read and a write that each resolve the path again can land on different files. A symlink above the name can be swapped between two of those steps.

The lock file is created, opened, locked and re-checked through the lock file's own parent directory, which the attempt resolves once and pins. No component above the name resolves a second time during one attempt, so a symlink swapped into an ancestor after the attempt starts cannot redirect the lock, its temp or its cleanup. A name whose inner directory is itself a symlink is refused too, so the parent must be a real directory chain. `name` must be relative and must name an entry, so `"."` and `".."` are refused with `ErrUnsafePath`, as is a nil root.

One attempt runs these steps in order, and each one is its own moment.

1. Pin the lock file's parent, component by component, refusing a symlink at any of them.
2. Read what is at the lock file's name through that pinned parent, with `lstat`. This step reads metadata and opens nothing.
3. Open that name on the pinned parent's descriptor, or create the file under a staging name and link it there.
4. Check that the open descriptor still holds the file step 2 read, then its type and owner.
5. Take the `flock` on that descriptor. The lock belongs to the open file, not to the name.
6. Read the name again through the pinned parent, and a second time through your own root, and confirm both reach the locked file.

Steps 2 to 6 are separate observations rather than one instant, which is why a name that changes between any two of them is `ErrRaced` instead of a verdict about whatever is there now. Step 6 resolves your own name a second time on purpose. Reading it again is the only way to learn whether the parent the attempt pinned is still the directory that name reaches.

The lock file itself is opened by its base name on that pinned directory's descriptor, with `openat(2)` and `O_NOFOLLOW`. The kernel refuses a symlink at the name rather than resolving it, as it does for the absolute forms on Linux. The shared forms never create the lock file, and they refuse a missing one without opening any leaf, so a link that appears at the name while they decide cannot be locked in its place. Resolving the parent does open directories, and no open there names the lock file.

Step 6 is what makes a nested name safe, and it answers `ErrRaced` when either lookup misses. A directory swapped above the lock file after the pin leaves the lock on a file your name no longer reaches, and another caller could lock a new lock file in the replacement directory. The confirmation establishes coverage at the instant of those two lookups and nothing beyond it. `Covers` answers the same question later.

`Covers` reads through the root you pass, so keep that root open while you hold the lease. A closed root makes `Covers` return an error instead of a verdict, and `Close` on the lease never closes the root. `Covers` resolves the name again on each call, so its verdict holds only for that moment.

## Holding a lease over a file in a shared tree

A lease protects the lock file. It does not pin the path resolution of your data file, and a lock taken through one directory says nothing about a write published into another. Run the whole sequence through one pinned parent:

```go
parent, base, err := filesafe.OpenParentInRoot(root, "tenants/acme/state.json")
if err != nil {
    return err
}
defer parent.Close()

reach, err := filesafe.CheckDataDirInRoot(parent, ".")
if err != nil {
    return err
}
if reach != nil {
    slog.Warn("lock folder is reachable by others", "reach", reach.String())
}
lease, err := filesafe.AcquireLeaseInRoot(ctx, parent, base+".lock")
if err != nil {
    return err
}
defer lease.Close()

current, err := filesafe.ReadBoundedInRoot(ctx, parent, base, 1<<20)
if err != nil {
    return err
}
next := update(current)
if _, err := filesafe.WriteFileInRoot(ctx, parent, base, next); err != nil {
    return err
}
```

`OpenParentInRoot` resolves `tenants/acme` once and refuses a symlink component. `parent` is a fresh root on that directory, which you close yourself. Every later step names only `base` or `base+".lock"` inside it, so the privacy check, the lease, the read and the write all address the same directory, and every waiting retry stays in it.

Take the lease through the outer root instead and the two halves can part. If `acme` is repointed in between, the lock lands on the lock file in one directory while the write publishes into another. Keeping the data file directly under the root, with no swappable directory above it, needs none of this. After a `PhaseRename` error, the reconciliation read goes through that same `parent` and `base`, for the reason [Durability and errors](durability.md) gives.

## The lease holds no data

A lease gives no access to its lock file's content. Keep your data in its own file beside the lock file, read it with `ReadBounded` and write it with `WriteFile` while you hold the lease. A lock file that also held data would be rewritten in place, and a power loss could leave it torn, which `WriteFile`'s temp file and rename never do. [Choosing a function](choosing-a-function.md#updating-a-file-one-process-at-a-time) shows the read-modify-write.

## NFS, SMB and other hosts

The exclusive forms open the lock file for writing, because NFS and SMB emulate `flock` with byte-range locks, and an exclusive one needs a file opened for writing ([flock(2)](https://man7.org/linux/man-pages/man2/flock.2.html), "NFS details" and "CIFS details"). A directory cannot be opened for writing, which is why a lease never locks one. The shared forms open it read-only, which a shared byte-range lock allows. Nobody reads or writes the lock file, so SMB's mandatory locks touch nothing.

Linux answers `EACCES` for a lock that somebody holds on an SMB share, where its other filesystems answer `EWOULDBLOCK`. A FUSE filesystem can hand on either. So `EACCES` is `ErrLeaseHeld` too on SMB, on FUSE and where the filesystem cannot be told. A security module that refuses the lock there looks the same, so a waiting form waits until its context ends.

Every form checks the lock file's owner on every filesystem, so a mount must report it. An SMB mount without Unix extensions needs `uid=` set to the process's user, or every form fails with `ErrNotOwned`. A root process on a `root_squash` NFS export fails with `ErrNotOwned`.

A lease is meant for processes on one host. Across hosts it excludes only where the mount carries locks to the server. These mounts keep it on one client, so two hosts would not exclude each other:

- SMB before Linux 5.5, which does not send `flock` to the server, and SMB mounted with `nobrl` ([mount.cifs(8)](https://man7.org/linux/man-pages/man8/mount.cifs.8.html));
- NFS mounted with `local_lock=flock` or `local_lock=all`, and NFS mounted with `nolock` ([nfs(5)](https://man7.org/linux/man-pages/man5/nfs.5.html), `local_lock` and `lock / nolock`).

## Platforms

The absolute-path forms build for the seven platforms where Go's `syscall` package has `Flock`: Linux, macOS, FreeBSD, OpenBSD, NetBSD, DragonFly and illumos. CI runs them on Linux and macOS. On Windows they return an error matching both `ErrModeUnsupported` and `errors.ErrUnsupported`, because Go has no `flock` there. On AIX and Solaris, where Go's `syscall` has no `Flock`, a stub returns an error matching `errors.ErrUnsupported` alone, without `ErrModeUnsupported`.

The four `*InRoot` forms run on Linux only. They need `openat(2)` to refuse a symlink at the lock file's name, and of those seven platforms Go's `syscall` package provides that call on Linux alone. It provides it on AIX too, which has no `Flock`, so no lease builds there either. On macOS, FreeBSD, OpenBSD, NetBSD, DragonFly and illumos the four forms return the same pair of errors as on Windows, rather than take a lease whose exclusion is weaker than this page describes. That will be revisited when a caller needs macOS or a BSD.

## What a lease guarantees

One statement to hand a caller. While you hold a lease on `<path>.lock`, no other holder on this host holds an exclusive lease on the file your call locked. That file is the regular file, owned by your user, that `<path>.lock` named at the instant the lease was taken. The attempt confirmed it was still at that name, through the directory it had pinned, before it returned.

That confirmation is a match on the lookup it completed, not a statement that the name denoted the locked file for the whole call. A lookup walks a name one component at a time, so a directory moved aside during the walk, with the locked file restored at the final component inside the moved directory, still matches. To infer more than the match itself, keep the ancestors stable, or name a single basename inside a parent you pinned yourself with `OpenParentInRoot`, where no ancestor is left to move.

The guarantee covers that file and that instant, and `Covers` re-reads the name whenever you need the answer again. It requires the other writers in the lock file's directory to leave the lock file and the staging entries alone, so that directory must be writable only by the users of the lease. Anyone who can open the lock file can hold the lease too, so keep it closed to everyone who should not.
