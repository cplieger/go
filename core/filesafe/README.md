# filesafe

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/core/filesafe.svg)](https://pkg.go.dev/github.com/cplieger/go/core/filesafe) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=core%2Fgo.mod)](https://github.com/cplieger/go/blob/main/core/go.mod)

filesafe writes files from Go so that a crash or a power loss leaves the complete old content or the complete new content, never a partial file.

It replaces the temp file, fsync and rename sequence you would otherwise write around `os.WriteFile`. It runs on Linux, containers included, and supports Linux only. It uses only the standard library at run time and is licensed under Apache-2.0.

## Why use it

filesafe is built for Go services that keep state, configuration or credentials on disk and must not lose them to a crash.

- Every write syncs the file and, on Unix, the directory it publishes into, and `Result.Durable` reports whether every sync succeeded: a nil error with `Durable` false means the data is published but may not survive a power loss.
- A nil error means the new data is at its name in the directory the write opened at its start, which is the path unless a directory on it moved during the call. An error before the rename means this write did not publish. An error from the rename itself leaves publication unknown, so a caller that must know reads the path back. A failure inside the write is a `*WriteError` naming the step, a cancelled copy and an over-cap streamed chunk included. A bad argument, a symlink at the target or over-cap data handed to `WriteFile` refuses before the temp file exists, as a `*NameError` or a plain error matching its sentinel. Two failures after staging carry no `*WriteError` either, a `PendingFile.Commit` whose context is already done and a file staged through the pending file's own descriptor that the `WithMaxBytes` check finds over cap.
- `WithMode` stages a key owner-only where the filesystem allows, drops the access-control entries it inherited, and reports who else can reach the published file, by mode bits and by POSIX.1e or NFSv4 access-control list, as a `*Reach` it also logs as a warning.
- Every check refuses only a wrong file, such as a symlink or another user's folder, and reports who else can reach the right one as a `*Reach`. Who may reach a key or a data folder is the operator's call.
- `Trust.CheckCustody` refuses a directory that another user could modify, or that any ancestor or symlink on the way to it lets another user redirect. It runs on Linux only.
- `RenameNoReplace` and `MoveAside` move a file without ever replacing another, also on a network share, where a check before a plain rename could overwrite the file you wanted to save.
- The `*InRoot` functions run through an `*os.Root`, so a symlink or `..` in a name cannot leave the directory tree.
- Writes refuse a symlink, FIFO, socket or device node at the target path.
- `CauseOf` names the reason of a failure in one word, such as `full` or `read_only`, with a sentence for a person, so that every program says the same of the same full disk.
- A lease lets one process at a time update a file, on a local filesystem, NFS or SMB (see [Leases](docs/leases.md) for the mount options), and frees itself when its holder exits.

Consider [google/renameio](https://github.com/google/renameio) if you also need to replace a symbolic link atomically.

## Install

```sh
go get github.com/cplieger/go/core@latest
```

## Usage

```go
package main

import (
	"context"
	"log"
	"os"

	"github.com/cplieger/go/core/filesafe"
)

func main() {
	ctx := context.Background()

	// Replace a file. Result.Durable reports whether the new content
	// survives a power loss.
	res, err := filesafe.WriteFile(ctx, "/var/lib/myapp/state.json", []byte(`{"ok":true}`))
	if err != nil {
		log.Fatal(err)
	}
	if !res.Durable {
		log.Print("state.json is written but not yet durable")
	}

	// A credential: staged owner-only, published at 0600, its reach reported.
	_, err = filesafe.WriteFile(ctx, "/var/lib/myapp/token", []byte("secret"),
		filesafe.WithMode(0o600))
	if err != nil {
		log.Fatal(err)
	}

	// Confined to one tree: a symlink or ".." in the name cannot leave it.
	root, err := os.OpenRoot("/var/lib/myapp")
	if err != nil {
		log.Fatal(err)
	}
	defer root.Close()
	_, err = filesafe.WriteFileInRoot(ctx, root, "cache/index.json", []byte("[]"),
		filesafe.WithMkdirMode(0o750))
	if err != nil {
		log.Fatal(err)
	}

	// Read it back under a 1 MiB cap.
	data, err := filesafe.ReadBoundedInRoot(ctx, root, "cache/index.json", 1<<20)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("read %d bytes", len(data))
}
```

To stream content, use `WriteReader`. To write a file piece by piece, call `NewPendingFile`, write to it, then `Commit` to publish it or `Cleanup` to abort. The 28 runnable examples on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/core/filesafe#pkg-examples) cover writes, reads, sweeps, probes, private directories, data directories, custody and leases, and `go test` runs them.

## API

- Writes: `WriteFile`, `WriteReader`, `NewPendingFile` and their `*InRoot` forms.
- Reads: `ReadBounded`, `ReadBoundedFile`, `ReadBoundedInRoot`, `OpenRegular`, `OpenRegularNoFollow`, `OpenRegularInRoot`, `OpenRegularInRootNoFollow`. For keys and credentials `ReadPrivate`, `ReadPrivateInRoot`, `ReadPrivateNoFollow` and `ReadPrivateInRootNoFollow`, with `WithOwners` and `WithAnyOwner`: see [Key material and data](docs/file-modes.md#key-material-and-data).
- Moves that replace nothing: `RenameNoReplace` and `MoveAside` with their `*InRoot` forms, and `ErrNoReplaceUnsupported`.
- Shared directory trees: `WalkDirInRoot`, `OpenParentInRoot`, `RemoveFileInRoot`.
- Directory durability: `SyncDir`, `SyncDirInRoot`, for a name this package did not publish.
- A folder that somebody else provides, opened with no link followed at its name: `OpenRootNoFollow`, see [A folder you were given](docs/file-modes.md#a-folder-you-were-given).
- Folders of your own, made or found, judged and handed back open: `OpenPrivateDir`, `OpenDataDir` and their `*InRoot` forms: see [A folder handed back open](docs/file-modes.md#a-folder-handed-back-open).
- Modes: `EnforceMode`.
- Keys and data: `CheckDataDir`, `CheckDataDirInRoot` and `CheckDataFile`, and `ReachOf` for a file or folder another user may own, which return a `*Reach` with its `ReachKind` and `PrincipalClass`.
- Custody: `Trust` with `CheckCustody` and `CheckCustodyEntry`, refusing with a `*CustodyError` (its `CustodyKind`) that matches `ErrNoCustody`.
- Leases: `AcquireLease`, `TryLease`, `AcquireSharedLease`, `TrySharedLease`, their `*InRoot` forms for a directory you pinned yourself, and `Lease` with `Close`, `Covers` and `Reach`.
- Temp files and checks: `CleanupStaleTemps`, `CleanupStaleTempsInRoot`, `TempName`, `IsPackageTemp`, `ProbeWritable`, `ProbeWritableInRoot`, `Prober` with `ErrProbeBusy` for a disk that may hang, `ValidatePath`, and `Identify` with `FileIdentity`.
- Options: `WithMode`, `WithDataMode`, `WithExpected`, `WithMkdirMode`, `WithMkdirAll` and `WithMaxBytes` for writes and probes (`WriteOption`), `WithRecursive` for sweeps (`SweepOption`), and `WithLogger`, which all of them take (`Option`). `SyncDir` and `SyncDirInRoot` take that same `Option` under the name `SyncDirOption`, so `WithLogger` is the only option they accept.
- Results and errors: `Result`, whose `Reach` reports a `WithMode` or `WithDataMode` write's reach, `SweepResult`, `ProbeResult` with its `ProbePhase` and `Reach`, `SyncDirResult`, sentinel values for `errors.Is`, `ErrInvalidArgument`, `ErrFileBusy` and `ErrModeUnsupported` among them, and `*WriteError` with its `WritePhase` for `errors.As`, beside the typed refusals carrying what each check read: `*NameError`, `*NotRegularError`, `*NotDirectoryError`, `*NotOwnedError`, `*ModeNotStoredError` and `*FileTooLargeError`.
- The cause in a word: `CauseOf`, which answers a `Cause` with `String` for a log field and `Describe` for a person.
- The refused name: `FailedName`, which reads it from any of those errors in one call. No message holds a path, a root-relative name or a path component, and none holds the wrapped operating-system error's own text. Each error returns the name from its `Name` method, `json.Marshal` and `%#v` of it hold neither the name nor the cause, and the cause stays in the chain for `errors.Is`, reduced as `ReduceOSError` reduces it wherever the failing operation named a path filesafe derived, such as a temp, a parent or a lock file, so `errors.As` reaches a `*fs.PathError` only about the path you passed. An error your own reader returns to `WriteReader` stays as it was ([Durability and errors](docs/durability.md#errors)). The rule covers the errors filesafe returns, not those of the handles it gives you: the `*os.File` from `OpenRegularNoFollow`, `OpenRegularInRoot` and `OpenRegularInRootNoFollow`, the `*os.Root` from `OpenParentInRoot`, `OpenRootNoFollow`, `OpenPrivateDir` and `OpenDataDir`, and the `*os.File` methods a `PendingFile` does not define itself ([Writing incrementally](docs/choosing-a-function.md#writing-incrementally)) return the standard library's errors, which name the path.
- Path-free errors for your own code: `ReduceOSError`, which reduces an error about a path your code derived to the errno of the first `*fs.PathError`, `*os.LinkError` or `*os.SyscallError` in it, or to fixed text that `errors.Is` matches as that type's cause does when the cause holds no errno, so `errors.As` reaches no path through the result. An error holding none of those types comes back unchanged ([Durability and errors](docs/durability.md#errors)).

For tests of code that handles a failed write, `filesafetest.WriteError` builds a `*WriteError` at a phase over a cause.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/core/filesafe). [Choosing a function](docs/choosing-a-function.md) says which call fits which job.

## What a nil error means

Every write creates a temp file in the target's directory, writes and syncs it, renames it over the target, then syncs the directory. After a crash the path holds the complete old content or the complete new content.

A nil error means the data reached its final path, in the directory the write opened at its start: a writer that renames a directory on the path while the write runs moves the file with it, as a rename right after the write would. `Result.Durable` then says whether that content will survive a power loss. It is false when the sync after the rename failed, for example with an `EIO` from a failing disk. A crash could then still bring back the old file. The package logs a warning in that case, and a caller that needs crash durability retries the write or raises an alert.

An error from any step before the rename means this write did not publish. The data did not reach the path, and this write changed nothing there. That is not a claim about what the path holds, because another writer can publish over it while this write is failing. An error from the rename itself leaves publication unknown. The destination may hold the new file, the old one, nothing, or a version another writer published in between. A rename can fail after it took effect. A caller whose next step depends on the contents reads the destination back, through the same root it wrote through, and reading the intended bytes establishes the current contents only. To decide whether a write needs this reconciliation, use `errors.As` for a `*WriteError` and check whether its `Phase` is `PhaseRename`.

Two writers on one path each publish a whole file, and the last rename wins. A write takes no lock. To let one process at a time update a file, hold a lease on a lock file beside it, as [Leases](docs/leases.md) explains.

A process killed before the rename leaves its temp file behind. Nothing in the package removes it on its own, so call `CleanupStaleTemps` at startup or on a schedule, as [Orphaned temp files](docs/temp-files.md) explains.

[Durability and errors](docs/durability.md) has the full sequence and every error value.

## File modes

Without `WithMode`, filesafe sets no mode. The file is created the way `os.Create` creates one, at 0666, narrowed by the umask and widened or narrowed by any ACL the directory passes on. A write that replaces an existing file gives the new file those defaults, and the old file's mode is not kept. That suits a shared tree whose permissions an operator manages, such as a media library.

Pass `WithMode` for any file whose readers must be restricted, such as credentials, configuration and backups. The payload is staged in a file made owner-only where the filesystem allows, with any access-control entries it inherited dropped, the final file is set to the mode, and `Result.Reach` reports who else can reach it, logged as one warning when it is not nil. A list the filesystem would not let filesafe change, and a mode it did not store, are reported there rather than refused.

Pass `WithDataMode` for a data file whose mode you want set but whose reach is the operator's call. The file is written at that mode, keeps what it inherits, and `Result.Reach` reports who besides the owner can reach it.

On Linux the key and data checks read the access-control list from the open descriptor, POSIX.1e or NFSv4. An NFSv4 entry that grants only read-attributes, read-named-attributes, read-ACL and synchronize, the bits ZFS gives `group@` and `everyone@` on a file whose mode grants them nothing, counts as no access, and so does an inherit-only entry on the folder that carries it. Every check and create form refuses only a redirect, such as a symlink, the wrong type or another owner, and reports any other grant, a list it cannot read or decode included, as a `*Reach`, `ReachUnproven` when reach could not be shown.

`WithMkdirMode` creates missing parent directories at a mode it also proves, and `WithMkdirAll(true)` creates them as `os.MkdirAll` does, proving nothing. `OpenPrivateDir` makes or finds one directory level that the effective user owns, owner-only where the filesystem allows and synced into its parent so it survives a power loss. It reports the directory's reach and hands the directory back open, as an `*os.Root`. `OpenDataDir` is for data, and both have an `*InRoot` form for a name inside an `*os.Root` you hold. `CheckDataDir` reports an existing directory's reach without creating anything. [File modes and private directories](docs/file-modes.md) explains all of them and the custody check.

## Unsupported by design

These are deliberate non-goals, not missing features.

- `fs.FS` interop. `fs.FS` is a read-only interface, and atomic writes are outside its scope.
- Atomic symlink replacement. Use [google/renameio](https://github.com/google/renameio) for that.
- Detecting a cross-mount temp directory. Temp files are always created in the target's own directory, on the same mount, which is the only correct place for an atomic rename.

## Documentation

- [Choosing a function](docs/choosing-a-function.md) maps each job to a call and lists every option.
- [Durability and errors](docs/durability.md) covers the write sequence, `Result` and every error value.
- [File modes and private directories](docs/file-modes.md) covers `WithMode`, `WithDataMode`, `EnforceMode`, the key and data checks, and custody.
- [Leases](docs/leases.md) covers `AcquireLease` and its forms, the lock file's rules, and NFS and SMB.
- [Confinement, symlinks and special files](docs/confinement.md) covers `*os.Root` use and shared trees.
- [Orphaned temp files and the writability probe](docs/temp-files.md) covers sweeps and `ProbeWritable`.
- [Detecting a changed file](docs/reload-staleness.md) covers `FileIdentity` for caches.
- [Log lines](docs/logs.md) lists every line filesafe writes, with its level and fields.
- [Upgrading](docs/migrating.md) lists what each release asks you to change.

## Credits

The incremental `PendingFile` API, a staged file that is either committed into place or cleaned up, follows [google/renameio](https://github.com/google/renameio).

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](../LICENSE).
