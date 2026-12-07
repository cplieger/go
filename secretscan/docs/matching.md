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

## A match on the last line

gitleaks' location code ([`detect/location.go`](https://github.com/gitleaks/gitleaks/blob/v8.30.1/detect/location.go)) takes a match on an unterminated final line, one with no newline after it, to start its line at the beginning of the input, and `Match` keeps that to answer as gitleaks does. So a line allowlist, which at v8.30.1 only `generic-api-key` has, is judged on everything before the match as well as its own line: an import statement earlier in the text can silence a key on the final line. A caller that needs the final line judged on its own calls `Match` again on the text after the last newline.

## What the answer reveals

`Match` returns a rule id and a boolean: no input bytes, measured length or offset. The id still says something about the match, because it names a shape: `github-pat` matches exactly 40 bytes, and a rule for a fixed public prefix names the prefix it saw. Show the id to the text's author, who can act on it, and log or broadcast only a generic warning.

## Left out of gitleaks

- **Rules with a `path`**, 5 at v8.30.1: `freemius-secret-key`, `hashicorp-tf-password`, `kubernetes-secret-yaml`, `nuget-config-password` and `pkcs12-file`. A string has no path to match. `rules_gen.go`'s header lists them for the pinned release.
- **Allowlist `paths` and `commits`.** An allowlist that needs every condition to hold (`condition = "AND"`) and names a path or commit never holds on a string, so it is left out whole.
- **Decoding.** gitleaks can decode base64, hex and percent-encoded text and scan the result; `Match` judges the text as written.
- **The `gitleaks:allow` marker, `.gitleaksignore` and baselines.** A text cannot switch off its own warning.

## Input bound

`Match` reads the first `MaxInput` bytes, 64 KiB. Matching line by line instead would change answers, since many rules span a newline. A secret that starts past the cut is not found, and one that crosses it is judged on its part before the cut, which can miss it or, where a rule wants a word boundary, find a match the whole text does not hold. So check `len(s) > MaxInput` and treat the answer on an oversized input as partial.

Calling `Match` on consecutive pieces does not close the gap: a secret split between two pieces is whole in neither, and no fixed overlap covers a private key, whose rule allows a body of any length. When the whole text must be covered, use a streaming scanner such as `gitleaks stdin`.
