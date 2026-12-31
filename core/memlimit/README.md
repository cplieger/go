# memlimit

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/core/memlimit.svg)](https://pkg.go.dev/github.com/cplieger/go/core/memlimit) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=core%2Fgo.mod)](https://github.com/cplieger/go/blob/main/core/go.mod)

memlimit tells Go how much memory your app's container has, so that Go cleans up before the kernel stops the app.

Go counts the processors of its container by itself, and [not yet the memory](https://github.com/golang/go/issues/75164). It cleans up once its memory has doubled. So an app with 150 MiB in use grows to 300, and in a container of 256 MiB the kernel stops it, although half of that is garbage. memlimit uses only the standard library, supports Linux only and is licensed under Apache-2.0.

## Why use it

- One line in `main` does it. The limit in your compose file is all it needs.
- It reads the limit of both versions of Linux's control groups, and the smallest one when groups are nested.
- When the app comes close to its limit, one line in the log says that the container needs more memory.

Consider [`automemlimit`](https://github.com/KimMachineGun/automemlimit) if you want to choose the share by a variable or read the limit from elsewhere.

## Install

```sh
go get github.com/cplieger/go/core@latest
```

## Usage

```go
func main() {
	memlimit.Set(memlimit.Config{})
	// ...
}
```

Go gets the container's memory, less a tenth of it for what is not Go's, such as the program itself and what SQLite maps, and at least 32 MiB. So it is 224 MiB of 256, and 900 of 1000.

- A container without a limit changes nothing, and neither does a program whose `GOMEMLIMIT` is set.
- **A small container** gets no limit when less than 32 MiB would be left for Go, which is so below 64 MiB. Go needs several MiB for itself, and a program that small would clean up all the time.
- **An app that starts large programs beside itself** says in `Share` which part of the container is for its own Go, such as `0.25`.
- **`Beside`** takes off what else needs memory of its own, in bytes and as measured: a small program that the app starts, or SQLite, whose memory Go does not see. For the files of [sqlitestore](https://github.com/cplieger/go/tree/dev/sqlitestore) that is `sqlitestore.MemoryPerFile` for each one. Leave it at 0 when nobody can say. Go keeps a quarter of its share in any case.
- A program that starts itself again as a helper calls `Set` in the first one alone, and gives the helper a limit of its own with [`debug.SetMemoryLimit`](https://pkg.go.dev/runtime/debug#SetMemoryLimit).
- The limit is soft. An app that needs more gets it from Go and becomes slow, since Go cleans up all the time.

## Log events

| Event | Level | Fields |
| --- | --- | --- |
| `memlimit.limit.near` | WARN, once for each start | `used_bytes`, `limit_bytes`, `detail` |

It is written when more than four fifths of the limit are in use after a cleanup.

## API

- `Set` sets the limit and returns it in bytes, 0 when it changed nothing.
- `Config` has `Share`, `Beside` and the `Logger`.
- `Container` is the limit of the container in bytes, 0 for none.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/core/memlimit).

## Contributing

Issues and pull requests are welcome. The [shared contributing rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) apply.

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](../LICENSE).
