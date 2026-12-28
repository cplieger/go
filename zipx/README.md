# zipx

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/zipx.svg)](https://pkg.go.dev/github.com/cplieger/go/zipx) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=zipx%2Fgo.mod)](https://github.com/cplieger/go/blob/main/zipx/go.mod)

zipx opens a ZIP file from a stranger in your Go app without letting its list of entries fill the memory. It supports Linux only.

It stands in front of `archive/zip` and hands you that package's own reader. It uses only the standard library and is licensed under Apache-2.0.

## Why use it

A ZIP file ends with a list of what is in it, and `zip.NewReader` reads that list whole before it returns. An entry can take 46 bytes in the file and several hundred in memory, so a crafted upload of a few hundred megabytes costs your program more than a gigabyte before you can look at it.

- `NewReader` takes the number of entries you allow and gives up as soon as the list goes past it.
- The names and notes in the list are limited too: 512 bytes for each entry you allow, on average, and 1 MiB in any case. Go keeps most of them twice, so plan for about double that.
- What you get back is a `*zip.Reader`. The rest of your code stays as it is.
- You can tell a file that is no ZIP at all from one that was refused.

Consider plain `archive/zip` if your program opens only archives it made itself.

## Install

```sh
go get github.com/cplieger/go/zipx@latest
```

## Usage

```go
r, err := zipx.NewReader(file, size, 20_000)
switch {
case errors.Is(err, zip.ErrFormat):
    return errNotAZIP // try it as something else
case err != nil:
    return err // zipx.ErrTooMany, zipx.ErrDamaged, or an error of file
}
for _, f := range r.File {
    // ...
}
```

| Error | Meaning |
| --- | --- |
| `zip.ErrFormat` | The file is no ZIP |
| `zipx.ErrTooMany` | The archive lists more than you allow |
| `zipx.ErrDamaged` | The archive is cut off, its list cannot be read, or it holds another number of entries than it says |

An error of your `io.ReaderAt` comes back as it is, and `io.ErrUnexpectedEOF` where the file is shorter than the size you gave. With `GODEBUG=zipinsecurepath=0`, `NewReader` returns the reader together with `zip.ErrInsecurePath`, as `archive/zip` does.

## Unsupported by design

- **What an entry unpacks to.** A small entry can unpack to many gigabytes. Read each one through an `io.LimitReader`, and keep a total for the archive.
- **`Open` of the reader and its use as an `fs.FS`.** They build an index with one record for each folder in each name, and a name can hold thousands of folders. Go through `r.File` for a stranger's archive.
- **Where a file is written.** A name in the archive can be `../../etc/passwd`. Write through an [`os.Root`](https://pkg.go.dev/os#Root).
- **Other formats.** zipx reads no tar, 7z or RAR.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
