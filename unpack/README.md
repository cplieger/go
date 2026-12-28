# unpack

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/unpack.svg)](https://pkg.go.dev/github.com/cplieger/go/unpack) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=unpack%2Fgo.mod)](https://github.com/cplieger/go/blob/main/unpack/go.mod)

unpack lets your Go app open a tar, zip or RAR archive, or a gzip, bzip2, xz or zstd file, that came from someone else, under byte, entry and memory limits you set. It supports Linux only.

It replaces the hand-written `archive/tar` loop with its own path checks and an `io.LimitReader` that cuts a file short without saying so. The root package uses only the standard library. It is licensed under Apache-2.0.

## Why use it

unpack is built for an app that opens downloads, uploads or release assets it did not make.

- No limit is off because a field was left out: a zero one is refused.
- A crossed limit is a `*LimitError` and nothing else is, so you can tell a limit from a corrupt file.
- An archive that was cut off never reads as whole, also a tar that was cut between two of its files.
- A zip's entry count and sizes are checked before the first entry is written, and an xz dictionary before it is allocated.
- `Extract` writes only inside an `os.Root`, and refuses names and links that leave it and device entries.
- Errors name no path, entry name or input value.

Use `archive/tar` and `archive/zip` directly if your app only reads archives it made itself.

## Install

```sh
go get github.com/cplieger/go/unpack@latest
```

## Usage

Unpack a downloaded archive into a directory:

```go
root, err := os.OpenRoot(dir)
if err != nil {
    return err
}
defer root.Close()
limits := unpack.Limits{MaxBytes: 3 << 30, MaxEntries: 20_000, MaxEntryBytes: 3 << 30, MaxDict: 64 << 20}
report, err := unpack.Extract(ctx, root, file, unpack.TarGz, limits)
```

Read files out of an archive held in memory. Your function sees every entry and names the ones you want. Input that is no archive answers `ErrNotArchive`:

```go
files, err := unpack.Pick(ctx, bytes.NewReader(body), int64(len(body)), limits, func(entries []unpack.Entry) (chosen []int, err error) {
    for i, e := range entries {
        if e.Regular && strings.HasSuffix(e.Name, ".srt") {
            chosen = append(chosen, i)
        }
    }
    return chosen, nil
})
if err != nil {
    return err // not one of them could be read
}
for _, f := range files {
    if f.Err != nil {
        continue // this one is broken
    }
    use(f.Data)
}
```

If you choose one file, you need only the first check: without an error `files[0].Data` is its content. If you choose none, there is no file and no error.

The list comes first and has to reach the end of the archive. A compressed tar that is damaged anywhere gives no file at all, nor does a solid RAR that cannot be unpacked to its end. Once your function has the list, a broken file costs you no other, except in a solid RAR, where it costs the solid ones behind it.

Decompress a gzip response body, and tell a limit from a corrupt body:

```go
rc, err := unpack.Decompress(ctx, resp.Body, unpack.Gz, 256<<20, 64<<20)
if err != nil {
    return err
}
defer rc.Close()
data, err := io.ReadAll(rc)
if le, ok := errors.AsType[*unpack.LimitError](err); ok {
    return fmt.Errorf("the body is over %d bytes", le.At)
}
```

The body is whole, its checksum included, only once a read has returned `io.EOF`, as `io.ReadAll` does.

For xz and zstd, say what reads them. The `xz` package reads xz in your process, and `Command` runs the system's own program with your memory limit:

```go
report, err := unpack.Extract(ctx, root, file, unpack.TarXz, limits, xz.Decoder())
report, err = unpack.Extract(ctx, root, file, unpack.TarZstd, limits, unpack.Command(unpack.Zstd, "/usr/bin/zstd", nil))
```

RAR is read by a child of your own program, so that a hostile archive can take only a bounded time and memory. Your `main` calls `rar.Child()` before anything else, and a call passes `rar.Reader()`:

```go
func main() {
    rar.Child()
    // your app
}
```

```go
files, err := unpack.Pick(ctx, src, size, limits, choose, rar.Reader())
```

The examples on pkg.go.dev are runnable but for `ExampleCommand`, which reads a file, and `go test` keeps them true.

## API

- `Extract(ctx, root, src, format, limits, opts...)` writes a whole tar, zip or RAR into an `os.Root` and returns a `Report` of the entries and bytes it wrote.
- `Pick(ctx, src, size, limits, choose, opts...)` gives `choose` the list of entries and returns the contents of the ones it names, in that order. It reads the archive once for the list and once for all of them, and once more behind each broken file of a RAR. It finds out the format by itself.
- `Decompress(ctx, src, format, maxOut, maxDict, opts...)` returns the content of one compressed file as an `io.ReadCloser`.
- `FormatOf(name)` returns a file name without its extension, and the `Format` the extension names.
- `xz.Decoder()` and `Command(format, path, env)` are the options that read xz and zstd, and `rar.Reader()` the one that reads RAR.
- `*LimitError` names the `Limits` field that was crossed. `ErrNotArchive` is input that holds no archive. `ErrSource` is a read of your own source that failed and `ErrProgram` a program that could not be started or was ended from outside, so after these two the input may be fine.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/unpack).

## Unsupported by design

unpack does not read 7z, and it does not create or compress any format. It keeps no file owners, and it drops setuid and setgid bits.

A zip is read from an `*os.File` or a source with `ReadAt` and `Size`, since its list stands at its end, and only with stored and deflated entries. The xz package reads only the LZMA2 filter alone, which `xz` writes by default, and refuses BCJ and delta filters.

A RAR in several files, an encrypted archive and an entry without a size are refused. Every version since RAR 2.0 is read, solid archives included. A file that RAR 1.5 itself packed is refused.

## Documentation

- [The limits](docs/limits.md) says what each limit counts, when it is checked, and which bounds are fixed.
- [What unpack refuses](docs/security-model.md) covers names, links, modes, the end of an archive and error text.

## Contributing

Issues and pull requests are welcome. See [CONTRIBUTING.md](CONTRIBUTING.md).

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
