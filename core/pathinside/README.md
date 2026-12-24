# pathinside

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/core/pathinside.svg)](https://pkg.go.dev/github.com/cplieger/go/core/pathinside) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=pathinside%2Fgo.mod)](https://github.com/cplieger/go/blob/main/pathinside/go.mod)

pathinside catches path traversal in Go by checking that an untrusted path stays inside its root, and that a path from a config file was written without `..`.

It replaces the `strings.HasPrefix` or `filepath.Rel` check you would otherwise write before an archive entry, a request path or a file-watcher event reaches the filesystem. It reads names only and never touches the disk. It uses only the standard library and is licensed under Apache-2.0.

## Why use it

pathinside is built for code that receives a path from outside and must decide whether that path belongs inside its boundary before using it.

- `Root.Contains` refuses `/srv/data-evil` under root `/srv/data`, a sibling that a `strings.HasPrefix` test accepts.
- `RelEscapes` refuses `../x` and `a/../../etc`, and accepts the ordinary name `..extras/movie.mkv`.
- `HasDotDot` and `IsCanonical` judge a path as written, so they refuse `/run/secrets/../../etc/shadow` even though it cleans to a path with no `..`.
- `IsLocalName` admits a name from outside in one call, and refuses the empty name, an absolute name, a Windows name rooted on the current drive, a reserved device name and a Plan 9 device path.
- An empty root contains nothing, and a pair it cannot compare, such as an absolute path against a relative root, is refused.

Consider [`os.Root`](https://pkg.go.dev/os#Root) if your code opens, writes or removes the file, because its methods refuse a name or a symlink that leads outside the directory, within the platform limits its own documentation lists. [`filepath.IsLocal`](https://pkg.go.dev/path/filepath#IsLocal) in the standard library answers most of the admission question in one call, whether a name stays inside the directory it is resolved against, and `IsLocalName` is that call plus the Plan 9 case it misses.

## What pathinside judges

`RelEscapes`, `HasDotDot` and `IsCanonical` judge any path you hand them, absolute paths included, because a credential path, a backup destination and a watch root are normally absolute. `Root.Contains` takes two paths, and it compares them when both are relative under the same starting directory, or both absolute on one volume. That covers an ordinary slash-rooted path on any platform, and on Windows a drive letter or a complete UNC share. It refuses a pair it cannot compare, such as an absolute path against a relative root.

A name that arrives from outside, an archive entry or a request-supplied sub-path, is a different question: may it be joined onto a directory at all? One call answers it:

```go
if !pathinside.IsLocalName(name) {
    return fmt.Errorf("%q is not a local relative name", name)
}
```

`IsLocalName` is `filepath.IsLocal` plus one case. On Plan 9 `IsLocal` reads `filepath.IsAbs` before it cleans, so it accepts `./#c/time`, whose cleaned form `#c/time` is an absolute device path. `IsLocalName` refuses that too, and it refuses every absolute path, so a check on a configured path never uses it.

`IsLocalName` judges the name and takes no base. What an admitted name buys depends on the directory you join it onto. `filepath.Join` puts the name below that directory only when the base names a directory at all and `Join` can rebuild the directory's own spelling, which takes all three of these:

- The base's absoluteness survives cleaning, so `filepath.IsAbs(base) == filepath.IsAbs(filepath.Clean(base))`.
- Cleaning the cleaned base again leaves it unchanged.
- On Windows, the base carries no colon below its volume designator.

One base breaks each of them. The Plan 9 extraction directory `./#c` breaks the first: the admitted name `time` joins to `#c/time`, which starts at the kernel device instead of the working directory. `\??\C:` breaks the second, because it cleans to `\??\C:.` and then to `\??\C:..`, a different directory. `logs:` breaks the third, because `Join` adds no separator after a colon, so `x` joins to `logs:x`, a sibling rather than a child.

A Windows volume object or an incomplete UNC name, such as `\\.\C:` or `\\server`, meets all three clauses and still names no directory. `Root.Contains` compares those by their spelling alone, so it answers false for the joined name instead of placing it.

Work relative to the directory you opened with `os.Root` and none of this matters.

Windows and Plan 9 give one directory several spellings, and the standard library's own functions disagree about them. [How the checks behave](docs/contract.md) states what each predicate answers for each of them.

## Install

```sh
go get github.com/cplieger/go/core/pathinside@latest
```

## Usage

Make the root once, where you decide the boundary, and judge each path against it. Both paths here are absolute, which `Root.Contains` compares directly:

```go
root := pathinside.Root(cfg.WatchDir)

if !root.Contains(event.Name) {
    slog.Warn("refusing to extend the watch set outside the watched root", "path", event.Name, "root", string(root))
    return
}
```

`Root` is a plain string conversion. The root and the target are both cleaned, and the root itself counts as inside.

Check an archive entry name before you join it onto the extraction directory. This is untrusted relative input, so it takes the admission rule. `RelEscapes` judges the traversal in a name and nothing else, and it goes first so a traversal keeps its own message. `IsLocalName` refuses every other name that `filepath.Join` can place outside the directory:

```go
switch {
case name == "":
    return fmt.Errorf("archive holds an entry with an empty name")
case pathinside.RelEscapes(name):
    return fmt.Errorf("archive entry %q escapes the extraction directory", name)
case !pathinside.IsLocalName(name):
    return fmt.Errorf("archive entry %q is not a local relative path", name)
}
```

`filepath.IsAbs` is not enough on its own. On Windows it is false for `\..\leaf`, a name rooted on the current drive, and `filepath.Join("data", "\\..\\leaf")` is `leaf`, a sibling of `data`. `IsLocalName` refuses that name, an absolute or volume-qualified name, a Windows reserved name such as `NUL`, and `report::$DATA`, which names the same file as `report`. It also refuses `./#c/time`, which `filepath.Join` turns into the Plan 9 device path `#c/time` even when the extraction directory is `.`. Join the accepted name onto an extraction directory that names a directory and meets all three clauses above, or extract through `os.Root`.

Check a path from a config file or a flag as written, with no root. This is a hygiene check, so it takes no admission rule and a clean absolute path passes it. Use both predicates, because `IsCanonical` alone accepts `..` and `../dumps`, which are already in clean form:

```go
if !pathinside.IsCanonical(dir) || pathinside.HasDotDot(dir) {
    return fmt.Errorf("dump directory %q must be written plainly, without %q", dir, "..")
}
```

`ExampleRoot_Contains`, `ExampleRelEscapes`, `ExampleIsLocalName`, `ExampleHasDotDot` and `ExampleIsCanonical` on pkg.go.dev are runnable, and `go test` keeps them true.

## API

- Containment needs a root. It is the `Root` type and its `Contains` method, plus `RelEscapes` for a relative name or a `filepath.Rel` result.
- Hygiene needs no root. `HasDotDot` finds a `..` component as written, and `IsCanonical` reports whether a path is already in `filepath.Clean` form.
- Admission needs no root either. `IsLocalName` reports whether a name from outside can be joined onto a directory at all.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/core/pathinside).

## Containment and hygiene answer different questions

Containment cleans a path before it judges it. `/run/secrets/../../etc/shadow` cleans to `/etc/shadow`, which holds no `..`, so `RelEscapes` reports `false`. Hygiene judges the path as written, so `HasDotDot` reports `true`. Use `HasDotDot` and `IsCanonical` for a value a person typed, such as a credential path or a backup folder in a config file. A containment check there accepts the path you meant to refuse. `HasDotDot` and `RelEscapes` agree on any relative path that is already in `filepath.Clean` form, carries no volume designator and starts with no separator. A Windows drive-relative path is the exception. `D:..\probe` is in clean form and holds a `..` component, and `RelEscapes` still reports `false`, because the cleaned path starts with the volume.

`RelEscapes` is also stricter than `Root.Contains`. Under root `a`, the name `../a` leaves the root and comes back to it. `RelEscapes` refuses it, because a valid name has no reason to leave its root. `Root.Contains` judges only where the joined path lands, so it accepts the result.

[How the checks behave](docs/contract.md) has the full contract of each predicate.

## The checks read names and resolve nothing

Every check compares names and never touches the filesystem. A symlink inside the root is still inside it by name, wherever it points, and a path can change between the check and its use. That fits a decision about a name, such as whether a path is yours to handle. When your code opens, reads, writes, renames or removes through the path, also use `os.Root` through `os.OpenRoot` or `os.OpenInRoot`. The name check gives an early refusal with a clear message, and `os.Root` makes the operation itself safe, within the platform limits it documents: on Plan 9 and `GOOS=js` it holds a directory name rather than a handle, and on `GOOS=js` its symlink validation has a race of its own.

Case is the one place `Root.Contains` is not byte-exact. It follows `filepath.Rel`, which ignores case on Windows and compares bytes on Unix and Plan 9. So `Root("/srv/Data").Contains("/srv/data/x")` is `false` on Linux and `true` on Windows. On Windows, Go folds case with its own Unicode tables rather than the volume's, so a newer Go release can make containment accept more names, never fewer. Case folding does not change what `RelEscapes`, `HasDotDot` or `IsCanonical` report on any platform, because `..` has no case-fold partners.

A Windows path can also carry a volume designator, such as `C:` or `\\server\share`, and `HasDotDot` reads the components after it. A drive-relative path writes the traversal directly onto the volume, so `C:..` is a traversal on Windows and an ordinary file name everywhere else. `Root.Contains` reads a Windows volume object as a name rather than as a directory. Windows opens `\\.\C:` as the volume and `\\.\C:\` as that volume's root directory, so neither contains the other, while the two spellings of a complete UNC share name one directory and are one root.

## Unsupported by design

pathinside has no symlink resolution, no helper that validates and joins, no variant that excludes the root, and no case folding or Unicode normalization of its own. [Unsupported by design](docs/non-goals.md) gives the reason for each and what to use instead.

## Documentation

- [How the checks behave](docs/contract.md) gives the full contract of each predicate, for code that relies on an edge case.
- [Unsupported by design](docs/non-goals.md) lists the features left out on purpose, with the reasons.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
