# How the checks behave

This page is the full contract of the five checks, for a developer who needs to know exactly what each one accepts and refuses. The README has the summary.

## What each predicate answers

`RelEscapes`, `HasDotDot` and `IsCanonical` answer for every string, absolute paths included, because that is what a caller judging a configured path holds. `Root.Contains` takes a pair, and it compares a pair on one side of the absolute boundary: two relative names read under the same starting directory, or two absolute paths on one volume. That covers an ordinary slash-rooted path on any platform, and on Windows a drive letter or a complete UNC share. A pair it cannot compare is refused rather than guessed.

Windows and Plan 9 each give one directory several spellings, and `filepath.Clean`, `filepath.Rel`, `filepath.IsAbs` and `filepath.VolumeName` disagree with one another about them. `\??\C:` has no cleaned fixed point, because it cleans to `\??\C:.` and that cleans to `\??\C:..`. `D:..\probe` is canonical and holds a `..` component. `\\.\C:` is a volume and `\\.\C:\` is that volume's root directory. On Plan 9 `#c/..` cleans to `.`. The sections below say what each of those spellings answers. The answer is about names, not about directories, which is why a caller that handles names from outside admits them first.

## Admitting an untrusted relative name

A name that arrives from outside, an archive entry or a request-supplied sub-path, is admitted by one call:

```go
if !pathinside.IsLocalName(name) {
    return fmt.Errorf("%q is not a local relative name", name)
}
```

`IsLocalName` is the fail-closed rule `filepath.IsLocal(name) && !filepath.IsAbs(filepath.Clean(name))`. It judges the name, and it takes no base.

What admission buys depends on the base, which is the caller's half. `filepath.Join` places an admitted name below the directory it is joined onto only when the base names a directory at all and `Join` can rebuild that directory's own spelling, which takes all three of these:

- The base's own starting point survives cleaning, so `filepath.IsAbs(base) == filepath.IsAbs(filepath.Clean(base))`.
- Cleaning the cleaned base again leaves it unchanged.
- On Windows, the base carries no colon below its volume designator.

One base breaks each of them. The Plan 9 extraction directory `./#c` breaks the first. The admitted name `time` joins to `#c/time`, which starts at the kernel device instead of the working directory, and `Root("./#c").Contains("#c/time")` is `false` there for that reason. `\??\C:` breaks the second, because `filepath.Clean` takes it to `\??\C:.` and then to `\??\C:..`. `logs:` breaks the third, because `Join` adds no separator after a colon, so the admitted `x` joins to `logs:x`, which `filepath.Rel` reports as `..\logs:x`.

The premise is separate from the three clauses, and the volume-object rule below says which bases fail it. A Windows volume object or an incomplete UNC name, such as `\\.\C:` or `\\server`, meets all three clauses and names no directory. `Contains` compares those by their spelling alone, so `Root("\\server").Contains("\\server\x")` is `false`.

A name also lands below the base when you work relative to the directory you opened under its original spelling, through `os.Root` or `os.OpenRoot`, which needs neither the premise nor the three clauses.

[`filepath.IsLocal`](https://pkg.go.dev/path/filepath#IsLocal) is that rule but for one case. It refuses an empty name, an absolute name, a name rooted on the current Windows drive, a volume-qualified name, a Windows reserved device name and a name carrying a colon. The case it misses is Plan 9's. `IsLocal` reads `filepath.IsAbs` before it cleans, so it accepts `./#c/time`, whose cleaned form `#c/time` is an absolute device path. The second arm is that case.

`IsLocalName` refuses every absolute path, so a hygiene check never uses it. A credential path, a backup destination or a watch root is normally absolute, and judging it is what `HasDotDot` and `IsCanonical` are for.

It judges admission, not byte validity. A name carrying a NUL byte is judged on its spelling alone. On Windows two accepted names can still address one file, because Win32 normalization strips a trailing period or space, so `report.` and `report` with a trailing space both open `report`. An extractor that must not overwrite an existing file creates each file exclusively at open.

## Two questions about a path

Containment needs a root and asks where a path points. `Root.Contains` and `RelEscapes` answer it. Hygiene needs no root and asks how a path is written. `HasDotDot` and `IsCanonical` answer it.

Choose by whether you have a root. An archive entry about to be joined onto an extraction directory is a containment question. A credential path, a backup destination or a cache directory read from a config file or a flag is a hygiene question.

The two disagree, and they disagree on the inputs that matter. Containment cleans first, so a traversal that cleans away is not an escape. `/run/secrets/../../etc/shadow` cleans to `/etc/shadow`, leaves no root, and `RelEscapes` reports `false`. Hygiene never cleans, so `HasDotDot` reports `true`, because a real credential path is not written with two traversals in it. Answering a hygiene question with a containment function turns the refusal you meant into an acceptance, at whatever boundary you were guarding.

Clean input bounds the disagreement. `filepath.Clean` leaves `..` components only at the front of a relative name, so `HasDotDot` and `RelEscapes` always agree on a path that is in `filepath.Clean` form, carries no volume designator and starts with no separator. They differ on unclean input, which is the input an attacker supplies. They also differ on a Windows drive-relative path: `D:..\probe` is in clean form and holds a `..` component, and `RelEscapes` reports `false` because the cleaned path starts with `D:` rather than with `..`.

## Why the usual checks fall short

Code that hands an outside path to the filesystem needs a containment answer somewhere. An archive entry name needs one before extraction, and a file-watcher event path before it extends a watch set. So does a request path before it is read or deleted, and a path read back from a log the program wrote earlier. The correct rule is four lines, and the shapes close to it fail in ways a passing test does not show.

- `strings.HasPrefix(target, root)` accepts a sibling whose name only starts with the root's. With root `/srv/data`, the path `/srv/data-evil` passes and is not inside anything. Adding a separator to the root before the prefix test fixes that case and breaks another. It then refuses the root itself, and it answers differently on unclean input than its author's examples suggest.
- `filepath.Rel` followed by a test for a leading `..` string refuses the valid name `..extras/movie.mkv`, whose first segment happens to begin with two dots.

The rule that is right on both counts is `filepath.Rel` followed by a separator-aware test of the result. The relative path escapes exactly when it is `..` or begins with `..` followed by a separator. `Rel` is what defeats the prefix sibling. `Rel("/srv/data", "/srv/data-evil")` is `../data-evil`, so the target is reached by leaving the root, which is what outside means. The separator is what keeps `..extras` a name rather than a traversal.

## Root.Contains

`Root` is a string type, made by plain conversion: `pathinside.Root("/srv/data")`. It checks and normalizes nothing at conversion time. Make it once, where you decide the boundary, and judge every target against it.

`Contains(target)` reports whether target is the root itself or a path beneath it.

- The root and the target are both cleaned, because `filepath.Rel` cleans both. So `/a/b/`, `/a/./b` and `/a/x/../b` are the same root, and a caller that cleans first gets the same answer as one that does not.
- The root itself is inside. `Root(p).Contains(p)` is true for every non-empty `p`, because a tree includes its own root. A scan that starts there, a watch registered on it and an archive's `./` entry all name the root itself.
- A relative root and a relative target are compared as names under the same starting directory. `Root("a/b").Contains("a/b/c")` is `true`, and `Root("a/b").Contains("a/c")` is `false`.
- Two ordinary slash-rooted absolute paths are compared the same way, on every platform. `Root("/srv/data").Contains("/srv/data/2026")` is `true`. This is supported behaviour, not an edge case, because a watch root and a dump directory are normally absolute.
- A pair that cannot be compared by name is refused rather than guessed. That covers an absolute target against a relative root, the reverse, and two different volumes on Windows. `Contains` tests absoluteness itself with `filepath.IsAbs`, because `filepath.Rel` reports most such pairs as an error but not all of them. On Plan 9 a device path such as `#c/time` is absolute, and `Rel` returns it unchanged as the relative result for the root `.`.
- Absoluteness is tested on both the written and the cleaned spellings, because cleaning can carry a path across the absolute boundary and each test rules out a different pair. The written test refuses a pair that cleaning moves onto one side. On Windows `\.\:\x` carries no volume as written, and it cleans to `\:\x`, whose second byte is a colon. That gives the cleaned path a two-byte volume and a rooted suffix, so `Root("\:\x").Contains("\.\:\x")` is `false`. The cleaned test is the one `Rel` compares. On Plan 9 `#c/..` cleans to `.` and `./#c/time` cleans to the absolute `#c/time`, so `Root(".").Contains("./#c/time")` is `false`. A pair written on one side of the boundary and cleaned on it too is compared normally, so `/a/#c/time` is inside `/a`.
- Two different Plan 9 device selectors are never compared. The written selector is cut off each operand and compared before either absoluteness test, because cleaning destroys it: `#c/..` and `#e/..` both clean to `.` and `Rel` then answers `.`, so `Root("#c/..").Contains("#e/..")` is `false`. An operand written with no selector has none, so `Root("./#c").Contains("#c/x")` is `false` and so is `Root(".").Contains("#c/../leaf")`. Below one selector the remaining names are compared as a rooted path, which clamps a `..` at the device root the way the kernel does, so `Root("#c").Contains("#c/../x")` is `true`.
- A Windows volume object is not a directory, and the two carry separate names here. The bare and separator-terminated spellings of a complete UNC share, `\\host\share` and `\\host\share\`, name one directory, so `Contains` terminates the bare spelling before it calls `filepath.Rel`, which cannot compare the two. An extended UNC share, `\\?\UNC\host\share`, is folded the same way. Every other volume root is compared by its spelling alone and contains nothing but itself. That covers a storage device or namespace name, such as `\\.\C:` or `\\?\Volume{...}`, because Windows opens the bare spelling as the object and the terminated spelling as that object's root directory, so `Root("\\.\C:\").Contains("\\.\C:")` is `false` and so is the reverse. It also covers a UNC name missing its host or its share, such as `\\server` or `\\s\`, which names no directory at all. A drive letter keeps `filepath.Rel`'s own answer, because `C:` names that drive's current directory and is a different directory from `C:\`.
- The empty root `Root("")` contains nothing. An empty root is almost always an unset field. Treating it as the current working directory would confine paths to a directory nobody chose, which is the direction a containment bug must not take. Write `Root(".")` when you want the current directory.
- Nothing else is normalized. There is no symlink resolution, no Unicode normalization and no conversion between absolute and relative paths. Case follows the platform, as described in "Case on Windows" below.

## RelEscapes

`RelEscapes(rel)` reports whether a relative name leaves the root it is relative to. It is true when the cleaned name is `..` or begins with `..` followed by a separator.

- `rel` is cleaned first, so a traversal buried in the middle, such as `a/../../etc`, is caught.
- The test needs the separator. `../x` escapes, and `..extras/x` does not.
- It answers for every string, and it says nothing about whether the name is local. `/etc/passwd` cleans to itself, is not `..`, and does not begin with `../`, so it reports `false`. Refuse a name that is not usable under a root with `IsLocalName`. `filepath.IsAbs` is not that refusal on Windows. It is false for `\..\leaf`, a name rooted on the current drive, and a volume-designator test misses that name too. `filepath.Clean` stops the traversal at the drive root, so `\..\leaf` cleans to `\leaf` and `RelEscapes` reports `false`. `filepath.Join` attaches the traversal to a relative base unchanged, so `filepath.Join("data", "\\..\\leaf")` is `leaf`, a sibling of `data`.

Use it before a name is joined onto anything, such as an archive entry name or a configured sub-path:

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

The order of the two refusals decides which message a traversal gets. `RelEscapes` comes first, so `../../etc/passwd` is refused as an escape. `IsLocalName` then refuses what is left: an absolute name, a name rooted on the current drive, a volume-qualified name, a Windows reserved name such as `NUL`, `report::$DATA`, which addresses the same file as `report`, and `./#c/time`, which `filepath.Join` turns into the Plan 9 device path `#c/time` even for the extraction directory `.`.

Join the accepted name onto an extraction directory that names a directory and meets all three clauses above, or extract through `os.Root`. A base that fails any of them moves under cleaning or cannot be rebuilt by `Join`, and the admitted name does not follow it: on Plan 9 the directory `./#c` is read from the working directory while the joined `#c/time` is read from the kernel device.

Use it also when you already hold a name that is relative to the directory you opened, such as an archive header, a request router or an `fs.WalkDir` callback over that directory, so the containment question costs no `filepath.Rel` at all:

```go
// rel comes from fs.WalkDir(rootDir.FS(), ".", ...), so it is already
// relative to the directory rootDir opened.
if !pathinside.IsLocalName(rel) || pathinside.RelEscapes(rel) {
    return false
}
_, err := rootDir.Stat(rel) // resolved inside rootDir
return err == nil
```

The walk has to produce names relative to that same directory. `filepath.WalkDir("data", ...)` does not: it supplies `data/x`, and a root opened on `data` would stat `data/data/x`. An absolute walk root is worse, because every callback path is then refused.

Do not compute that relative name with `filepath.Rel` from two paths you were handed. `filepath.Rel` cannot compare every pair, and on Windows it does not return at all for `\\host\share` against `\\host\share\`. Comparing two paths is `Root.Contains`'s question, and `Contains` handles those spellings itself.

## A name check is stricter than containment

`RelEscapes` and `Root.Contains` do not always agree, and the difference is deliberate. A name that walks out of the root and back into a directory that shares the root's name, such as `../a` under root `a`, is refused by `RelEscapes`. Its joined result is the root itself, which `Root.Contains` reports as inside.

`RelEscapes` judges the shape of a name, and `Root.Contains` judges where a result lands. Code that checks an untrusted name wants the strict answer, because a valid name has no reason to leave its root. Code that classifies a path it was already handed wants `Root.Contains`. One function for both would pick one answer for both callers.

## HasDotDot

`HasDotDot(p)` reports whether `p` holds a `..` component, examined as written.

- `p` is not cleaned, so a traversal that would clean away is still caught. A `..` anywhere is found, first, last or in the middle.
- Components come from `filepath.ToSlash(p)` split on `/`. On Unix a backslash is a valid filename byte, so `a\..\b` is one component and is not a traversal. On Windows a backslash is a separator, so the same string has three components and is a traversal.
- Components are taken after the path's volume designator. On Windows a drive-relative path writes the traversal directly onto the volume, with no separator between them. So `C:..\probe` has the volume `C:` and the remainder `..\probe`, which is a traversal. On every other platform `filepath.VolumeName` is empty, so `C:..` is one ordinary file name.
- Only an exact `..` component counts. `...`, `..extras`, `/dumps/a..b` and `key..v2` are names. The empty string has no components and is false.
- It judges nothing else. It does not check whether `p` is absolute, whether it is otherwise cleanly written, or what it resolves to.
- It judges hygiene, not byte validity. A path carrying a NUL byte is judged on its components alone. Byte validity belongs to the caller, or to the layer that opens the file, where `go/filesafe` refuses a NUL.
- The volume designator decides where the components start, so a Windows device volume leaves none to walk. `\\?\C:..` has no component after its volume, and the answer is `false`. That is Windows's own reading: `\\?\` tells it to skip path parsing, so `..` is a literal name there.

## IsCanonical

`IsCanonical(p)` reports whether `p` is already in `filepath.Clean` form, so cleaning it would change nothing.

- It refuses a trailing or doubled separator, a `.` component and a traversal buried in the middle.
- The empty string is not canonical, because it cleans to `.`.
- On Windows a path written with slashes is not canonical either, because `Clean` rewrites `a/b` to `a\b`. Code that accepts slash-written input on Windows converts it with `filepath.FromSlash` before the test. `Clean` also leaves the volume name alone, so `C:..` is canonical on Windows and `HasDotDot` is what refuses it.
- `..` and `../dumps` are canonical. Canonical form alone accepts a leading traversal, so pair it with `HasDotDot`.
- Canonical form is not well-formed form. A NUL byte alone does not change the answer: `a\x00b` is canonical and `./a\x00b` is not, exactly as the same two names read without it. Byte validity belongs to the caller, or to the layer that opens the file, where `go/filesafe` refuses a NUL.
- `filepath.Clean` reaches no fixed point on a Windows device spelling. `\??\C:` cleans to `\??\C:.`, which cleans to `\??\C:..`, so a path that has been cleaned once can still report `false`.

The rule for a value a person typed takes both halves, because neither implies the other:

```go
if !pathinside.IsCanonical(dir) || pathinside.HasDotDot(dir) {
    return fmt.Errorf("dump directory %q must be written plainly, without %q", dir, "..")
}
```

## Names, not files

Every check compares names and resolves nothing. A symlink inside the root is still inside it by name, wherever it points, and a path that passes can be swapped between the check and the system call.

That is the right answer for a decision about a name, such as whether a path is yours to handle. It is the wrong one for a decision about access, such as whether an open may succeed. Code that opens, reads, writes, renames or removes through the path wants confinement the runtime enforces. Use [`os.Root`](https://pkg.go.dev/os#Root) through `os.OpenRoot` or `os.OpenInRoot`. Its methods refuse a name or a symlink that leads outside the root, and they close most of the time-of-check to time-of-use gap that a name check cannot see.

Read the limits `os.Root` documents for your platform. On most platforms it holds a descriptor or handle, so it follows the directory if the directory moves. On Plan 9 and `GOOS=js` it holds the directory name instead, so renaming that directory and putting another in its place sends later calls to the new one. On `GOOS=js` symlink validation itself has a time-of-check to time-of-use race. On Unix, `Chmod`, `Chown` and `Chtimes` can act on a link rather than its target if the target is swapped while the call runs.

The two work together. The name check gives an early refusal with a clear message for the operator, and the `os.Root` handle makes the operation itself safe within those limits.

## Case on Windows

Case is the one place `Root.Contains` is not byte-exact. It calls `filepath.Rel`, which compares path components without regard to case on Windows and byte for byte on Unix and Plan 9. So `Root("/srv/Data").Contains("/srv/data/x")` is `false` on Linux and `true` on Windows. The `filepath.Rel` documentation does not state this, so it is stated here. This package neither adds that folding nor removes it.

On Windows the folding is the Go toolchain's simple Unicode case folding, not the volume's own uppercase table. When the fold table grows, containment accepts more names, never fewer, which is the direction a containment bug takes. The fold table is the one the Go release ships, so a newer Go can fold more pairs. Go 1.27's Unicode 17 tables, for example, fold `U+FB05` with `U+FB06`, `U+0390` with `U+1FD3`, and `U+03B0` with `U+1FE3`, so containment on Windows treats each pair as one name.

Case folding does not affect `RelEscapes`, `HasDotDot` or `IsCanonical` on any platform. They compare against the literal `..`, whose characters have no case-fold partners. Their separator handling still follows the platform, as the `HasDotDot` and `IsCanonical` sections above describe.
