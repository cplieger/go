# systembin

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/core/systembin.svg)](https://pkg.go.dev/github.com/cplieger/go/core/systembin) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=systembin%2Fgo.mod)](https://github.com/cplieger/go/blob/main/systembin/go.mod)

systembin lets your Go app run a binary baked into its container image, such as `git`, `tar` or `xz`, from `/usr/bin` or `/bin`, so a file of the same name earlier on `PATH` is never run instead.

It replaces the `exec.Command("tar", ...)` call that looks a bare name up on `PATH`. It uses only the standard library and is licensed under Apache-2.0.

## Why use it

systembin is built for an app whose `PATH` lists a directory that someone other than the image can write, such as a tools directory on a persistent volume, ahead of the system directories.

- `Command`, `Path` and `Has` look only in `/usr/bin`, then `/bin`, and read no environment variable, so neither `PATH` nor any other setting can add a directory.
- A name the directories lack is refused with `ErrNotFound`. Nothing falls back to a `PATH` lookup, so no call site can reopen what the others close.
- A name with a path separator, such as `../bin/sh` or `/bin/sh`, is refused, so the argument cannot point outside the directories either.
- A directory, a FIFO or a file with no execute bit of that name is skipped, and the search goes on to `/bin`.
- A symlink is followed to judge its target, and the path you get keeps the link's name, so a multi-call binary such as busybox still sees the name it was called by.
- `Has` and `Command` ask the same question, so a presence check never vouches for a file the spawn cannot find.

Use `exec.Command` alone if every directory on your app's `PATH` is as trusted as `/usr/bin`. [What the fixed directories protect](docs/security-model.md) says what systembin defends against and what it cannot.

## Install

```sh
go get github.com/cplieger/go/core/systembin@latest
```

## Usage

Build the command where you would call `exec.CommandContext`:

```go
cmd, err := systembin.Command(ctx, "tar", "-xf", archive)
if err != nil {
    return err
}
out, err := cmd.Output()
```

The child inherits your app's environment, `PATH` included, unless you set `cmd.Env`. Pinning the binary does not pin what it runs by bare name: `/usr/bin/gunzip` is a shell script that runs `gzip`. Give such a child the fixed directories as its `PATH`:

```go
cmd, err := systembin.Command(ctx, "gunzip", "-c", archive)
if err != nil {
    return err
}
cmd.Env = []string{"PATH=" + systembin.SearchPath()}
```

Check for an optional binary once, and spawn it later:

```go
if !systembin.Has("zstd") {
    return errors.New("this image has no zstd, so .tar.zst archives are not supported")
}
```

`ExamplePath` on pkg.go.dev is runnable, and `go test` keeps it true.

## API

- `Command(ctx, name, args...)` returns `exec.CommandContext(ctx, path, args...)` for the path `Path` finds, with `cmd.Env` unset.
- `Path(name)` returns the absolute path of the first regular file with an execute bit named `name` in `/usr/bin`, then `/bin`.
- `Has(name)` reports whether `Path` finds `name`.
- `SearchPath()` returns the directories as a `PATH` value, `/usr/bin:/bin`.
- `ErrNotFound` is the error `Command` and `Path` wrap when they refuse a name. A miss names the directories searched, and a name that is not bare is refused as such, without a search. The text never holds the name: the caller already has it, and a refused one may be a path.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/core/systembin).

## Unsupported by design

The directories are exactly `/usr/bin` and `/bin`, with no setter, option or environment override, because a way to widen them is a way for whoever controls the setting to widen them. `/usr/local/bin` is left out because an admin group can write it on some hosts. systembin does not set the child's environment, since what a child needs on its `PATH` differs per call, and it does not check who owns a binary or its directory. It finds nothing on Windows, where Go reports no execute bit on a file.

## Contributing

Issues and pull requests are welcome. The [shared contributing rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) apply.

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
