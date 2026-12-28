# File modes and private directories

This page explains how filesafe sets file and directory modes, how it judges key material and data by mode and access-control list, how `EnsurePrivateDir` and `EnsurePrivateDirInRoot` set up a directory only one user may enter, and how `Trust.CheckCustody` judges a directory's custody, for a developer writing credentials, configuration or backups.

None of it applies on Windows. There Go's chmod only sets or clears the read-only attribute, and access is governed by the ACL a new file inherits from its directory. `EnforceMode`, `EnsurePrivateDir`, `EnsurePrivateDirInRoot`, `CheckDataDir`, `EnsureDataDir`, their `*InRoot` forms, `CheckDataFile`, the deprecated `CheckPrivateDir`, `CheckPrivateDirInRoot` and `CheckPrivateFile`, and any write or probe given a nonzero `WithMode`, `WithDataMode` or `WithMkdirMode` return `ErrModeUnsupported` before anything is created or changed. A zero mode is `ErrInvalidArgument` on every platform. A write without them creates the file with the directory's inherited ACL, and `WithMkdirAll(true)` creates missing parent directories the same way. `Trust.CheckCustody` and `Trust.CheckCustodyEntry` return `ErrCustodyUnsupported` everywhere but Linux.

## Ordinary and enforced modes

Pass `WithMode` for any file whose readers must be restricted, such as credentials, configuration and backups. The staging file is created 0600 and must be owned by the effective uid, or the write fails with `ErrNotOwned` in `PhaseTempCreate`, as on a mount that maps the writer to a shared uid. Before any data lands in it, the access-control entries it inherited are dropped where the filesystem allows and 0600 is set ([What the library creates](#what-the-library-creates)). The final file is then set to the requested mode. `Result.Reach` reports who besides the owner can reach the published file, nil for the owner alone, and the write logs a reach that is not nil as one warning through `WithLogger`. What the filesystem kept is reported, never refused: a list it would not let filesafe change, and a mode it did not store, which is `ReachUnproven`. A chmod or stat that fails for another reason fails the write. A pending file warns once for its staging file and again at `Commit` only when the final reach differs, and a probe sets the final mode after its test byte, so it reports the reach the write would have.

Omit `WithMode` for a file in a shared tree whose permissions an operator manages through the umask or inherited ACLs, such as a media library. Such a file is created like `os.Create`, at 0666 through the umask, and is never chmod'ed, so the tree's own policy applies. Replacing an existing file without `WithMode` gives the new file those creation defaults, not the old file's mode.

Pass `WithDataMode(mode)` for a data file whose mode you want set but whose reach is the operator's call, such as a stamp or a store file in a folder the operator shares. The staging file is created at `mode`, keeps the entries it inherits, and is set to `mode` again before the rename. A stored mode that differs is not an error. `Result.Reach` reports who besides the owner can reach the published file, read from the staged file before the rename, and is nil when only the owner can. `WithMode` and `WithDataMode` replace each other, and the last one given wins.

`WithMkdirMode(mode)` creates missing parent directories and proves `mode` on each one it creates. A directory that already exists is never chmod'ed. `WithMkdirAll(true)` creates them as `os.MkdirAll` does, at 0777 through the umask, and proves nothing, for a tree whose permissions the umask or inherited ACLs manage.

## A mode argument is a request

A mode passed to `mkdir(2)` or `open(2)` is a request, not a result. The umask narrows it, and a filesystem with an inheritable ACL can widen it whatever was asked. Measured on a ZFS `nfs4acl` dataset, an inheritable `group@:rwx` entry stores 0770 for a 0700 `mkdir`. A child of a parent that is already 0700 comes back 0770 too, so a narrower parent does not cover it.

`EnforceMode(f, want)` sets the mode on the open handle and then reads the mode back from the same handle. It returns the mode the filesystem stored. A mismatch is `ErrModeNotStored`, a `*ModeNotStoredError` carrying both modes, with the stored mode returned beside the error. Both calls use the descriptor, not the pathname, so a rename in between cannot make it check one file and certify another. It works for a file or a directory, since both are an `*os.File`. It compares only the bits `chmod(2)` can set, the permission bits plus setuid, setgid and sticky.

## Private directories

`EnsurePrivateDir(dir)` sets up one directory level that the effective user owns, made owner-only where the filesystem allows. It is for a private directory inside a parent other users can write, such as a state directory under `/tmp` or a directory for an admin socket. It runs these steps:

- It opens the parent of `dir` once, readable, before it creates anything, and runs every later step through that handle, so a writer that renames an ancestor after that open cannot move a later step elsewhere. A parent the effective user can only traverse fails here, with an error matching `fs.ErrPermission` that a retry does not cure, and nothing is created.
- It calls `mkdir` at 0700 there and records whether this call created the level. Every later decision turns on that, and `os.MkdirAll` cannot report it.
- It opens the result read-only as a directory without following a symlink: on Linux the kernel refuses a link on the parent's descriptor, and elsewhere the opened directory is compared with an `lstat` of the name. A symlink the first look sees returns `ErrSymlinkTarget`; one planted after that look is `ErrRaced` (on macOS and the BSDs the open can follow it first, and the identity check refuses what it reached); anything that is not a directory returns `ErrNotDirectory`, and a planted FIFO cannot stall the call. A directory this call created must be empty when opened: one that already holds entries, whether another directory was swapped in or a cooperating writer filled it first, is refused with `ErrRaced` and left unchanged.
- It reads the owner from the open handle and requires the effective uid, or returns `ErrNotOwned`. A 0700 directory owned by another user passes every mode check, and its owner can still replace it after the verdict returns. When that owner's mode refuses the open itself, the owner is read with `lstat` instead, and the error is `ErrNotOwned` wrapping the open's `EACCES`, so it matches `fs.ErrPermission` too. A parent the effective user cannot search returns an error matching only `fs.ErrPermission`.
- When this call created the directory, the access-control entries it inherited are dropped where the filesystem allows ([What the library creates](#what-the-library-creates)), then 0700 is set. That repairs an ACL that widened the mode.
- When the directory already existed, it is left unchanged by default, since a wide mode on a directory you own can be deliberate.
- It reports the directory's reach in `PrivateDirResult.Reach`, as `CheckDataDir` does, and logs a reach that is not nil as one warning through `WithLogger`. A list the filesystem would not let filesafe change, and a 0700 it did not store, are reported there, never refused.
- Once every check has passed, it fsyncs the parent of `dir` through the handle it opened first, whether this call created `dir` or found it, because another process may have created `dir` a moment earlier and not synced it yet. Without that sync, `dir` and every file in it can vanish in a power loss. A failed sync returns `ErrParentNotSynced`, and the directory stays in place.

`WithRepairOwnedDir(true)` narrows a pre-existing directory's mode to 0700 when it grants group or other access, because the ownership check has already proved it belongs to the caller, and reports the reach that remains. On an NFSv4 list the filesystem's `aclmode` decides what the chmod rewrites, and filesafe removes no entry itself. A refused chmod fails the call. It never changes a root's own `"."`. It is not the default, because a wide mode on a directory you own can be deliberate.

```go
type PrivateDirResult struct {
	Reach    *Reach      // who besides the owner can reach it, nil for the owner alone
	Mode     os.FileMode // the mode the filesystem stored, read back from the handle
	Created  bool        // this call created the directory
	Repaired bool        // this call changed its mode or dropped entries it inherited
}
```

The result is meaningful only beside a nil error. A non-nil error can follow a successful `mkdir`, so the directory may exist while its ownership is unproven. Treat that as fatal rather than retrying into it, except `ErrRaced`, which a retry can cure, and `ErrParentNotSynced`: the parent sync failed after every check passed. The directory stays where it is, whether the call created it or found it, so a retry finds it, reports `Created` false, and syncs again.

`WithLogger` sets the logger for the call's one warning, its reach, which names no path. Without it the warning goes to `slog.Default()`. `EnsurePrivateDir` takes `PrivateDirOption` values, so a write option passed to it does not compile, and the mode is not a parameter.

`EnsurePrivateDirInRoot(root, name)` is `EnsurePrivateDir` for `name` inside an `*os.Root` you hold, resolving names as the rooted checks below do. With `"."` it judges the root's own directory and creates, changes and syncs nothing. `WithOwner(DirOwner{UID: uid, GID: gid})` makes it create the directory for another user, such as a service a setup process prepares a folder for. It needs a direct child of the root and ids from 0 to 4294967294, or it is `ErrInvalidArgument` before anything is created, and `EnsurePrivateDir` refuses it the same way. The directory is created and made owner-only as the effective uid, changed to that uid and gid through its descriptor, and read back. A chown the process may not make, which on Linux needs `CAP_CHOWN`, fails the call and removes the directory it created. A directory it finds must already be owned by that uid, whatever its group, and is never chowned. Its refusal is a `*NotOwnedError` whose `ExpectedUID` is that uid and whose `EUID` is the effective uid.

### A folder handed back open

A check that ends before you open the folder leaves a gap: whoever can write to its parent can put another folder at the name in between. `OpenPrivateDir` makes or finds the folder, judges it and hands that same folder back open, as an `*os.Root`:

```go
keys, reach, err := filesafe.OpenPrivateDir("/data/keys")
if err != nil {
	return err
}
defer keys.Close()
if reach != nil {
	logger.Warn("others can reach the key folder", "reach", reach.String())
}
_, err = filesafe.WriteFileInRoot(ctx, keys, "server.key", key, filesafe.WithMode(0o600))
```

It makes, finds and refuses as `EnsurePrivateDir` does, and logs nothing: the reach is yours to tell. A folder it finds is never changed. `OpenDataDir` is for data, and a folder it makes keeps the access-control entries it inherits. `OpenPrivateDirInRoot` and `OpenDataDirInRoot` do the same for a name inside an `*os.Root` you hold.

After an error no folder comes back, and one the call made can stay on the disk: the next call finds it and judges it. A retry can succeed after `ErrRaced` and `ErrParentNotSynced`. The `Name` of the returned root is not the path you gave, so use your own path in a message.

### Checking without creating

`CheckDataDir(dir)` reaches the same verdict on a directory that must already exist, and creates, changes and syncs nothing. It opens `dir` itself without following a symlink, with no parent opened first as the ensures do, requires a directory owned by the effective uid and returns its reach, which it does not log. A missing `dir` matches `fs.ErrNotExist`. The refusals are `EnsurePrivateDir`'s: `ErrSymlinkTarget`, `ErrNotDirectory` and `ErrNotOwned`. Use it where a missing directory means something is wrong, such as a key directory a separate setup step created, and raise a reach that is not nil. The deprecated `CheckPrivateDir`, `CheckPrivateDirInRoot` and `CheckPrivateFile` judge as `CheckDataDir`, `CheckDataDirInRoot` and `CheckDataFile` do, log a reach that is not nil as one warning through `slog.Default()`, and return nil for it.

`CheckDataDirInRoot(root, name)` runs the same check on `name` inside an `*os.Root` you hold, and `"."` checks the root's own directory as it is now, so a chmod after the root was opened is seen. `"."` is judged through the root's own handle, never through the path the root was opened at. A root whose directory another user has since taken over returns `ErrNotOwned` while the root can still look itself up, and the bare permission error once it cannot. Any other name is opened through one handle on its parent. On Linux that open follows no link at `name`: the kernel refuses a symlink there. On macOS, the BSDs and illumos the open can follow one, and the directory opened is checked against a lookup of `name` before and after the open, so a link to that same directory can pass there for a moment. An in-root symlinked ancestor resolves. A name whose first component, once cleaned, is `..` (`..` or `../x`, never `..x`) is `ErrUnsafePath` before any lookup, and an ancestor link that leads out of the root is refused by `os.Root` as it resolves the name. A change to the name or its parent that the check observes during the call, such as a swap, returns `ErrRaced`, which a retry can cure. A change it does not observe goes unreported. Re-run it before each use of a long-held root.

`EnsureDataDirInRoot(root, name)` and `EnsurePrivateDirInRoot(root, name)` are `EnsureDataDir` and `EnsurePrivateDir` inside a root, and resolve names the same way. Each opens the parent of `name` before it creates anything, so a parent it cannot read is refused first, with an error matching `fs.ErrPermission`. It then creates, opens and syncs through that one handle, so a parent swapped during the call cannot split them. With `"."` it judges the root's own directory and creates, changes and syncs nothing. Two things stay yours, as `EnsureDataDir` assumes. Keep anyone from moving the parent of `name`, or a directory above it inside the root, during the call: the create lands in the parent filesafe holds, wherever it was moved, and the call returns `ErrRaced` only if its final lookup observes the move. On a create in a parent other writers share, also keep them from replacing the new entry until filesafe holds the new directory's descriptor. Before it returns a pass, each form but `"."` pins the parent again from the root and looks the name up through it: a parent or leaf that is not the one it judged is `ErrRaced`. That is an observation at one moment, not a lock.

## One level per call

`EnsurePrivateDir`, `EnsureDataDir` and `CheckDataDir` do not create, inspect or vouch for the parent of `dir`. The two ensures open the parent to create, judge and sync `dir` through it, and `CheckDataDir` does not open it at all. For a path of several levels, loop over the levels yourself, outermost first, because only the caller knows which levels are its own.

The verdict holds at one point in time. It proves what was true of one directory while a handle was open on it, and the handle is closed before the call returns. A later `ReadDir`, `Remove`, `Open` or `Mkdir` through the pathname resolves every component again and reopens the window the check closed. To keep that window closed, hold the directory open as an `*os.Root` for its whole lifetime and act on the names inside it.

## Key material and data

filesafe judges every path by one rule: it refuses a wrong file and reports who else can reach the right one. Key material, such as a private key, a sealed store's key file or the folder holding a socket, differs from data, such as a media library, a cache or a store file an operator shares on purpose, only in how filesafe creates it and in a warning. Who else may reach either is the operator's call.

| Calls | Creates | Refuses | Reports |
| --- | --- | --- | --- |
| `EnsurePrivateDir`, `EnsurePrivateDirInRoot`, writes, pending files and probes under `WithMode` | owner-only where the filesystem allows | a symlink, the wrong type, a name outside the root, another owner | a `*Reach`, also logged as one warning |
| `EnsureDataDir`, `EnsureDataDirInRoot`, writes under `WithDataMode`, the lease's lock file (`Lease.Reach`) | keeping what it inherits | the same | a `*Reach` |
| `CheckDataDir`, `CheckDataDirInRoot` | nothing | the same | a `*Reach` |
| `ReachOf` | nothing | a nil file, an object that is neither a regular file nor a directory, a failed stat | a `*Reach` |

A key or credential file is opened once, judged and read in one call:

| The file | Call | A link | Owners it accepts |
| --- | --- | --- | --- |
| Named by a person in a setting, such as a mounted secret | `ReadPrivate`, or `ReadPrivateInRoot` inside a tree | followed | root, the effective user, and those of `WithOwners` |
| Written by the program itself | `ReadPrivateNoFollow`, or `ReadPrivateInRootNoFollow` | refused with `ErrSymlinkTarget` | the effective user |

```go
key, reach, err := filesafe.ReadPrivate(ctx, path, 4096)
if err != nil {
	return err
}
if reach.Anyone() {
	logger.Warn("the key file may be open to every user of this machine", "setting", "APP_KEY_FILE", "reach", reach.String())
}
```

Another owner is refused with `ErrNotOwned`. Who else can reach the file is reported and never refused. `reach.Anyone()` is true where every user of the machine can, or where that could not be ruled out. A group or a named user is somebody's choice and needs no warning.

Judge the folder itself with the directory calls above, `CheckDataDirInRoot` for a folder inside a root. To refuse a link at an ancestor too, pin the parent with `OpenParentInRoot` and open the base through the root it returns ([Pinning a name in a shared tree](confinement.md#pinning-a-name-in-a-shared-tree)). `ReadBounded` and `ReadBoundedInRoot` judge no owner.

No call returns `ErrModeTooOpen`. It and `*ModeTooOpenError` stay declared, deprecated, until the next major version.

Every form returns a nil `*Reach` when it showed that the owner alone can reach the object. Otherwise `Reach.Kind` is `ReachDir` or `ReachFile` with `Principals` naming every class that can, or `ReachUnproven` when reach could not be shown. `PrincipalNamedUser`, `PrincipalNamedGroup`, `PrincipalOwningGroup` (NFSv4 `group@`, POSIX.1e `group::`) and `PrincipalEveryone` (NFSv4 `everyone@`, POSIX.1e `other::`) are the classes a list grants. `PrincipalGroupBits` and `PrincipalOtherBits` are the mode's group and other bits, set only where no list was decoded; a decoded list is the whole answer ([What counts as access](#what-counts-as-access)), and a list that could not be read or decoded leaves the mode's classes as observed. `ReachUnproven` means a list that could not be read or decoded, a filesystem that reports modes it does not enforce (FAT, exFAT, SMB), a mode a create form set that the filesystem did not store, a filesystem query that did not answer, or a platform that reads no list, which is every platform but Linux. `Principals` then holds the classes observed, and `String` renders them as `reach unproven; observed ...`: beside a list that could not be read, the mode's group bits can be a POSIX.1e mask, which grants nothing by itself. A reach is a sample of one stat and one list read, which a chmod, chown or setfacl in between can split, and the next probe sees the change. A chmod of an object the call created that fails with EPERM, as OpenZFS with `aclmode=restricted` answers over an inherited list, counts as a mode not stored. No form refuses for a reach: the owner-only create forms log it as one warning, and the others leave it to you to raise as a warning or health condition. For health's data_reach_wide grant values, `ReachUnproven` is `unproven` whatever the classes; otherwise `PrincipalGroupBits` is `group`, `PrincipalOtherBits` is `other`, `PrincipalNamedUser` is `acl_user`, `PrincipalNamedGroup` and `PrincipalOwningGroup` are `acl_group`, and `PrincipalEveryone` is `acl_everyone`. When a reach maps to several values, health's grant is the widest of them, in the order of width health's own docs state.

`ReachOf` reports on a file or folder another user may own, such as an export folder an operator chose: the owner it leaves out is the uid on the descriptor, so an entry granting your own uid access to another user's folder counts. It refuses a nil file, an object that is neither a regular file nor a directory, and a failed stat, and it authorizes no write. On Windows it refuses every file with `ErrModeUnsupported`. It reports on the object the descriptor holds, so probe the descriptor you read or write through:

- For a folder, `root.Open(".")` of an `*os.Root`, which no link can redirect, where you established that root yourself by a confined, no-follow open that checked it is a directory. A path you checked and then passed to `os.OpenRoot` can be swapped for a link in between.
- For a file you read, the descriptor from `OpenRegularInRootNoFollow`. On Linux its open refuses a link at the last component in the kernel. Elsewhere it compares the file it opened with the one it checked ([Confinement](confinement.md)). It follows a link at an ancestor, so a rule against those is yours, enforced while the parent is resolved (`OpenParentInRoot` pins the ancestors).
- For a file you write, the descriptor held for that write.

### What counts as access

On Linux the key and data judges read the list from the open descriptor, and custody by path, trying `system.posix_acl_access`, then `system.nfs4_acl`, then `system.nfs4_acl_xdr`. OpenZFS answers the last, and a filesystem that answers none has no list, so its mode bits decide.

- A POSIX.1e named-user, named-group or `group::` entry counts when its permissions survive the mask entry, and `other::` counts unmasked. `user::` is the owner.
- An NFSv4 ALLOW entry counts unless it names `owner@`, carries inherit-only, or grants only read-attributes, read-named-attributes, read-ACL and synchronize (mask `0x00120088`). ZFS gives `group@` and `everyone@` only those bits on an object whose mode grants group and other nothing, such as a 0600 file, so that trivial list counts as no access.
- In either dialect a named-user entry for the owner's uid is the owner by another name and does not count. A reach takes the owner from the object, which every form but `ReachOf` has already required to be the expected uid, so `ReachOf` counts an entry for your own uid on another user's folder. An inherit-only entry on a folder passes to what is created inside it and grants nothing on the folder itself.
- For a data reach, a decoded list is the whole answer, and the mode's group and other bits are not counted beside it: under POSIX.1e the group bits are the mask, and OpenZFS's mode is its projection of the NFSv4 list. A mask alone grants nothing.
- DENY, AUDIT and ALARM entries grant nothing. A list holding an entry type or principal this package cannot decode, such as an NFS client's `system.nfs4_acl` with string principals, is a list that could not be decoded.

Every other platform filesafe judges modes on (macOS, the BSDs, illumos, Solaris and AIX) reads no list, since package `syscall` has no extended-attribute call there, so every reach there is `ReachUnproven` with the classes the mode shows.

### What the library creates

A key file or key folder the library creates is made owner-only where the filesystem allows, even when its parent passes on entries. On OpenZFS with `aclmode=passthrough` a `chmod` does not drop an inherited named-user entry: a file created under a folder carrying `user:1234 fd allow rwx` keeps that entry after `chmod 0600`. With `aclmode=restricted` the `chmod` is refused while such an entry is there. So a created folder from `EnsurePrivateDir` or `EnsurePrivateDirInRoot` and a `WithMode` staging file whose list holds anything beyond its mode first have their POSIX.1e lists removed and their NFSv4 list rewritten to `owner@`, `group@` and `everyone@` alone. Then the mode is set and the reach is read. A folder cleaned that way passes nothing on to the files later created in it. An access list the filesystem will not change, as OpenZFS answers EPERM to an owner who is not root, or one that cannot be read or decoded, stays as it is for the reach to report. Any other failure fails the call, and so does every failure removing a folder's POSIX.1e default list, which no reach reads.

A data folder `EnsureDataDir` or `EnsureDataDirInRoot` creates, a `WithDataMode` staging file and a lock file keep what they inherit, and a found object's list is never changed. filesafe removes no entry from such a list. The 0700 it sets on a folder it created can still change an inherited POSIX.1e mask, and OpenZFS can rewrite or discard NFSv4 entries by its `aclmode`.

## Custody

`Trust{UIDs: ...}.CheckCustody(dir, leafIsRoot)` asks a different question: can anyone but root, the effective user and the users in `Trust.UIDs` change what `dir` holds or where it leads. Use it before trusting a directory's contents, such as a directory of executables or a host link's config, where a data reach would be a refusal. It walks every directory the kernel passes through to reach `dir`, from `/`, on Linux only:

- A relative `dir` is resolved from the working directory. A symlink is followed, up to 40, and its target joins the walk; `..` is taken from the directory the walk has reached, not from the text of the path.
- Every directory must belong to root, the effective user or a `Trust.UIDs` user, and no other principal may modify it by mode or access-control list. A list that cannot be read or decoded is refused.
- A sticky ancestor others can write, such as `/tmp`, is exempt, because the sticky bit keeps others from renaming or removing what they do not own, unless its list lets another principal take its ownership or rewrite the list. A symlink in such a directory must belong to a trusted user, since its owner can repoint it. `leafIsRoot` denies `dir` itself that exemption, for a directory the caller treats as a root.

`CheckCustodyEntry(path)` judges one file or directory the same way, without its ancestors, because a directory's write permission governs adding and renaming entries, not rewriting one that exists. It refuses a symlink, since its own mode grants nothing and chmod follows it.

Every refusal matches `ErrNoCustody`. An empty path also matches `ErrEmptyPath`; every other refusal is a `*CustodyError` carrying `Kind` (a `CustodyKind`), `Depth`, the number of components below `/` of the refused directory or link, `Principal`, `ID` and, for a writer, `Mode`. It holds no path. When the `Trust` that made the check has no `UIDs` and `Principal` is `PrincipalNamedUser`, the message ends with a hint to declare that user as trusted. The hint names no Go field. A program that offers `Trust.UIDs` under its own setting name can test the same two conditions and name that setting. No group and never everyone can be declared, since a group grant reaches every current and future member.
