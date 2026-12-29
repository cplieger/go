# How the pinned rules move

This page is for a maintainer reviewing a rule refresh, or a consumer wondering when the rules change.

## The files

The module `secretscan/internal/gen` keeps gitleaks' `config/gitleaks.toml` byte for byte, gzipped, in `pinned/gitleaks.toml.gz`, and generates `rules_gen.go` from it. The header of `rules_gen.go` names the gitleaks tag, its commit, the file's `minVersion` and the SHA-256 of the uncompressed file. The upstream file allowlists sample keys that GitHub's secret scanning would flag, and scanning reads neither gitleaks' `gitleaks:allow` marker nor a path exclusion. So the pin is stored compressed, and the generator writes each string a provider rule matches as a concatenation of parts none of which a provider rule matches. A rule that wants a delimiter around its token would miss a sample an allowlist wraps in regex syntax, such as `^<sample>$`, so each string is also checked with its regex anchors, escapes and metacharacters blanked, and again with a bare `.` kept, since some tokens hold one (`SG.` opens SendGrid's). A test fails when a committed generated file (`rules_gen.go`, the gzip or `testdata/golden.json`) holds a string a provider rule matches, either way. `go build` reads only committed files, and the generator's own module keeps its TOML parser out of your module graph. After a change to the generator, `UPDATE_RULES=1 go test -run ^TestRulesGenIsGenerated$ .` in `secretscan/internal/gen` re-renders `rules_gen.go` from the committed gzip; the test refuses to write under CI.

## The refresh

`go run ./refresh` in `secretscan/internal/gen` moves the pin to the latest gitleaks release, or to the one `-release` names. It:

1. downloads the new release's `config/gitleaks.toml`, stores it gzipped and regenerates `rules_gen.go`;
2. copies the module to a temporary directory with the new files, re-records `testdata/golden.json` there with a build of the new rules (`UPDATE_GOLDEN=1 go test -run ^TestGolden$ .`), and runs the parity test (`go test -v -run ^TestParity$ .`) with that release's gitleaks CLI, checked against its published checksums. The refresh names the CLI by absolute path in `SECRETSCAN_GITLEAKS` and the tag it must report in `SECRETSCAN_GITLEAKS_VERSION`; with those set, the test fails, never skips, when the file is missing or not executable or when `gitleaks version` reports another release. The CLI runs with no inherited environment variable, only a `PATH` naming its own directory and an empty `HOME`, in a directory holding only its config. It still runs as the same user as the refresh, so it can read the environment of every process above it: the refresh sends no credential, its GitHub API reads being public, the `go` processes it starts get no `GITHUB_TOKEN` or `GH_TOKEN`, and the workflow step gives the refresh no token;
3. with `-out <dir>`, writes the proposal that cplieger/ci's community data refresh opens a pull request from.

It proposes nothing, and fails, when the new file holds a key or rule class this package does not know, when a regex does not compile under Go's `regexp`, when the parity test skips or does not run (its output holds no `--- PASS: TestParity` line), when the gitleaks CLI disagrees with a re-recorded answer or changes a staged generated file while it runs, or when a generated file it would propose holds a string a provider rule matches. Without a token its GitHub API reads share the runner IP's unauthenticated rate limit of 60 requests an hour; a run that spends it fails naming the reset time, and a rerun after it recovers.

Outside the refresh, a plain `go test` in `secretscan` runs the parity test with the gitleaks CLI on `PATH`, which must report the tag `rules_gen.go`'s header names. With no gitleaks on `PATH` the test skips: the recorded answers are then not checked against the gitleaks CLI, and `TestGolden` only holds `Match` to `testdata/golden.json`.

A monthly workflow, `.github/workflows/community-data-refresh.yaml`, runs it on `dev`. The pull request waits for CI and for a person to merge it; the job never merges. Its body names each new and removed rule and each changed answer, by case name and old and new rule id, never by case text. A new rule keeps CI red until the reviewer adds its true case to the tests.

## The pull request's type

A refresh that adds rules is titled `feat(secretscan): ...` and releases a minor version; one that only changes recorded answers is titled `fix(secretscan): ...` and releases a patch. The refresh sets the title, so the reviewer does not choose it.

## Two gitleaks pins

cplieger's CI pins the gitleaks CLI it scans repositories with, and bumps it soon after each release. secretscan's pin moves only through this reviewed pull request, so the two can differ on purpose: a CI scan that misses a rule can let a committed secret through, while a `Match` that misses one costs only a warning, and an unattended bump would change a published library's answers.

Each refresh run prints one line naming secretscan's pinned release, the newest gitleaks release and the CI's pinned version, with how many releases and days secretscan's pin trails each, and the pull request body carries the same line. A gap of one release is reported plainly; a larger one is marked `WARNING`.
