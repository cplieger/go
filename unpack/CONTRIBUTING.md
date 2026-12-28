# Contributing to unpack

The [shared rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) for commits, releases, synced files and checks apply here.

## Checks

- CI tests with the race detector, and a program built with it has no memory limit on its RAR child. After a change in `rar` or `internal/process`, also run `go test ./rar ./internal/process` without `-race`.
- Install `xz` and `zstd` before you change `Command`. On a machine without them the tests with real programs are skipped.
