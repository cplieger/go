# File modes and private directories

This page explains how filesafe sets file and directory modes, how it judges key material and data by mode and access-control list, how `EnsurePrivateDir` sets up a directory only one user may enter, and how `Trust.CheckCustody` judges a directory's custody, for a developer writing credentials, configuration or backups.

None of it applies on Windows. There Go's chmod only sets or clears the read-only attribute, and access is governed by the ACL a new file inherits from its directory. `EnforceMode`, `EnsurePrivateDir`, `CheckPrivateDir`, `CheckPrivateDirInRoot`, `CheckPrivateFile`, `CheckDataDir`, `EnsureDataDir`, `CheckDataFile`, and any write or probe given a nonzero `WithMode`, `WithDataMode` or `WithMkdirMode` return `ErrModeUnsupported` before anything is created or changed. A zero mode is `ErrInvalidArgument` on every platform. A write without them creates the file with the directory's inherited ACL, and `WithMkdirAll(true)` creates missing parent directories the same way. `Trust.CheckCustody` and `Trust.CheckCustodyEntry` return `ErrCustodyUnsupported` everywhere but Linux.

## Ordinary and enforced modes

Pass `WithMode` for any file whose readers must be restricted, such as credentials, configuration and backups. The staging file is created 0600, has the access-control entries it inherited dropped, and is proven owner-only as `CheckPrivateFile` judges it before any data lands in it, so the payload is never staged in a file others can open. A staging file still refused is `ErrModeTooOpen` in `PhaseTempCreate`. The final file is set to the requested mode and proven to hold it. A filesystem that stores anything else fails the write with `ErrModeNotStored` rather than publish a file wider than asked.

Omit `WithMode` for a file in a shared tree whose permissions an operator manages through the umask or inherited ACLs, such as a media library. Such a file is created like `os.Create`, at 0666 through the umask, and is never chmod'ed, so the tree's own policy applies. Replacing an existing file without `WithMode` gives the new file those creation defaults, not the old file's mode.

Pass `WithDataMode(mode)` for a data file whose mode you want set but whose reach is the operator's call, such as a stamp or a store file in a folder the operator shares. The staging file is created at `mode`, keeps the entries it inherits, and is set to `mode` again before the rename. A stored mode that differs is not an error. `Result.Reach` reports who besides the owner can reach the published file, read from the staged file before the rename, and is nil when only the owner can. `WithMode` and `WithDataMode` replace each other, and the last one given wins.

`WithMkdirMode(mode)` creates missing parent directories and proves `mode` on each one it creates. A directory that already exists is never chmod'ed. `WithMkdirAll(true)` creates them as `os.MkdirAll` does, at 0777 through the umask, and proves nothing, for a tree whose permissions the umask or inherited ACLs manage.

## A mode argument is a request

A mode passed to `mkdir(2)` or `open(2)` is a request, not a result. The umask narrows it, and a filesystem with an inheritable ACL can widen it whatever was asked. Measured on a ZFS `nfs4acl` dataset, an inheritable `group@:rwx` entry stores 0770 for a 0700 `mkdir`. A child of a parent that is already 0700 comes back 0770 too, so a narrower parent does not cover it.

`EnforceMode(f, want)` sets the mode on the open handle and then reads the mode back from the same handle. It returns the mode the filesystem stored. A mismatch is `ErrModeNotStored`, a `*ModeNotStoredError` carrying both modes, with the stored mode returned beside the error. Both calls use the descriptor, not the pathname, so a rename in between cannot make it check one file and certify another. It works for a file or a directory, since both are an `*os.File`. It compares only the bits `chmod(2)` can set, the permission bits plus setuid, setgid and sticky.

## Private directories

`EnsurePrivateDir(dir)` sets up one directory level that only the effective user may enter. It is for a private directory inside a parent other users can write, such as a state directory under `/tmp` or a directory for an admin socket. It runs these steps:

- It calls `mkdir` at 0700 and records whether this call created the level. Every later decision turns on that, and `os.MkdirAll` cannot report it.
- It opens the result with `O_DIRECTORY|O_NOFOLLOW|O_RDONLY`. The kernel refuses a planted symlink instead of following it, which returns `ErrSymlinkTarget`, and anything that is not a directory, which returns `ErrNotDirectory`. A planted FIFO cannot stall the call.
- It reads the owner from the open handle and requires the effective uid, or returns `ErrNotOwned`. A 0700 directory owned by another user passes every mode check, and its owner can still replace it after the verdict returns. When that owner's mode refuses the open itself, the owner is read with `lstat` instead, and the error is `ErrNotOwned` wrapping the open's `EACCES`, so it matches `fs.ErrPermission` too. A parent the effective user cannot search returns an error matching only `fs.ErrPermission`.
- When this call created the directory, it runs `EnforceMode` to 0700. That repairs an ACL that widened the mode, and it is safe because no other writer has ever held that name.
- When this call created the directory and it inherited access-control entries, they are dropped, as the next section explains, so a first start passes its own check.
- When the directory already existed, its mode is left unchanged by default, and the call returns `ErrModeTooOpen` if any group or other bit is set or its access-control list grants another principal access. Repairing a directory another user made would take over their name and hand them whatever is written under it.
- Once every check has passed, it fsyncs the parent of `dir`, whether this call created `dir` or found it, because another process may have created `dir` a moment earlier and not synced it yet. Without that sync, `dir` and every file in it can vanish in a power loss. Opening the parent for the sync needs read access to it, so a parent the effective user can only traverse fails here, with an error matching `fs.ErrPermission` that a retry does not cure. The directory stays in place.

`WithRepairOwnedDir(true)` repairs a pre-existing directory's mode instead of refusing it, because the ownership check has already proved it belongs to the caller. It never removes a grant from the access-control list, which is still refused. It is not the default, because a wide mode on a directory you own can be deliberate.

```go
type PrivateDirResult struct {
	Mode     os.FileMode // the mode the filesystem stored, read back from the handle
	Created  bool        // this call created the directory
	Repaired bool        // the mode had to be corrected or inherited entries dropped
}
```

The result is meaningful only beside a nil error. A non-nil error can follow a successful `mkdir`, so the directory may exist while its ownership is unproven. Treat that as fatal rather than retrying into it, except `ErrParentNotSynced`: the parent sync failed after every check passed. The directory stays where it is, whether the call created it or found it, so a retry finds it, reports `Created` false, and syncs again.

`WithLogger` sets the logger for the one `Warn` a repair emits, since a filesystem that ignores mode requests affects every other `mkdir` in the program too. `EnsurePrivateDir` takes only these two options, so a write option passed to it does not compile, and the mode is not a parameter.

### Checking without creating

`CheckPrivateDir(dir)` reaches the same verdict on a directory that must already exist, and creates, changes and syncs nothing. It opens `dir` the same way, then requires a directory owned by the effective uid with no group or other bit set and no access-control grant to another principal. A missing `dir` matches `fs.ErrNotExist`. The refusals are `EnsurePrivateDir`'s: `ErrSymlinkTarget`, `ErrNotDirectory`, `ErrNotOwned` and `ErrModeTooOpen`, which is never repaired here. Use it where a missing or widened directory means something is wrong, such as a key directory a separate setup step created.

`CheckPrivateDirInRoot(root, name)` runs the same check on `name` inside an `*os.Root` you hold, and `"."` checks the root's own directory as it is now, so a chmod after the root was opened is seen. A root whose directory another user has since taken over returns `ErrNotOwned`. An `*os.Root` exposes no descriptor to inspect, and a directory closed to you blocks every lookup through it, so for `"."` that owner is read from the path the root was opened at, as that path resolves now: a relative path resolves against the current directory. A root whose directory has moved off that path, or whose relative path no longer reaches it, returns the bare permission error instead, and a path that now names another directory is labelled from that directory. A symlink at `name` is refused, and a name swapped for another directory during the check returns `ErrRaced`, which a retry can cure. Re-run it before each use of a long-held root.

## One level per call

`EnsurePrivateDir` and `CheckPrivateDir` do not create, inspect or vouch for the parent of `dir`. `EnsurePrivateDir` opens the parent only to sync it, and `CheckPrivateDir` does not open it at all. For a path of several levels, loop over the levels yourself, outermost first, because only the caller knows which levels are its own.

The verdict holds at one point in time. It proves what was true of one directory while a handle was open on it, and the handle is closed before the call returns. A later `ReadDir`, `Remove`, `Open` or `Mkdir` through the pathname resolves every component again and reopens the window the check closed. To keep that window closed, hold the directory open as an `*os.Root` for its whole lifetime and act on the names inside it.

## Key material and data

filesafe judges two families of paths differently. Key material, such as a private key, a sealed store's key file or the folder holding a socket, must be shown owner-only, or it is refused at start. Data, such as a media library, a cache or a store file an operator shares on purpose, is the operator's to share: filesafe refuses only a redirect and reports who else can reach it.

| Family | Calls | Refuses | Reports |
| --- | --- | --- | --- |
| Key | `CheckPrivateFile`, `CheckPrivateDir`, `CheckPrivateDirInRoot`, `EnsurePrivateDir`, writes under `WithMode` | a symlink, the wrong type, another owner, a mode bit beyond 0600 on a file or any group or other bit on a folder, an access-control grant to another principal, and a list that cannot be read or decoded | nothing |
| Data | `CheckDataDir`, `EnsureDataDir`, `CheckDataFile`, writes under `WithDataMode`, the lease's lock file | a symlink, the wrong type, another owner | a `*Reach` |

A key refusal for access is `ErrModeTooOpen`. Its `*ModeTooOpenError` carries the `Mode` read and, for an access-control grant, `Principals`, the classes the list grants: `PrincipalNamedUser`, `PrincipalNamedGroup`, `PrincipalOwningGroup` (NFSv4 `group@`, POSIX.1e `group::`) and `PrincipalEveryone` (NFSv4 `everyone@`, POSIX.1e `other::`). A list that could not be read or decoded is a `*NameError` of the same class, holding the errno.

A data form returns a nil `*Reach` when it showed that the owner alone can reach the object. Otherwise `Reach.Kind` is `ReachDir` or `ReachFile` with `Principals` naming every class that can, `PrincipalModeBits` for group or other mode bits among them, or `ReachUnproven` when reach could not be shown. `ReachUnproven` means a list that could not be read or decoded, a filesystem that reports modes it does not enforce (FAT, exFAT, SMB), a 0700 or a `WithDataMode` mode the filesystem did not store, or a filesystem query that did not answer, and `Principals` then holds the classes that could be shown. A chmod of a data object the call created that fails with EPERM, as OpenZFS with `aclmode=restricted` answers over an inherited list, counts as a mode not stored. Raise a reach as a warning or health condition; a data form never refuses for it.

### What counts as access

On Linux the key and data judges read the list from the open descriptor, and custody by path, trying `system.posix_acl_access`, then `system.nfs4_acl`, then `system.nfs4_acl_xdr`. OpenZFS answers the last, and a filesystem that answers none has no list, so its mode bits decide.

- A POSIX.1e named-user, named-group or `group::` entry counts when its permissions survive the mask entry, and `other::` counts unmasked.
- An NFSv4 ALLOW entry counts unless it names `owner@` or a user equal to the effective uid, carries inherit-only, or grants only read-attributes, read-named-attributes, read-ACL and synchronize (mask `0x00120088`). ZFS gives `group@` and `everyone@` exactly those bits on every new file, so its trivial list counts as no access. An inherit-only entry on a folder passes to what is created inside it and grants nothing on the folder itself.
- DENY, AUDIT and ALARM entries grant nothing. A list holding an entry type or principal this package cannot decode, such as an NFS client's `system.nfs4_acl` with string principals, is a list that could not be decoded.

macOS and the BSDs read no list, since package `syscall` has no extended-attribute call there, so mode bits alone decide.

### What the library creates

A key file or key folder the library creates is made owner-only even when its parent passes on entries. On OpenZFS with `aclmode=passthrough` a `chmod` does not drop an inherited named-user entry: a file created under a folder carrying `user:1234 fd allow rwx` keeps that entry after `chmod 0600`. With `aclmode=restricted` the `chmod` is refused while such an entry is there. So a created folder from `EnsurePrivateDir` and a `WithMode` staging file whose list holds anything beyond its mode first have their POSIX.1e lists removed and their NFSv4 list rewritten to `owner@`, `group@` and `everyone@` alone. Then the mode is set and the judge runs. A folder cleaned that way passes nothing on to the files later created in it.

A data folder `EnsureDataDir` creates, a `WithDataMode` staging file and a lock file keep what they inherit, and a found object's list is never changed.

## Custody

`Trust{UIDs: ...}.CheckCustody(dir, leafIsRoot)` asks a different question: can anyone but root, the effective user and the users in `Trust.UIDs` change what `dir` holds or where it leads. Use it before trusting a directory's contents, such as a directory of executables or a host link's config, where a data reach would be a refusal. It walks every directory the kernel passes through to reach `dir`, from `/`, on Linux only:

- A relative `dir` is resolved from the working directory. A symlink is followed, up to 40, and its target joins the walk; `..` is taken from the directory the walk has reached, not from the text of the path.
- Every directory must belong to root, the effective user or a `Trust.UIDs` user, and no other principal may modify it by mode or access-control list. A list that cannot be read or decoded is refused.
- A sticky ancestor others can write, such as `/tmp`, is exempt, because the sticky bit keeps others from renaming or removing what they do not own, unless its list lets another principal take its ownership or rewrite the list. A symlink in such a directory must belong to a trusted user, since its owner can repoint it. `leafIsRoot` denies `dir` itself that exemption, for a directory the caller treats as a root.

`CheckCustodyEntry(path)` judges one file or directory the same way, without its ancestors, because a directory's write permission governs adding and renaming entries, not rewriting one that exists. It refuses a symlink, since its own mode grants nothing and chmod follows it.

Every refusal matches `ErrNoCustody`. An empty path also matches `ErrEmptyPath`; every other refusal is a `*CustodyError` carrying `Kind` (a `CustodyKind`), `Depth`, the number of components below `/` of the refused directory or link, `Principal`, `ID` and, for a writer, `Mode`. It holds no path. When the `Trust` that made the check has no `UIDs` and `Principal` is `PrincipalNamedUser`, the message ends with a hint to declare that user as trusted. The hint names no Go field. A program that offers `Trust.UIDs` under its own setting name can test the same two conditions and name that setting. No group and never everyone can be declared, since a group grant reaches every current and future member.
