# How the pinned rules move

This page is for a maintainer reviewing a rule refresh, or a consumer wondering when the rules change.

## The files

The module `secretscan/internal/gen` keeps gitleaks' `config/gitleaks.toml` byte for byte, gzipped, in `pinned/gitleaks.toml.gz`, and generates `rules_gen.go` from it. The header of `rules_gen.go` names the gitleaks tag, its commit, the file's `minVersion` and the SHA-256 of the uncompressed file. The upstream file allowlists sample keys that GitHub's secret scanning would flag, and scanning reads neither gitleaks' `gitleaks:allow` marker nor a path exclusion. So the pin is stored compressed, and the generator writes each string a provider rule matches as a concatenation of parts none of which a provider rule matches. A test fails when either committed file holds a string a provider rule matches. `go build` reads only committed files, and the generator's own module keeps its TOML parser out of your module graph.

## The refresh

`go run ./refresh` in `secretscan/internal/gen` moves the pin to the latest gitleaks release, or to the one `-release` names. It:

1. downloads the new release's `config/gitleaks.toml`, stores it gzipped and regenerates `rules_gen.go`;
2. copies the module to a temporary directory with the new files, re-records `testdata/golden.json` there with a build of the new rules (`go generate -run TestGolden .`), and runs the parity test with that release's gitleaks CLI, checked against its published checksums;
3. with `-out <dir>`, writes the proposal that cplieger/ci's community data refresh opens a pull request from.

It proposes nothing, and fails, when the new file holds a key or rule class this package does not know, when a regex does not compile under Go's `regexp`, or when the gitleaks CLI disagrees with a re-recorded answer.

A monthly workflow, `.github/workflows/community-data-refresh.yaml`, runs it on `dev`. The pull request waits for CI and for a person to merge it; the job never merges. Its body names each new and removed rule and each changed answer, by case name and old and new rule id, never by case text. A new rule keeps CI red until the reviewer adds its true case to the tests.

## The pull request's type

A refresh that adds rules is titled `feat(secretscan): ...` and releases a minor version; one that only changes recorded answers is titled `fix(secretscan): ...` and releases a patch. The refresh sets the title, so the reviewer does not choose it.

## Two gitleaks pins

cplieger's CI pins the gitleaks CLI it scans repositories with, and bumps it soon after each release. secretscan's pin moves only through this reviewed pull request, so the two can differ on purpose: a CI scan that misses a rule can let a committed secret through, while a `Match` that misses one costs only a warning, and an unattended bump would change a published library's answers.

Each refresh run prints one line naming secretscan's pinned release, the newest gitleaks release and the CI's pinned version, with how many releases and days secretscan's pin trails each, and the pull request body carries the same line. A gap of one release is reported plainly; a larger one is marked `WARNING`.
