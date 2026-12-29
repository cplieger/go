# Third-party notices

## secretscan

One file here carries third-party content: `rules_gen.go`, whose rules are generated from gitleaks' rule file. That project's license is reproduced below.

The matching code in `secretscan.go` includes none of gitleaks' code, but follows its design closely: `detectRule` in `detect/detect.go` for how a rule's match, secret, entropy and allowlists are judged, `location` in `detect/location.go` for a finding's line, and `shannonEntropy` in `detect/utils.go`.

### gitleaks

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

## urlform

One file here carries third-party content: the conformance corpus `testdata/whatwg-fixtures.json`, 17 of whose 29 rows derive from the web-platform-tests URL test data. That project's license is reproduced below.

The classifier itself is written against the WHATWG URL Standard and Go's `net/url`. A specification and the standard library owe no attribution of this kind, so no other upstream is named here.

### web-platform-tests

<https://github.com/web-platform-tests/wpt>

The rows marked `"source": "wpt"` take their input string and their `wpt` field, the browser truth each row pins against, from `url/resources/urltestdata.json` at commit `181476aa16e8`. The corpus records that pin in its own `provenance` field (`testdata/whatwg-fixtures.json:2`), and `fixtures_test.go:64` is the test that reads it. The urlform facts beside each input are this library's own, vetted by hand against the WHATWG reading rather than regenerated from the upstream corpus; the rows marked `"source": "hand"` carry no upstream content at all.

```text
## The 3-Clause BSD License

Copyright © web-platform-tests contributors

Redistribution and use in source and binary forms, with or without modification, are permitted provided that the following conditions are met:

1. Redistributions of source code must retain the above copyright notice, this list of conditions and the following disclaimer.
2. Redistributions in binary form must reproduce the above copyright notice, this list of conditions and the following disclaimer in the documentation and/or other materials provided with the distribution.
3. Neither the name of the copyright holder nor the names of its contributors may be used to endorse or promote products derived from this software without specific prior written permission.

THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS "AS IS" AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT LIMITED TO, THE IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR A PARTICULAR PURPOSE ARE DISCLAIMED. IN NO EVENT SHALL THE COPYRIGHT HOLDER OR CONTRIBUTORS BE LIABLE FOR ANY DIRECT, INDIRECT, INCIDENTAL, SPECIAL, EXEMPLARY, OR CONSEQUENTIAL DAMAGES (INCLUDING, BUT NOT LIMITED TO, PROCUREMENT OF SUBSTITUTE GOODS OR SERVICES; LOSS OF USE, DATA, OR PROFITS; OR BUSINESS INTERRUPTION) HOWEVER CAUSED AND ON ANY THEORY OF LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY, OR TORT (INCLUDING NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE OF THIS SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.
```
