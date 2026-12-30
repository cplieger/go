# Confinement, symlinks and special files

This page explains how filesafe keeps reads, writes and removals inside a directory tree, and what it does with symlinks and special files. It is for a developer working in a directory that other users or processes can also write to.

## Writing inside a directory tree

Every write runs through an `*os.Root`. The `*InRoot` functions use the root you pass, and the absolute-path functions open the target's parent directory as a root and write through it. A symlink or `..` component in a name passed to an `*InRoot` function cannot reach outside the root's tree.

A write resolves the target's parent directory once, at its start, and runs every later step through that one handle: the check of the target, the temp file's create, the rename, the directory sync and the removal of a temp it gives up on. A `PendingFile` keeps the same handle until `Commit` or `Cleanup`, and a probe does the same in the directory it tests. So a writer that renames or swaps an ancestor directory while the write runs cannot move any of those steps to another directory. The write finishes in the directory it started in, as if the ancestor had been renamed right after it.

Under `WithMkdirMode` or `WithMkdirAll` the write looks up the deepest directory that already exists, opens it once, and creates each missing level through the handle on that level's parent. It then opens the new level and compares it with what an `lstat` read right after its own `mkdir`, so a level replaced after that read is `ErrRaced`. Under `WithMkdirMode` the new level must also be empty before its mode is set. One that already holds entries is used unchanged when it belongs to your user and has the mode you asked for, so concurrent writers that create the same directory all succeed. With any other mode or owner it is `ErrRaced` too. `WithMkdirAll` sets no mode, so it uses a non-empty level as found.

A level whose mode or open is refused is removed again through the same parent handle, and only while it is still that directory. On Unix that removal needs no new file descriptor, so it also runs when the process has none left. On Windows it goes through the same parent handle, but `os.Root` opens handles for its lookup and removal there. Only a writer of that same parent can still swap the level in the instant between the compare and the removal, and on Linux the removal is directory-only.

`ReadBoundedInRoot` is the read-side counterpart. It reads only a regular file, and its open does not block. A FIFO planted in the tree is refused with `ErrNotRegular` instead of stalling the caller. You keep ownership of the root and close it yourself.

## The path check is not containment

The package-level path check does not confine anything. `filepath.Clean` normalizes any `..` in an absolute path rather than rejecting it, so `ErrUnsafePath` only guards against a non-absolute or NUL-holding path.

To confine writes to a tree, use `WriteFileInRoot` or `WriteReaderInRoot`. To confine reads, use `ReadBoundedInRoot`. You can also open the file through an `*os.Root` and pass that handle to `ReadBoundedFile`, which applies the same size and context limits but does not refuse a file that is not regular.

## Symlinks and special files on write

Every write refuses a target path that is currently a symlink, returning `ErrSymlinkTarget`, and there is no option to allow it. `os.Rename` replaces the symlink itself rather than the file it points to, which is rarely what the caller wants and can lose data. When the link's target is a path you already trust, resolve it with `filepath.EvalSymlinks` and write to the resolved path.

Writes also refuse a target occupied by anything else that is not a regular file, returning `ErrNotRegular`. `rename(2)` overwrites any non-directory, so without the check a write could replace a FIFO, a socket or a device node this package never created. An existing regular file is still overwritten, which is the point of the package.

The check reads the target before the rename, because `rename(2)` has no mode that replaces only a regular file. It refuses the states that are there to be found. It does not win a race against a writer that swaps the target in between.

On Windows a symlink at the target is refused with `ErrSymlinkTarget` too. A junction, a cloud-sync placeholder or any other reparse point is not a regular file there, so it is refused with `ErrNotRegular`. A target with the read-only attribute is refused with an error matching `fs.ErrPermission`, because a replace can never overwrite it.

## Symlinks on read

`ReadBounded` follows symlinks. Use `ReadBoundedInRoot` to confine the lookup to the directory tree you opened. For a key or credential file, see [Key material and data](file-modes.md#key-material-and-data).

Three openers return the open descriptor together with the `FileInfo` of that same descriptor. A caller streaming the file through a decoder or decryptor needs the descriptor. A caller caching the file needs the `FileInfo` the bytes came from to record a [`FileIdentity`](reload-staleness.md).

- `OpenRegularInRoot(root, name)` opens the name through the root, read-only and non-blocking, and reads the mode from the open handle rather than the pathname. It refuses a directory, FIFO, device node or socket with `ErrNotRegular`. It resolves an in-root symlink at the final component.
- `OpenRegularInRootNoFollow(root, name)` refuses a symlink at the final component with `ErrSymlinkTarget`. It opens the name's parent once through the root, in-root symlinked ancestors resolving, and runs its `lstat`, its open and any refusal's second look in that one parent, so an ancestor moved meanwhile moves no step. The `lstat` is the refusal, and the descriptor is checked against its result, so a name repointed in between returns `ErrRaced`. A descriptor that is not a regular file returns `ErrRaced` too. Identity alone cannot catch that one, because `os.SameFile` compares device and inode only. On Linux the final component is also opened with `openat(2)` and `O_NOFOLLOW` on its parent's descriptor, so the kernel refuses a link planted after the check. That parent descriptor carries no read access of its own, so a directory whose mode grants search but not read still serves the open. On macOS and the BSDs the parent is opened for reading, so it needs read permission, and a link planted after the check is followed inside that parent where it resolves to the file the check saw, and the descriptor holds that file.
- `OpenRegularNoFollow(path)` takes a full path into a directory you trust. `O_NOFOLLOW` makes the kernel refuse a symlink at the final component with `ErrSymlinkTarget`, which no check-then-open sequence can do without a race. On Windows `FILE_FLAG_OPEN_REPARSE_POINT` opens the link itself instead of its target, and the mode of that open handle decides: a symlink is `ErrSymlinkTarget`, a junction is `ErrNotRegular`. The path itself must pass `ValidatePath`.

On Windows every one of these handles, and the one `ReadBounded` opens, shares delete access, so holding one open never blocks a filesafe write of the same file.

One permission limit applies to every `*InRoot` call, not only these three. `os.Root` opens each path component above the last one read-only, so a name whose ancestor grants search but not read is refused with `fs.ErrPermission` before this package sees it. Keep a name's ancestors readable by the process, or open a root at the directory that holds the name. On Linux the rooted directory check `CheckDataDirInRoot` needs only search on the name's own parent, as `CheckDataDir` does. `OpenDataDirInRoot` and `OpenPrivateDirInRoot` read that parent to sync it, and elsewhere all of them open it read-only. The absolute-path functions open the directory they work in the same way: a write or probe its target's parent, `OpenRootNoFollow`, `OpenDataDir` and `OpenPrivateDir` the parent of `dir`, a lease the lock file's directory and `CleanupStaleTemps` the swept directory. Each needs read access there.

You own the returned file and close it. None of the three pins the ancestor directories of the name. `OpenParentInRoot` does that.

## Pinning a name in a shared tree

An `*os.Root` confines a path but does not pin it. A root follows a symlink component that stays inside its tree. So a name of several components that is checked and then acted on can address two different files. That happens when an ancestor directory is swapped for a symlink in between.

Confinement still holds and nothing outside the root is reachable, but the operation can land somewhere inside the tree the caller never inspected. The functions below close that gap for a tree others can write to. Examples are a Docker volume mounted into several containers and a shared NFS export.

`OpenParentInRoot(root, name)` opens the parent directory of `name` as its own root, pinned. It checks every component with `Lstat`, refuses a symlink rather than following it, and requires a real directory. It opens each as a root and confirms it with `os.SameFile` against the directory it inspected, so a component replaced mid-open is refused too. Naming only the returned base through the returned parent then removes every ancestor from the operation's path.

The returned root is always a fresh handle you close. For a name directly under the root, it is a second handle on the root's own directory. So the close is unconditional and never closes your root. A vanished component matches `fs.ErrNotExist`, which is the harmless case of a racing deletion. One that vanishes while it is being opened matches `ErrRaced` too. A refused component does not.

`RemoveFileInRoot(root, name)` applies that descent to an unlink. It removes only a regular file. A directory, symlink, device node, socket or FIFO at the name is refused with `ErrNotRegular` and left as found. A missing file is reported as `fs.ErrNotExist` rather than swallowed, because whether an already-gone name counts as success is the caller's call.

POSIX has no unlink that applies only to the object a check saw, so one window stays: between the final `Lstat` and the unlink, a writer of the pinned parent itself can replace the entry at the base name. That writer could remove the entry on its own, so the window gives it nothing it lacked. Both sweeps have the same window for each temp they remove.

`AcquireLease` and its three siblings open the lock file's directory once by its path and work through it the same way. `AcquireLeaseInRoot` and its three siblings, which run on Linux only, take a lease through a root you opened. The lock file they create and lock belongs to the parent directory the attempt resolves once and pins, whatever an ancestor symlink does afterwards, and its own name is opened there with `openat(2)` and `O_NOFOLLOW`, so the kernel refuses a symlink there. For a guarantee that spans a read and a later write, pin the data file's parent with `OpenParentInRoot` and run the lease, the check, the read and the write on base names through it. [Leases](leases.md) has that sequence and the platforms these four forms refuse.

## Walking a shared tree

`WalkDirInRoot(ctx, root, fn)` walks a confined tree and never descends into a symlinked directory. It reports root-relative, slash-separated paths on every OS, as `fs.WalkDir` does. It reads each directory in batches of 256 entries rather than one full sorted listing. A large or hostile directory is never held in memory before the callback can refuse it. It keeps one directory handle open at a time and opens each one with `O_DIRECTORY`, by its path from the root after its parent's handle is closed. So a writer of a directory inside the tree can move another real directory into a listed name, and the walk then reports that directory's entries under the listed path. A named pipe planted where a directory was is refused instead of blocking the walk. Windows filesystems hold no named pipes, so there each opened handle is checked to be a directory instead.

The callback is an `fs.WalkDirFunc`, called the way `fs.WalkDir` calls one. The root comes first as `"."`, then each entry in pre-order. A directory that cannot be opened or finished is reported in a second call for its own path, with its `DirEntry` and the error, as `fs.WalkDir` does. Only a root that cannot be stat'ed is reported with a nil `DirEntry`. `fs.SkipDir` and `fs.SkipAll` work as in `fs.WalkDir`.

Two differences are deliberate. Entries arrive in directory order, sorted only within a batch. A directory's own entries are all visited before the walk descends into its subdirectories.

The walk stops between batches once `ctx` is done. A caller that wants to stop after any single entry checks `ctx` in the callback. To walk a subtree, pass `root.OpenRoot(sub)`.

`CleanupStaleTempsInRoot` is built on both functions. It lists the tree through `WalkDirInRoot` and unlinks each candidate through a pinned parent. An ancestor swapped for a symlink cannot redirect a removal at another file inside the tree. A real directory moved into a listed name is pinned as found, so under `WithRecursive` the sweep can remove the aged temps of the package's shape in it, inside the tree. `CleanupStaleTemps` runs this sweep on the directory it opens once. [Orphaned temp files](temp-files.md) describes the sweep.
