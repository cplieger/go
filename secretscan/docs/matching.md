# How Match decides

This page is for a developer who wants to know why `Match` answered what it did. It follows gitleaks' `detectRule` in [`detect/detect.go`](https://github.com/gitleaks/gitleaks/blob/v8.30.1/detect/detect.go) for one string with no file path.

## The order

`Match` answers the first rule that matches, in a fixed order: every rule whose id does not contain `generic`, in the order of gitleaks' file (sorted by id), then those whose id does, which today is only `generic-api-key`. gitleaks makes the same choice when it reports: its `filter` drops a generic finding when a specific rule found the same secret. So `api_key = "<a GitHub token>"`, which both `generic-api-key` and `github-pat` match, answers `github-pat`.

## The steps

A rule matches when:

1. The lowercased input contains one of its keywords. A rule with no keywords always runs.
2. Its regex matches. The match is trimmed of newlines, and the regex runs again over it to find the secret: group `secretGroup` when the rule sets one, else the first non-empty group, else the whole match.
3. When the rule sets `entropy`, the secret's Shannon entropy is above it.
4. No allowlist holds, the global one first, then the rule's. An allowlist regex tests the secret, the match or the match's line, as its `regexTarget` says. An allowlist's regexes are tried as one alternation, as gitleaks joins them, so a bare `(?i)` in one makes the regexes after it case-insensitive too. A stopword holds when the lowercased secret contains it.

A match that fails step 3 or 4 moves on to the rule's next match, then to the next rule.

## Left out of gitleaks

- **Rules with a `path`**, 5 at v8.30.1: `freemius-secret-key`, `hashicorp-tf-password`, `kubernetes-secret-yaml`, `nuget-config-password` and `pkcs12-file`. A string has no path to match. `rules_gen.go`'s header lists them for the pinned release.
- **Allowlist `paths` and `commits`.** An allowlist that needs every condition to hold (`condition = "AND"`) and names a path or commit never holds on a string, so it is left out whole.
- **Decoding.** gitleaks can decode base64, hex and percent-encoded text and scan the result; `Match` judges the text as written.
- **The `gitleaks:allow` marker, `.gitleaksignore` and baselines.** A text cannot switch off its own warning.

## Input bound

`Match` reads the first `MaxInput` bytes, 64 KiB. Matching line by line instead would change answers, since many rules span a newline, so a longer text is split by the caller into pieces it calls `Match` on.
