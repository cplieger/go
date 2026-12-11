# Import rules

This page describes what `importrules.Check` checks, for a developer writing an app's import rules or reading a failure.

## Patterns

A pattern starting `./` is a path inside the module (`./internal/store`), `.` is the module's root package, and any other pattern is an import path (`os/exec`, `github.com/cplieger/bolttable`). A pattern ending `/...` matches that path and every path beneath it. A group of packages is a plain `[]string` of patterns in your test, spread into the call.

## Rules

| Rule | Refuses |
| --- | --- |
| `OnlyFrom(target, importers...)` | a direct import of a package matching `target` by a module package that matches none of `importers`; with no importers, by any module package |
| `NotFrom(target, importers...)` | a direct import of a package matching `target` by a module package that matches one of `importers` |
| `OnlyImports(pkg, allowed...)` | a direct import, by a module package matching `pkg`, of a package that matches none of `allowed`. The standard library is always allowed, and so is a package matching `pkg` |
| `NeverReach(target, from...)` | a module package matching one of `from` whose dependency closure contains a package matching `target` |

A package matching a target never violates a rule by importing itself or its own subpackages.

Three modifiers refine a rule:

- `Production()` exempts `_test.go` files and test variants. Without it, a test-only import counts, so `NeverReach` refuses a retired module that only a test still reaches.
- `InDependencies()` extends an `OnlyFrom` or `NotFrom` rule from the module's own packages to every non-standard package of each build's closure, so `OnlyFrom("go.etcd.io/bbolt/...", "github.com/cplieger/bolttable/...").InDependencies()` keeps bbolt behind bolttable everywhere. `Check` refuses it on `NeverReach` and `OnlyImports`, which read the module's own packages.
- `Because(reason)` prints the reason with each violation.

Module scope is the default because most rules are about your own code: a dependency you do not control may import the same target.

## Builds

`Check` finds the module from the test's working directory with `go env GOMOD` and runs `go list -e -deps -test -json ./...` once per build, with `GOWORK=off` so a `go.work` cannot hide what your consumers see. The default build is `GOOS=linux` with no tags, whatever the host. `WithTags(tags...)` adds a Linux build with those tags, and `WithGOOS(goos...)` adds an untagged build for each OS.

`OnlyFrom`, `NotFrom` and `OnlyImports` also run over every `.go` file the `./...` pattern covers, parsing imports only, whatever the file's build constraints. A file behind a tag or for another OS is checked even with no build that selects it.

`NeverReach` reads each listed build's closure and nothing else. A reach whose first edge sits in a file no listed build selects, such as a `_windows.go` file on the default build, is not seen. If you ship or test a build for another OS or tag, list it.

`go test` caches a pass on the files and environment variables the test process reads. `Check` reads `go.mod`, `go.sum`, `GOFLAGS`, `GOARCH`, `CGO_ENABLED` and `GOEXPERIMENT` itself, so a requirement bump or a changed flag reruns the test, and its source walk makes a new file rerun it too.

## Stale patterns

Each importer pattern of `OnlyFrom` and `NotFrom`, each `from` pattern of `NeverReach` and the `pkg` pattern of `OnlyImports` must match a package the rule checks: a module package, or, with `InDependencies()`, any non-standard package of a build's closure. A pattern that matches nothing is reported with the rule's position, since a rule whose package was renamed would otherwise pass forever. A target may match nothing, because a retired path or a library not yet adopted is the point of the rule.

## What a failure looks like

Each violation is one test error, sorted:

```text
internal/server imports internal/healthmark (OnlyFrom .: only the root starts and stops the health owner)
internal/store imports golang.org/x/sync/errgroup (OnlyImports)
internal/align reaches internal/store through internal/view (NeverReach, production)
rules[2] (NeverReach): pattern ./internal/gone/... matches no package the rule checks
```

A `NeverReach` violation names one shortest import path, so the edge to cut is findable.

These stop the test with `t.Fatalf`:

- no rule, the zero `Rule`, an empty pattern, a `NeverReach` with no `from`, a `NotFrom` with no importer, or `InDependencies()` on a `NeverReach` or `OnlyImports` rule;
- `go` missing from `PATH`, or a working directory in no module;
- `go list` exiting non-zero, or a module package or a package the module reaches that fails to load;
- a source file the walk cannot parse.

A package only a `testdata` fixture reaches is never listed, because `./...` leaves `testdata` out.
