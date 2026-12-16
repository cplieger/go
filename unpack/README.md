# unpack

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/unpack.svg)](https://pkg.go.dev/github.com/cplieger/go/unpack) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=unpack%2Fgo.mod)](https://github.com/cplieger/go/blob/main/unpack/go.mod)

unpack lets your Go app decompress a gzip, bzip2, xz or zstd file that came from someone else, under a byte limit you set.

It replaces an `io.LimitReader`, which cuts a file short without saying so, with a limit that fails the read. The root package uses only the standard library. The xz and zstd decoders are subpackages, so your binary links one only when you import it. It is licensed under Apache-2.0.

## Why use it

unpack is built for an app that decompresses downloads, uploads or response bodies it did not make.

- `Decompress` takes a byte limit, `maxOut`, and refuses a zero one.
- A crossed limit is a `*LimitError` and nothing else is, so you can tell a limit from a corrupt file.
- An xz or zstd dictionary is checked against the limit before it is allocated.
- Errors name no path or input value, and never carry an error your source or decoder returned.

Use `compress/gzip` directly if your app only reads files it made itself.

## Install

```sh
go get github.com/cplieger/go/unpack@latest
```

## Usage

Decompress a gzip response body, and tell a limit from a corrupt body:

```go
rc, err := unpack.Decompress(ctx, resp.Body, unpack.Gz, 256<<20)
if err != nil {
    return err
}
defer rc.Close()
data, err := io.ReadAll(rc)
if le, ok := errors.AsType[*unpack.LimitError](err); ok {
    return fmt.Errorf("the body is over %d bytes", le.At)
}
if err != nil {
    return fmt.Errorf("the body is corrupt: %w", err)
}
```

The body is whole, its checksum included, only once a read has returned `io.EOF`, as `io.ReadAll` does.

Pass a decoder for xz or zstd:

```go
rc, err := unpack.Decompress(ctx, file, unpack.Xz, 64<<20, unpack.WithDecoder(unpack.Xz, xz.Decode))
```

The examples on pkg.go.dev are runnable but for `ExampleWithDecoder`, which reads a file, and `go test` keeps them true.

## API

- `Decompress(ctx, src, format, maxOut, opts...)` returns the content of one compressed file as an `io.ReadCloser`.
- `FormatOf(name)` returns the `Format` a file name's extension names, and false when it names none.
- `WithDecoder(format, decoder)` passes the `Decoder` for xz or zstd: `xz.Decode`, `zstd.Decode` or your own.
- `*LimitError` names the limit that was crossed, `MaxBytes` or `MaxDict`.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/unpack).

## Unsupported by design

unpack does not read rar or 7z, and it does not compress any format. The xz decoder reads only the LZMA2 filter alone, which `xz` writes by default, and refuses BCJ and delta filters.

## Documentation

- [The limits](docs/limits.md) says what each limit counts, when it is checked, and how `Decompress` picks the dictionary limit.
- [What unpack refuses](docs/security-model.md) covers error text and what a decoder you write must do.

## Contributing

Issues and pull requests are welcome. The [shared contributing rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) apply.

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
