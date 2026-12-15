# Contributing to apptest

The [shared rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) for commits, releases, synced files and checks apply here.

## Rules

- Each import-rule case lives in the planted modules under `importrules/testdata`, whose module files are named `go.mod.planted`. A file named `go.mod` there would make the directory a module of its own, which the module zip leaves out, so the self-test would fail wherever apptest is tested from the module cache. The test copies each tree and renames the file.
- A LogQL shape a shipped rule file uses gets a planted case in `alertrules/logql_test.go` before the reader accepts it. An expression the reader does not understand must fail the check, never pass.
- A change to a check updates `docs/import-rules.md` or `docs/alert-rules.md` in the same change, and a change to the answer file format, the replay or the answer check updates `docs/fixtures.md`.
- Test fixtures hold no real credential: every key, token and id in `fixtures` tests is synthetic.

## One module

apptest is one module holding `alertrules`, `fixtures` and `importrules`. Go links only the packages a test imports, and all three are test-only, so no consumer needs to be without any one.

A consumer importing only `fixtures` compiles `fixtures` (989 lines) and the standard library: `GOWORK=off go list -deps ./fixtures` lists no package from another module, so `alertrules`'s metricsql and yaml and `importrules` are never built for it, and a split would keep no code out of its build. The module graph still records the `go.mod` of each requirement. A part gets its own module only once a consumer must be without it, which goes to an issue first.

These repos take apptest, read from each repository's default branch in December 2026:

- `alertrules`: cert-converter, docker-fclones-scheduler, docker-nut-upsd, docker-renovate-scheduler, knell, manade, pg-autodump, plex-exporter, plex-language-sync and subflux.
- `importrules`: subflux, together with `alertrules`, and toolbelt.
- `fixtures`: arrapi, forgeapi, jellyapi and plexapi, each replacing its own answer format, replay and check with it. subflux may take it for its provider answers.

Re-read the list before a change a consumer could notice.
