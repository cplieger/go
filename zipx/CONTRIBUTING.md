# Contributing to zipx

The [shared rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) for commits, releases, synced files and checks apply here.

## Rules

- zipx does not read the format by itself. It watches what `zip.NewReader` reads and stops it. Keep it that way: a second reader of the format can count other entries than Go's.
- That rests on how Go reads the list, from its first entry to its last. `TestNewReader_memoryIsBounded` goes red when a Go release does it in another way. Run it, and `FuzzNewReader`, with every new Go version.
