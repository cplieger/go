# Contributing to apptest

The [shared rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) for commits, releases, synced files and checks apply here.

## Rules

- Each import-rule case lives in the planted modules under `importrules/testdata`, whose module files are named `go.mod.planted`. A file named `go.mod` there would make the directory a module of its own, which the module zip leaves out, so the self-test would fail wherever apptest is tested from the module cache. The test copies each tree and renames the file.
- A LogQL shape a shipped rule file uses gets a planted case in `alertrules/logql_test.go` before the reader accepts it. An expression the reader does not understand must fail the check, never pass.
- A change to a check updates `docs/import-rules.md` or `docs/alert-rules.md` in the same change.
