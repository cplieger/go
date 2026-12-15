# Upgrading

This page lists, newest first, each change of filesafe that asks you to edit your code, and the edits. To find the steps between your pin and the new one, run `git diff filesafe/<your version>..filesafe/<new version> -- filesafe/docs/migrating.md` in a clone of cplieger/go, such as `git diff filesafe/v1.3.0-dev.1..filesafe/v1.3.0-dev.4 -- filesafe/docs/migrating.md`, and do the edits it adds oldest first. A release whose diff adds no step needs no change on your side.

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
