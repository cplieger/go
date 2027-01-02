# Choosing a function

This page maps each job to the filesafe call that does it and lists every option, for a developer deciding which function to reach for. Signatures and full contracts are on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/core/filesafe).

## Which function to call

| Job | Call |
| --- | --- |
| Replace a file with bytes you hold | `WriteFile` |
| Replace a file from an `io.Reader` | `WriteReader` |
| Write a file piece by piece, then publish it | `NewPendingFile`, then `Commit` or `Cleanup` |
| Do any of the three inside one directory tree, so no name can leave it | `WriteFileInRoot`, `WriteReaderInRoot`, `NewPendingFileInRoot` |
| Move a file or a folder to a name that must be free | `RenameNoReplace`, or `RenameNoReplaceInRoot` inside a tree |
| Put a file you cannot read out of the way and keep it | `MoveAside`, or `MoveAsideInRoot` inside a tree |
| Read a whole file under a size cap | `ReadBounded`, or `ReadBoundedInRoot` inside a tree |
| Read a file you opened yourself, an `*os.File` or one of any `fs.FS`, under a size cap | `ReadBoundedFile` |
| Read a key or credential file a setting names | `ReadPrivate`, or `ReadPrivateInRoot` inside a tree ([Key material and data](file-modes.md#key-material-and-data)) |
| Read a private file the program wrote itself | `ReadPrivateNoFollow`, or `ReadPrivateInRootNoFollow` inside a tree |
| Open a regular file and keep its descriptor and `FileInfo` | `OpenRegularInRoot`, `OpenRegularInRootNoFollow` to refuse a symlink, `OpenRegular` and `OpenRegularNoFollow` for a full path |
| Walk a tree that other writers can modify | `WalkDirInRoot` |
| Remove a file in such a tree | `RemoveFileInRoot` |
| Act twice on one name and know it is the same file both times | `OpenParentInRoot` |
| Set a mode and prove the filesystem stored it (not on Windows) | `EnforceMode` |
| Make or find a folder for keys or data, judge it and work in that very folder | `OpenPrivateDir`, `OpenDataDir`, or their `*InRoot` forms inside a tree ([A folder handed back open](file-modes.md#a-folder-handed-back-open)) |
| Open a folder that somebody else provides, such as an export folder, and refuse a link at its name | `OpenRootNoFollow` ([A folder you were given](file-modes.md#a-folder-you-were-given)) |
| Check a key or data file you opened and report who else can reach it, by mode and access-control list, never refusing for that (not on Windows) | `CheckDataFile` |
| Check a key or data directory the same way, creating nothing (not on Windows) | `CheckDataDir`, or `CheckDataDirInRoot` inside a tree |
| Report who besides its owner can reach a file or folder you hold open, whoever owns it, refusing for neither (not on Windows) | `ReachOf` |
| Refuse a directory another user could modify or redirect, ancestors and symlinks included (Linux only) | `Trust.CheckCustody` |
| Refuse a file or directory another user could modify (Linux only) | `Trust.CheckCustodyEntry` |
| Let one process at a time work on a file (not on Windows, Solaris or AIX) | `AcquireLease`, or `TryLease` to give up at once |
| Let many readers in while no writer holds the file (not on Windows, Solaris or AIX) | `AcquireSharedLease`, or `TrySharedLease` to give up at once |
| Hold any of those four on a directory you pinned with `os.OpenRoot` (Linux only) | `AcquireLeaseInRoot`, `TryLeaseInRoot`, `AcquireSharedLeaseInRoot`, `TrySharedLeaseInRoot` |
| Report who besides its owner can reach the lock file a lease holds, read again at each call (not on Windows, Solaris or AIX) | `Lease.Reach` |
| Check that a directory takes writes before relying on it | `ProbeWritable`, `ProbeWritableInRoot` |
| Do that on a disk that may hang, such as a network share | a `Prober` |
| Reclaim temp files left by a crash | `CleanupStaleTemps`, `CleanupStaleTempsInRoot` |
| Flush a directory you filled through another library, so its new names survive a crash | `SyncDir`, or `SyncDirInRoot` inside a tree |
| Name your own file so the sweeps reclaim it | `TempName`, `IsPackageTemp` |
| Tell whether a cached file changed on disk | `Identify`, then `FileIdentity.Matches` |
| Accept or refuse a configured path before writing to it | `ValidatePath` |
| Say which path, name or component a filesafe error refused | `FailedName`, or `errors.As` for `*NameError` and the other typed errors |

Every write returns `(Result, error)`. [Durability and errors](durability.md) explains both values.

## Moving without replacing

`rename(2)` replaces a file at the new name. A look at the name before it does not help: another program can take it in between. `RenameNoReplace(from, to)` asks the kernel for a rename that refuses a taken name, and the error then matches `fs.ErrExist`. Both files stay as they were.

NFS and some other filesystems have no such rename, and on an SMB share Linux only looks first. A regular file is then moved by a hard link and the removal of its old name, since a hard link refuses a taken name as well. A folder, a symlink, or any file where there are no hard links either, is `ErrNoReplaceUnsupported`, and nothing was moved.

By a link the file is never lost, but it can be left under both names: after a crash in between, or when the old name could not be removed. That error does not match `fs.ErrExist`. An NFS server whose answer was lost can also say that the name is taken although it made the link. The old name has to be yours alone meanwhile, as a staging file or your own state file is: a file that another program saves there in the instant before the removal would go with it.

`MoveAside(path)` is for a file your program cannot read, such as a damaged state file. It keeps the file and frees its name for a new one:

```go
aside, err := filesafe.MoveAside(statePath) // state.json.unreadable-20261231T031500Z
if err != nil {
	return err // the damaged file is still at statePath: write nothing there
}
slog.Error("state.file.unreadable", "path", statePath, "kept_as", aside, "detail", "The app begins with an empty state. The old file is kept.")
```

The name has the time in UTC. Five files of one name are kept, and none is ever deleted. Call it while you hold the [lease](leases.md) of the state: on a network share, a second start could otherwise take away the fresh file of the first. With five of them there the error matches `fs.ErrExist`, and the file stays where it is, so the next write to its name would replace it. Do not go on then. So a program that fails at every start does not fill the disk, and the first damaged file, often the one with the most in it, is never lost.

Do not count on a flush. Call `Sync` on a file you have just written before you move it, and `SyncDir` on the folders afterwards where a crash must not undo the move. A `WriteFile` to the freed name flushes its folder anyway.

## Streaming from a reader

`WriteReader` copies an `io.Reader` into the temp file. When the reader implements `io.WriterTo`, the copy uses it, so cancellation is checked per chunk or after a single copy. The context is still checked at the sync and rename, so a cancelled write leaves no partial target.

## Writing incrementally

`NewPendingFile` opens a temp file in the target's directory. `PendingFile` embeds `*os.File`, so `io.Writer`, `io.ReaderFrom` and `fmt.Fprintf` all work on it. `Name()` reports the temp's path, so another tool can inspect the staged file before it is published, but opening that name resolves the path again: the temp stays in the directory `NewPendingFile` opened, so after a directory on the path was moved, or a link on it changed, the name can reach another entry or nothing. `Write`, `WriteString`, `ReadFrom`, `Truncate`, `Close` and `Cleanup` are `PendingFile`'s own and return filesafe's errors, with no path in the message. Every other method, such as `WriteAt`, `Seek`, `Stat`, `Sync` or `Chmod`, is the embedded `*os.File`'s, and its error is the standard library's `*fs.PathError`, which names the temp's path.

`Commit` runs the same sync and rename as `WriteFile`. Calling it again returns the first result. After `Cleanup` it returns `ErrAborted`. `Cleanup` closes and removes the temp, does nothing after `Commit`, and is safe to `defer` right after `NewPendingFile`. `Close` aborts an uncommitted write as `Cleanup` does, so a deferred `Close` is safe too. `File.Close` closes only the descriptor and makes `Commit` fail.

A `WithMaxBytes` cap is enforced as you write. `BytesWritten()` reports the count, `Truncate` re-syncs it, and a call that would cross the cap is rejected whole. `Commit` checks the cap again against the staged file's real size. Bytes written outside that stream, through `WriteAt`, `Write` after `Seek` or a reopen of the temp by path, cannot publish an over-cap file either.

`NewPendingFileInRoot` runs the temp, the rename and the sync after it through your `*os.Root`, which you keep open until `Commit` or `Cleanup`. A `PendingFile` is not safe for concurrent use, so keep each one on one goroutine.

## Updating a file one process at a time

A lease guards a file, and holds no data itself. Take it on a lock file named after the data file, read the data file with `ReadBounded`, and replace it with `WriteFile` before you release the lease. Never write the lock file, which a power loss could leave torn, and never remove it. [Leases](leases.md) explains the lock file's rules and where a lease holds.

```go
lease, err := filesafe.AcquireLease(ctx, statePath+".lock")
if err != nil {
	return err
}
defer lease.Close()

data, err := filesafe.ReadBounded(ctx, statePath, 1<<20)
if err != nil && !errors.Is(err, fs.ErrNotExist) {
	return err
}
_, err = filesafe.WriteFile(ctx, statePath, update(data), filesafe.WithMode(0o600))
return err
```

## Checking a path before writing

`ValidatePath` applies the path rule that `WriteFile`, `WriteReader`, `NewPendingFile` and `ReadBounded` apply. Use it to accept or refuse a path before the first write, such as a config value read at startup, a CLI flag or a request field.

It returns nil for an acceptable path. Otherwise it returns the error the write would return, `ErrEmptyPath`, or `ErrUnsafePath` for an embedded NUL byte or a path that is not absolute once cleaned. It calls the same validator the writes use, so its answer and a later write's answer cannot disagree.

`filepath.IsAbs` is a different rule. It accepts `"/tmp/a\x00b"`, which every write here refuses. `ValidatePath` reads nothing on the filesystem, so the path need not exist and nil does not promise a write will succeed. [`ProbeWritable`](temp-files.md#probing-a-directory) answers that by writing. An absolute path is not confined to any tree either, as [Confinement](confinement.md#the-path-check-is-not-containment) explains.

## Reading what a refusal was about

No filesafe message holds the path, the root-relative name or the path component it refused. `FailedName(err)` names it, and reports whether the error holds one. It reads `*NameError`, `*WriteError` and the four typed refusals alike.

`errors.As` for the type you want gives the same name plus that check's own diagnostic, such as the mode it read or both uids it compared. The cause stays in the chain either way, so `errors.Is(err, fs.ErrPermission)` and `errors.As(err, &errno)` still answer. [Durability and errors](durability.md#errors) lists every type and its fields.

## Options

Writes and probes take `WriteOption` values, and sweeps take `SweepOption` values. `SyncDir` and `SyncDirInRoot` take `SyncDirOption`, which is `Option`. `WithLogger` is an `Option`, so every one of these calls accepts it, and it is the only option the two `SyncDir` forms take. An option passed to a call it does not configure does not compile. A probe does what a write does, so give it the options of the write it stands in for.

| Option | Applies to | Effect |
| --- | --- | --- |
| `WithMode(mode)` | writes, probes | Stages the file owner-only where the filesystem allows, with its inherited access-control entries dropped, sets `mode` on the final file, reports its reach in `Result.Reach` and logs a reach that is not nil as one warning. The last call wins. A zero `mode` fails with `ErrInvalidArgument` on every platform. On Windows a nonzero `mode` fails with `ErrModeUnsupported` |
| `WithDataMode(mode)` | writes, probes | Creates the staging file at `mode`, keeps the access-control entries it inherits, sets `mode` again before the rename and reports the published file's reach in `Result.Reach`. A mode the filesystem did not store is not an error; the reach then says `ReachUnproven`. It and `WithMode` replace each other; the last call wins. A zero `mode` fails with `ErrInvalidArgument` on every platform. On Windows a nonzero `mode` fails with `ErrModeUnsupported` |
| `WithExpected(seen)` | writes | Replaces only the file you have seen: `seen` is from the open file you read or from an `Lstat` of the name, or nil for nothing there. The write looks again directly before its rename. Another file at the name, or the same one with something written to it since, stays, and the write answers `ErrRaced`. Use it where a person can put a file there that must not be lost. Nothing locks the name between that look and the rename. With nil the name is given by a hard link, which refuses a taken name in one step, where the filesystem has them |
| `WithMkdirMode(mode)` | writes, probes | Creates missing parent directories at `mode`, proven on each, and syncs each one's parent. Without it or `WithMkdirAll(true)` a missing parent is an error. A zero `mode` fails with `ErrInvalidArgument` on every platform. On Windows a nonzero `mode` fails with `ErrModeUnsupported` |
| `WithMkdirAll(create)` | writes, probes | `true` creates missing parent directories as `os.MkdirAll` does, at 0777 through the umask, and syncs each one's parent where the platform syncs directories. It sets and checks no mode, so it works on Windows too. `false` creates nothing. It and `WithMkdirMode` replace each other; the last call wins |
| `WithMaxBytes(n)` | writes, probes | Caps staged content at `n` bytes, checked while staging and before the rename. Over-cap writes match `ErrFileTooLarge`. `n <= 0` means no cap. A probe stages one byte, so no cap refuses it |
| `WithLogger(l)` | every call that takes options | The `*slog.Logger` for diagnostics. A nil logger, like none, uses `slog.Default()` |
| `WithRecursive(recursive)` | stale-temp sweeps | `true` descends into subdirectories. The default sweeps one directory |

Without `WithMode`, the file is created like `os.Create`, at 0666 through the umask and inherited ACLs, and its mode is never checked. [File modes and private directories](file-modes.md) explains when to pass it. On Windows the file takes the ACL it inherits from its directory.
