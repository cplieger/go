# Contributing to zipx

The [shared rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) for commits, releases, synced files and checks apply here.

## Rules

- zipx does not look for the list by itself. It follows what `zip.NewReader` reads, from wherever that begins, and ends it in time. Keep it that way: a second search for the list can find another one than Go's.
- That rests on how Go reads the list: from its first entry to its last, each read where the one before ended. When a Go release does it in another way, `TestNewReader_memoryIsBounded` and `TestNewReader_lengthOfTheList` go red. Run them, and `FuzzNewReader`, with every new Go version.
