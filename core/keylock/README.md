# keylock

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/core/keylock.svg)](https://pkg.go.dev/github.com/cplieger/go/core/keylock) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=core%2Fgo.mod)](https://github.com/cplieger/go/blob/main/core/go.mod)

keylock gives your Go code one lock per key. Work on one file, user or record waits for itself while work on other keys runs.

It replaces the hand-written map of mutexes behind a mutex. It uses only the standard library and is licensed under Apache-2.0.

## Why use it

keylock is built for services that serialize work per item, where the set of items is large or unbounded.

- A wait ends when its context does. The caller then gets the context's error and holds nothing, so a cancelled request never takes a lock it gave up on.
- A key's entry exists only while a caller holds or waits on it. So memory follows the most keys that were ever in use at once, not the number of keys ever seen.
- `LockAll` takes several keys in one fixed order, so two callers naming the same keys in a different order never deadlock.
- Each unlock function is safe to call twice, so a `defer unlock()` beside an early unlock does not release someone else's lock.

Consider [`sync.Mutex`](https://pkg.go.dev/sync#Mutex) if you need one lock for the whole process, because it adds no dependency at all.

## Install

```sh
go get github.com/cplieger/go/core@latest
```

## Usage

```go
files := keylock.New(strings.Compare)

unlock, err := files.Lock(ctx, "movie.en.srt")
if err != nil {
    return err // ctx ended while waiting
}
defer unlock()
```

To hold several keys at once, pass them all to one `LockAll` call:

```go
unlock, err := files.LockAll(ctx, []string{"movie.fr.srt", "movie.en.srt"})
```

`LockAll` removes duplicate keys, sorts the rest with the function you gave `New` and takes them one by one. When the context ends partway, it releases every key it took before returning the error. The package examples on pkg.go.dev show the common cases, and `go test` keeps them true.

## The ordering rule

Take several keys of one `Set` through one `LockAll` call. Two nested `Lock` calls are safe only when every caller takes the keys in the same order, which is that of `LockAll` for a set you use both ways. Otherwise two callers can wait for each other forever, and keylock cannot see that. The same holds for the locks of two sets, such as a library and then a file in it.

A lock is not reentrant. A caller that already holds a key and asks for it again waits until its context ends.

The function given to `New` must be a strict total order that agrees with `==`. It returns 0 for two keys only when they are the same key. `LockAll` panics when it calls two different keys equal, because it could not order them the same way for every caller.

`Lock` and `LockAll` also panic on a key that cannot be found again or cannot be compared. Such a key is a floating-point NaN, or an `any` key holding a slice, a map, a function or a struct with such a field. The comparability check descends into a composite key, so a comparable struct whose `any` field holds a slice is refused too.

Each panic is this package's own text and renders no part of the key. That matters because the runtime's own panic for `==` on such a value names the dynamic type with its struct tags. `Lock` and `LockAll` check every key before taking any, so the panic leaves nothing held.

## API

- `New` builds a `Set` for one key type and its order.
- `Set.Lock` takes one key and `Set.LockAll` takes several. Both return an unlock function, or the context's error.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/core/keylock).

## Documentation

- [Upgrading](docs/migrating.md) lists what each release asks you to change.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](../LICENSE).
