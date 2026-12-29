# Unsupported by design

This page lists what pathinside leaves out on purpose, for a developer wondering whether a missing feature is coming. Each section gives the reason and what to use instead.

## Symlink resolution

Resolving symlinks would turn a pure string check into a filesystem call with its own error cases, and it would still lose the race between check and use. [`os.Root`](https://pkg.go.dev/os#Root) in the standard library is the answer.

## A SafeJoin-style helper that validates and joins

An empty name, a non-local name and a traversal deserve distinct messages, and those messages belong to the caller. A helper that returns one error for all three hides which one happened. Compose `RelEscapes` with `IsLocalName` and `filepath.Join` instead, as the README's archive example does.

## A variant that excludes the root

Code that needs "strictly beneath the root" refuses equality and wants its own error for it, which is a different rule. A flag for it would let a caller pick the wrong containment rule with one boolean. Keep the second test at the call site, and make it containment in the other direction:

```go
target != "" && r.Contains(target) && !pathinside.Root(target).Contains(string(r))
```

The equality to refuse is the one `Contains` itself applies, so comparing the cleaned strings is not enough. On Windows the root `Data` and the target `data` are one directory that `filepath.Clean` spells two ways, and so are `\\host\share` and `\\host\share\`. A caller comparing cleaned strings there selects its own root, then rewrites or removes it. The empty target is refused first, because `Root(".").Contains("")` is `true` while an empty root contains nothing, so the second call cannot speak for it.

This recipe is lexical strict descent. It answers on names, and one directory can carry more than one name. On Windows `data\...` is a strict descendant by this rule, while Win32 normalization trims the trailing periods and opens `data` itself. Microsoft documents that rewrite under [trim characters](https://learn.microsoft.com/en-us/dotnet/standard/io/file-path-formats#trim-characters). An operation that must spare the actual root needs more than the name test: either an operation-time identity check, `os.SameFile` on the two opened directories, or an operation that enforces the exclusion itself.

## Case-insensitive or Unicode-normalizing comparison

pathinside adds no folding or normalization. On Windows it cannot remove folding either, because `filepath.Rel` already ignores case there and `Root.Contains` inherits that. [How the checks behave](contract.md#case-on-windows) describes it.

Folding and normalization are properties of a filesystem, not of a path, and an error in either direction is a security bug. When you need a mount's own rule for equal names, ask the filesystem rather than a string comparison.
