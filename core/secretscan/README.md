# secretscan

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/core/secretscan.svg)](https://pkg.go.dev/github.com/cplieger/go/core/secretscan) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=core%2Fgo.mod)](https://github.com/cplieger/go/blob/main/core/go.mod)

secretscan tells your Go code whether a string someone is about to post, save or send looks like a credential, and names the gitleaks rule that matched, so you can warn before the secret is shared.

It judges one string in memory with the content rules of [gitleaks](https://github.com/gitleaks/gitleaks) at the release pinned in [the header of `rules_gen.go`](rules_gen.go#L3), generated into Go. It uses only the standard library and is licensed under Apache-2.0.

## Why use it

secretscan is built for a Go service that accepts free text, such as a message, a comment or a prompt, and wants to warn its writer about a pasted token.

- It names the rule, such as `github-pat` or `aws-access-token`, so the warning can say what to rotate.
- When several rules match, the answer is the specific one: every rule whose id does not contain `generic`, in gitleaks' order, comes before `generic-api-key`.
- The answer is a rule id: it returns no input bytes, measured length or offset. An id names a shape, and some shapes fix the match's length, so show the id to the text's author only and log a generic warning ([what the answer reveals](docs/matching.md#what-the-answer-reveals)).
- A text cannot switch off its own warning: gitleaks' inline `gitleaks:allow` marker is ignored.
- A test runs every recorded case through the gitleaks CLI of the pinned release, so the answers agree with gitleaks on the same rules.

Use the gitleaks CLI itself to scan files, directories or git history: it keeps the rules that need a file path, decodes encoded text and reads `.gitleaksignore`, and secretscan does none of those.

## Install

```sh
go get github.com/cplieger/go/core@latest
```

## Usage

```go
if rule, ok := secretscan.Match(post.Body); ok {
    warnings = append(warnings, "the body looks like a credential ("+rule+")")
}
```

`Match` reads at most the first `MaxInput` bytes (64 KiB) of its argument. A secret that starts past the cut is not found, and one that crosses it is judged on its part before the cut. So check `len(s) > MaxInput` and treat the answer on an oversized input as partial. When the whole text must be covered, use a streaming scanner such as `gitleaks stdin`.

## API

- `Match(s) (rule string, ok bool)` reports whether s looks like a credential and, when it does, the id of the rule that matched. It returns no error and is safe for concurrent use.
- `MaxInput` is the most bytes of s that `Match` reads.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/core/secretscan).

## Cost and limits

- **Time grows with the input's length.** `Match` lowercases the input once and runs only the rules whose keyword appears in it. A few KiB of prose takes a few milliseconds. The worst case is text built from every rule's keywords, which runs all 217 rules. A stress measurement that forced every rule over such text took about 190 ms per KiB on one modern desktop core, about 12.4 s for a full 64 KiB; it ran each rule's regex directly, not through `Match`. `go test -run '^$' -bench BenchmarkMatch` times `Match` itself on 4 KiB that matches nothing. For an unauthenticated writer, bound the input far below `MaxInput`: at that rate a 4 KiB field can cost about 0.75 s of one core.
- **Memory is held for the life of the process.** The first call compiles the rules, about 2.6 MiB, and they stay in memory after it.
- **False positives come from `generic-api-key`.** Of 3,000 Markdown notes written by coding agents, each under 64 KiB, 3 matched, all false and all `generic-api-key`: a 40-character git commit id after a key-like word, and file and branch names. Treat an answer as a warning to show, never a reason to refuse the text.
- **One rule per call.** A warning names the first rule that matched, never every secret in the text.

## How the rules move

The rules come from gitleaks' `config/gitleaks.toml` at the release the header of [`rules_gen.go`](rules_gen.go#L3) names, pinned in this repository. A monthly job proposes a move to a newer gitleaks release as a pull request, with every new rule and every changed answer named in its body, and a person reviews and merges it: the job never changes the rules on its own. A pull request that adds rules is released as a minor version, and one that only changes answers as a patch. [How the pinned rules move](docs/refresh.md) gives the details.

## Documentation

- [How Match decides](docs/matching.md) gives the match order, each step a rule passes and what is left out of gitleaks.
- [How the pinned rules move](docs/refresh.md) covers the refresh job, what stops it and how its pin relates to the gitleaks CLI that cplieger's CI runs.

## Contributing

Issues and pull requests are welcome. The [shared contributing rules](https://github.com/cplieger/.github/blob/main/CONTRIBUTING.md) apply.

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](../LICENSE).

Third-party attributions are in [THIRD_PARTY_NOTICES.md](../THIRD_PARTY_NOTICES.md).
