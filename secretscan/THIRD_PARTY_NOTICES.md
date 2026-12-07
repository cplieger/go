# Third-party notices

One file here carries third-party content: `rules_gen.go`, whose rules are generated from gitleaks' rule file. That project's license is reproduced below.

The matching code in `secretscan.go` includes none of gitleaks' code, but follows its design closely: `detectRule` in `detect/detect.go` for how a rule's match, secret, entropy and allowlists are judged, `location` in `detect/location.go` for a finding's line, and `shannonEntropy` in `detect/utils.go`.

## gitleaks

<https://github.com/gitleaks/gitleaks>

`rules_gen.go` holds the id, regex, keywords, entropy, secret group and allowlist regexes and stopwords of each content rule in gitleaks' `config/gitleaks.toml`, at the release and commit its header names. The module `internal/gen` keeps that file byte for byte, gzipped, in `internal/gen/pinned/gitleaks.toml.gz`.

```text
MIT License

Copyright (c) 2019 Zachary Rice

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```
