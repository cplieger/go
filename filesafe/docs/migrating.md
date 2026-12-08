# Upgrading

This page lists, newest first, what each release of filesafe asks you to change. A release not listed here needs no change on your side.

## Upgrading to v1.3.0-dev.1

These changes ship first in `filesafe/v1.3.0-dev.1`, the next dev tag above the highest stable tag, `filesafe/v1.2.0`.

1. Read `(*filesafe.WriteError).Name` for the path a write failed on, or `filesafe.FailedName(err)` for the name any filesafe error refused. `WriteError.Error()` now renders the phase and the operating system's reason, with no path.
2. Match the operating system's reason with `errors.Is(err, fs.ErrPermission)`, `errors.Is(err, fs.ErrNotExist)`, or `errors.As` to a `syscall.Errno`. An `errors.As` to `*fs.PathError` still reaches the operating system's error, and printing that prints a path.
3. `NotRegularError`, `ModeTooOpenError`, `NotDirectoryError`, `NotOwnedError` and `ModeNotStoredError` keep their `Name` field and no longer render it. Read the field.
4. A refusal that a sentinel wrapped with a name reported before arrives as `*filesafe.NameError`. `errors.Is` against the same sentinel is unchanged. A failed operating-system call in `Lease.Close`, `Lease.Covers`, `ReadBoundedFile`, `EnforceMode`, `PendingFile.Write`, `WriteString`, `ReadFrom`, `Truncate`, `Cleanup` and `Close`, the lease's hard-link step, `ProbeResult.Err` of both probes and the walker errors `WalkDirInRoot` hands its callback arrives the same way.
5. A path error under a `NameError` keeps the original tree: `errors.As` to `*fs.PathError` finds a copy naming the caller's path first, and `errors.Is` against the original error and every errno it joined still matches.
6. `WriteError` gained a field, so a positional composite literal of it no longer compiles. Use keyed fields.
7. Delete any code that strips a path out of a filesafe error's message.
