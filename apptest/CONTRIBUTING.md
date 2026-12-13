# Contributing to apptest

The [shared rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) for commits, releases, synced files and checks apply here.

## Rules

- Each import-rule case lives in the planted modules under `importrules/testdata`, whose module files are named `go.mod.planted`. A file named `go.mod` there would make the directory a module of its own, which the module zip leaves out, so the self-test would fail wherever apptest is tested from the module cache. The test copies each tree and renames the file.
- A LogQL shape a shipped rule file uses gets a planted case in `alertrules/logql_test.go` before the reader accepts it. An expression the reader does not understand must fail the check, never pass.
- A change to a check updates `docs/import-rules.md` or `docs/alert-rules.md` in the same change.

## One module

apptest is one module holding `alertrules` and `importrules`. Go links only the packages a test imports, and both packages are test-only, so no consumer needs to be without either one. A part gets its own module only once a consumer must be without it, which goes to an issue first.

These repos take apptest, read from each repository's default branch in December 2026:

- `alertrules`: cert-converter, docker-fclones-scheduler, docker-nut-upsd, docker-renovate-scheduler, knell, manade, pg-autodump, plex-exporter, plex-language-sync and subflux.
- `importrules`: subflux, together with `alertrules`, and toolbelt.

Re-read the list before a change a consumer could notice.
