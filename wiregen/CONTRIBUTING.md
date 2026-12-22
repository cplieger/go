# Contributing to wiregen

The [shared rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) for commits, releases, dependencies and checks apply here.

## Checks

Run the Go checks on Linux, the only system wiregen supports. `go test ./...` runs generated decoders, so it needs Node.js on `PATH`, which runs TypeScript by stripping its types, at a release with `module.registerHooks`, which the test harness needs: 22.15 or later on the 22 line, or 23.5 or later. `go test -tags integration ./...` also type-checks the generated files and runs them against `@cplieger/httpwire` and `fast-check`. It needs `npm` on `PATH` as well: the test binary runs `npm ci --include=dev` once in a temporary directory to install the packages `_ts/package-lock.json` pins, and type-checks with the `tsc` that lockfile pins. Those packages take Node.js `^22.22.0 || >=24.8.0`, as the lockfile's engines read. `_ts` sits outside `testdata/` so that Renovate keeps those packages current, and Go's `./...` patterns skip a folder whose name starts with `_`. `.go-test-tags` names the `integration` tag, so CI runs this build too.

After a change that alters the generated TypeScript on purpose, regenerate the golden files in `testdata/golden/` instead of editing them by hand:

```sh
go test -run TestGolden -update
```

`-update` is refused when `CI` is set, so CI only compares the goldens. Review the regenerated files under `testdata/golden/` before you commit them. The diff shows how the change alters the generated TypeScript and the OpenAPI document. `testdata/golden/table/` holds every file one `Generate` writes for the fixture table, so the set imports itself.
