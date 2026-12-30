# urlform

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/core/urlform.svg)](https://pkg.go.dev/github.com/cplieger/go/core/urlform) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=core%2Fgo.mod)](https://github.com/cplieger/go/blob/main/core/go.mod)

urlform tells your Go code which host a browser opens for an untrusted URL, or that it cannot vouch for one, before you publish or match the link. It also checks single parts of a URL: a path, a host name and an origin. It supports Linux only.

Go's `net/url` and a browser can read the same URL differently. For example, a browser drops embedded tabs and newlines, reads a backslash as a slash and opens a schemeless `host/x` at `host`. Code that trusts Go can then link to a host it never checked. urlform uses only the standard library and is licensed under Apache-2.0.

## Why use it

urlform is built for Go programs that show untrusted URLs to people as links, that decide which site a link points to, that write an address into a log, or that check a path, a host name or an origin from a request or a setting.

- `Classify` puts every string in exactly one of seven classes and never returns an error.
- It reports the host a browser opens for `https:/host/x`, `/\host/x` and the Go string `"https://anime\tbytes.tv"`.
- `Domain.Matches` refuses `evilnyaa.si` and `nyaa.si.evil.example` for the domain `nyaa.si`, and `IsASCIIHost` refuses a lookalike host.
- `IsHTTPLink` refuses `https://github.com@evil.example/`, which reads like one site and opens another. Its cases stand in a file that a check in another language can run too.
- `LogOrigin` and `LogURL` write an address without the password in it, also for `http://bob:12/x@host/`, where every parser reads the host `bob`.
- `RawQueryNames` finds `apikey` in `apikey=SECRET;foo=x`, a pair `url.ParseQuery` drops.
- `CheckSegments` finds `..`, `%2e%2e` and `..%2F` in a path, and names what it found.
- `ParseOrigin` reads `https://app.example/` and `HTTPS://App.Example:443` as the same origin.
- `IsHTTPLink` is its one verdict on a whole URL. Everything else is a fact, and your code sets the policy.
- 29 test cases pin the browser readings, 17 of them from the browsers' shared [web-platform-tests](https://github.com/web-platform-tests/wpt).

Consider [whatwg-url](https://github.com/nlnwa/whatwg-url) if you need a complete [WHATWG URL](https://url.spec.whatwg.org/) parser in Go, with canonicalization profiles. urlform does not check a URL your own program fetches. For that, consider [ssrf](https://github.com/cplieger/go/tree/main/ssrf) by the same author, which refuses private addresses and checks every address at connect time.

## Install

```sh
go get github.com/cplieger/go/core@latest
```

## Usage

Decide whether to publish a link:

```go
f := urlform.Classify(raw)
switch {
case f.IsHTTPLink():
	return f.Trimmed, true
case f.Class == urlform.ClassRelative:
	return base + f.Trimmed, true // rooted path, no host of its own
}
return "", false
```

Write an address into a log line:

```go
log.Info("webhook sent", "to", urlform.LogOrigin(setting)) // scheme, host and port
log.Info("feed read", "from", urlform.LogURL(feed))        // the path as well, where it is no secret
```

Match the host against known domains, and refuse a host you cannot vouch for:

```go
f := urlform.Classify(raw)
if f.Host == "" || !urlform.IsASCIIHost(f.Host) {
	// no host evidence, or homograph territory: fail closed
	return nil, false
}
for domain, tracker := range knownDomains {
	if urlform.Domain(domain).Matches(f.Host) {
		return tracker, true
	}
}
return nil, false
```

Read the parameter names of a raw query, including the ones the parsed view drops:

```go
for name := range urlform.RawQueryNames(u.RawQuery) {
	if isCredentialParam(name) { // the caller's predicate, and its fail direction
		return true
	}
}
```

Compare two spellings of one destination:

```go
f := urlform.Classify(raw)
if p := f.NormalizedPath(); p == "" || !strings.HasPrefix(p, "/beat/") {
	return errOutsideNamespace // "/beat/api/../../ghost" resolves out of the namespace
}
```

Compare the page that sent a request with the origins from a setting:

```go
allowed, err := urlform.ParseOrigin(setting) // a person may copy it with a slash at its end
if err != nil {
	return err // names the fault, never the value
}
if sent, err := urlform.ParseOrigin(r.Header.Get("Origin")); err != nil || sent != allowed {
	return errForeignPage
}
```

Refuse a path that can leave its prefix:

```go
if refusal := urlform.CheckSegments(u.EscapedPath()); refusal != "" {
	return fmt.Errorf("the path is refused: %s", refusal) // dot_segment, encoded_separator or bad_escape
}
link := u.String() // what was checked, not the raw text
```

`RawQueryPairs` walks the same query with each value. [How urlform reads a URL](docs/contract.md#query-names-and-values) shows it.

## API

- `Classify` returns a `Form`, which holds the `Class` and the facts a browser sees: `Trimmed`, `Host`, `Scheme`, `Port`, `HasBackslash`, `HasTabOrNewline`, `HasUserInfo`, `HasHiddenUserInfo` and `HostUnrecoverable`.
- `Class` is one of `ClassEmpty`, `ClassMalformed`, `ClassAbsolute`, `ClassHiddenHost`, `ClassProtocolRelative`, `ClassSchemelessHost` and `ClassRelative`. Its `String` is a word for a log line, such as `hidden_host`.
- `Form.NormalizedPath` returns the path a browser resolves, with dot segments removed.
- `Form.IsHTTPLink` says whether an address can be shown as a link.
- `LogOrigin` and `LogURL` write an address into a log line.
- `IsASCIIHost`, `FoldHostASCII` and `Domain` with its `Matches` method check host evidence. `EqualASCIIFold` compares a string with a fixed ASCII token, such as a query parameter name.
- `RawQueryNames` and `RawQueryPairs` walk a raw query without the parsed map.
- `CheckSegments` returns a `SegmentReason` for an escaped path, and `IsCanonicalPath` says whether `http.ServeMux` has nothing to clean in the path of a request.
- `CheckHostname` returns a `HostnameReason` for a host name.
- `ParseOrigin` and `OriginOf` return an `Origin`, which holds a scheme, a host and a port and compares with `==`. `ParseOrigin`'s error is an `*OriginError`, whose `Reason` is an `OriginReason`.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/core/urlform).

## It reads the string as the browser does

Before it parses, `Classify` cleans the string as a browser does. It removes every embedded tab and newline and trims control characters and whitespace from both ends. `Trimmed` holds that clean string, and `HasTabOrNewline` records that something was removed. For the parse, it then reads a backslash as a slash in the `http`, `https`, `ws`, `wss`, `ftp` and `file` schemes and in strings with no scheme, as the URL standard does. After any other scheme a backslash stays an ordinary character, because a browser keeps it. `Trimmed` keeps every backslash as written, and `HasBackslash` lets a publisher refuse it.

Host and token comparisons fold only the letters A to Z. `strings.ToLower` turns U+212A KELVIN SIGN into `k`, so a lookalike host becomes ASCII before `IsASCIIHost` checks it. `strings.EqualFold` matches U+017F LONG S to `s`, so a lookalike token compares equal to an ASCII one.

[How urlform reads a URL](docs/contract.md) gives the full contract of each class, fact and helper.

## Unsupported by design

urlform parses with `net/url` and then applies the browser readings described above. It is not a full WHATWG parser, and it leaves these out:

- IDNA and punycode mapping. A non-ASCII host stays raw so `IsASCIIHost` can refuse it, and `IsHTTPLink` accepts letters outside ASCII without a look at what a browser makes of them.
- Percent-encoding normalization.
- Port range checks in `Classify`. `Port` reports `99999` for `https://host:99999/x`, and the caller checks the range.
- Host validation beyond what `net/url` accepts. `Classify` reports the host as it stands, and `CheckHostname` judges it.
- Control characters inside the string other than tab and newline, which `net/url` rejects.
- The drive-letter rules of the `file` scheme.

## Documentation

- [How urlform reads a URL](docs/contract.md) gives each class, fact and helper in full, for code that relies on an edge case.
- [Upgrading](docs/migrating.md) lists what each change asks you to edit.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](../LICENSE).

Third-party attributions are in [THIRD_PARTY_NOTICES.md](../THIRD_PARTY_NOTICES.md).
