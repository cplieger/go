# Contributing to wiregen

The [shared rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) for commits, releases, dependencies and checks apply here.

## Checks

`go test ./...` runs generated decoders, so it needs Node.js 22.6 or later on `PATH`, which runs TypeScript by stripping its types. `go test -tags integration ./...` also type-checks the generated files and runs them against `@cplieger/httpwire`. It needs `npm` on `PATH` as well: the test binary installs `testdata/ts/package-lock.json` once with `npm ci` into a temporary directory, and type-checks with the `tsc` that lockfile pins. `.go-test-tags` names the `integration` tag, so CI runs this build too.

After a change that alters the generated TypeScript on purpose, regenerate the golden files in `testdata/golden/` instead of editing them by hand:

```sh
go test -run TestGolden -update
```

`-update` is refused when `CI` is set, so CI only compares the goldens. Review the regenerated files under `testdata/golden/` before you commit them. The diff shows how the change alters the generated TypeScript and the OpenAPI document. `testdata/golden/table/` holds every file one `Generate` writes for the fixture table, so the set imports itself.
