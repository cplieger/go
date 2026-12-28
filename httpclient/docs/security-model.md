# Redirects, TLS and redaction

This page is for a developer whose client carries a credential. It covers the redirect policies that decide which hosts receive your custom auth headers, the transport that trusts only your own CA, and the helpers that keep secrets out of logs and errors.

## Redirect policies

Go strips `Authorization`, `Cookie` and `WWW-Authenticate` on a cross-domain redirect, but it forwards custom headers such as `X-Plex-Token` or `X-Api-Key`. A hostile 302 could send that credential to another origin, so pick the policy for each client.

| Policy | Follows |
| --- | --- |
| `DefaultRedirectPolicy` | same-host redirects only, on any port, including an `http` to `https` upgrade on that host. `New` installs it |
| `RefuseAllRedirects` | nothing. It returns `http.ErrUseLastResponse`, so the client hands back the 3xx with a nil error |
| `RedirectPolicy(opts...)` | the hosts its options allow |

`RefuseAllRedirects` is the policy for a client that carries a token to an API that issues no redirects. The 3xx it surfaces is an error under `CheckStatus`.

Every shipped policy refuses an `https` to `http` downgrade, even to an allowed or same-host target, so a redirect never moves an auth header from an encrypted hop to a cleartext one. A request you start over `http` has sent its headers in clear already. The downgrade is judged against every request of the chain, so a call that began over `http` and was moved to `https` is not moved back, and no option allows one. An `http` to `https` upgrade still has to pass the same-host or allowlist check.

`CheckRedirect` is a type alias for the `http.Client.CheckRedirect` function shape, and every shipped policy is one.

net/http sets a `Referer` header on each hop it follows, holding the previous URL with its path and query, or keeps the one you set on the request. A path or query can carry a token, such as a webhook URL's. `DefaultRedirectPolicy` and every `RedirectPolicy` delete `Referer` from each hop they follow, same origin included, before net/http sends it. A program gains nothing from sending it. `RefuseAllRedirects` follows no hop, so it sends none.

### RedirectPolicy options

| Option | Default | Effect |
| --- | --- | --- |
| `WithAllowedHosts(hosts...)` | none | Exact host names allowed as targets |
| `WithAllowedSuffixes(suffixes...)` | none | Domain suffixes allowed, such as `.cdn.example.com` |
| `WithSameHost(bool)` | false | Also allows the original request's own host, on any port and scheme |
| `WithSameOrigin(bool)` | false | Also allows the original request's own origin: its scheme, host and port |
| `WithMaxHops(n)` | 5 | Redirects followed in one request. The next one is refused |
| `WithPreserveMethod(bool)` | false | Refuses a hop that would change the request method |
| `WithSchemes(schemes...)` | not judged | Schemes a hop may use. A hop to any other scheme is refused |
| `WithNext(next)` | none | Your own `CheckRedirect`, run on each hop the policy allows, which the policy then judges again |

With no allowed host, no suffix, no `WithSameHost(true)` and no `WithSameOrigin(true)`, the policy refuses every redirect. Host names compare without regard to ASCII case. An IP address compares by value, so `[2001:db8::a]` and `[2001:db8:0::a]` are one host, and its IPv6 zone compares exactly, so `[fe80::1%25eth0]` and `[fe80::1%25ETH0]` are two hosts. A suffix matches a host name only, never an IP address. A later option overrides an earlier one, so appending `WithSameHost(false)` turns the permission back off.

### Schemes and the hop cap

`WithSchemes(schemes...)` limits the schemes a followed hop may use, matched without regard to ASCII case, and refuses a hop to any other scheme with `RedirectScheme`. It grants no target: a hop still has to pass the allowlist, `WithSameHost` or `WithSameOrigin`. The downgrade rule still holds when both `https` and `http` are listed. An empty entry matches nothing, so `WithSchemes()` with no scheme refuses every hop. Without the option the policy does not judge the scheme, and net/http's own transport sends `http` and `https` only.

`WithMaxHops` is the policy's only hop cap, 5 by default, and `WithSchemes` leaves it as it is. `WithMaxHops(n)` follows n redirects and refuses the next one. net/http's own default, like a wrapper that refuses a hop at `len(via) >= 10`, follows 9, which `WithMaxHops(9)` matches. A policy you chain behind another, such as ssrf's `URLPolicy.RedirectPolicy`, which also follows 9, counts the same hops with its own cap, so the lower of the two stops the chain.

### Your own hook

`WithNext(next)` runs `next` on each hop the policy allows. When `next` answers nil the policy judges the hop again, because `next` can rewrite `req.URL` or `req.Host` and net/http then sends the request, with your custom headers, to wherever they point. A hop the second check refuses fails with the same `*RedirectRefusedError` the first check gives. `next` may not change the URL or the `Host` of the original request, `via[0]`, which the policy compares every hop with. It gets `RedirectOtherOrigin` if it does. A hop the first check refuses never reaches `next`. An error `next` returns, `http.ErrUseLastResponse` included, is returned as it is, but `Unsent` takes it for no proof. `Referer` is deleted before `next` runs and again after it, in every spelling, so `next` neither sees it nor puts it back. `next` grants no target, so a policy with no permission refuses every hop before `next` sees it. A nil `next` means no hook.

### Same origin

`WithSameHost(true)` follows a hop to another port on the same host, and an `http` to `https` upgrade. Another port can be another service, which then receives your custom auth header. `WithSameOrigin(true)` follows a hop to the original host only at its own scheme and port, as RFC 6454 defines an origin. A missing port counts as 80 for `http` and 443 for `https`.

With `WithSameOrigin(true)`, the origin alone decides a hop to the original host, even when `WithSameHost(true)` or `WithAllowedHosts` also names it. Hops to other hosts are still judged by the allowlist and the downgrade rule.

One address can serve several names. A hop that only `WithSameOrigin(true)` or `WithSameHost(true)` allows is therefore refused with `RedirectOtherOrigin` when it would send another `Host` than the original request. This matters when you set a `Host` that differs from the URL's, for example to reach a server by its address. net/http keeps your `Host` when `Location` is relative and drops it when `Location` is a full URL, so the full URL is refused.

### Refusals

Every hard refusal from a shipped policy, by the hop cap, the scheme list, the target permission or the downgrade rule, is a `*RedirectRefusedError`, inside the `*url.Error` that `http.Client` returns. Its `Reason` names the rule: `RedirectNotAllowed`, `RedirectOtherOrigin`, `RedirectDowngrade`, `RedirectTooMany` or `RedirectScheme`. Use `errors.As` and `Reason` to tell them apart, not the error text. Its `Origin` field holds the target's scheme, host and port, never its userinfo, path or query, and only when the peer's own `Location` header carried that authority. net/http resolves a relative `Location` against the request it was given (`net/http/client.go`, `Client.do`), so for `Location: /next` the authority is the one the caller itself asked for: `Origin` is empty there, and `ResolvedOrigin()` answers the origin net/http resolved. A request with no response of its own, one you hand a policy directly, counts as inherited too, because it carries no provenance to read. The redirecting server chose what `Origin` holds, so it is peer-controlled text: the error text names the rule only, such as `refusing scheme downgrade`, and never the origin, and a line that records `Origin`, or that serializes the whole error, records text an upstream chose. The origin is escaped as in a URL, so an IPv6 zone reads `%25` and `url.Parse` reads it back. This error is never transient, so `Do` does not retry it. `RefuseAllRedirects` and a `WithPreserveMethod(true)` refusal return `http.ErrUseLastResponse` instead, so you get the 3xx itself with a nil error.

### Keeping the request method

net/http turns a POST, PUT, PATCH or DELETE into a GET across a 301, 302 or 303 and drops the body, as RFC 9110 section 15.4 and Go issue 18570 describe. Only 307 and 308 carry the method forward. For an API call whose meaning is its method, that turns a write into a read of a URL you never named.

`WithPreserveMethod(true)` refuses such a hop instead. It returns `http.ErrUseLastResponse`, so you get the 3xx with a nil error, and `CheckStatus` reports it as an error, the same pairing `RefuseAllRedirects` uses. The request is never re-sent with the original method.

The comparison is with the original request. A POST kept by a 307 and then turned into a GET by a 302 is refused at the second hop. A hop chain with no original request fails closed. The hop cap, the scheme list, the allowlist and the downgrade refusal are checked first and return hard errors. The option only narrows a policy, so with no allowlist, no `WithSameHost(true)` and no `WithSameOrigin(true)` it still refuses everything.

## Trusting only your own CA

`CATransport(pem)` builds an `*http.Transport` that trusts only the CA certificates in `pem`. Use it for a known self-hosted endpoint with a private or self-signed certificate. Hosts that chain to a public CA are rejected too.

- It is built with net/http's `DefaultTransport` settings, so it keeps connection pooling, dial and keep-alive timeouts and HTTP/2. It never reads `http.DefaultTransport`, so a package that replaces, wraps or changes that global does not change it. It has no proxy: it dials every host direct unless you pass `WithProxy`, and it never reads `HTTP_PROXY` or `HTTPS_PROXY`.
- It installs a fresh TLS configuration with TLS 1.2 as the minimum. Verification stays on, and `InsecureSkipVerify` is never set.
- It returns `ErrNoCertsInPEM` when `pem` holds no certificate, so an empty or broken CA file fails at once.
- It takes PEM bytes and does no I/O. For a CA file, read them with `ReadCAFile`, below.
- The result is a concrete `*http.Transport` you can tune or pass to `NewRetryRoundTripper`.

```go
pemBytes, err := httpclient.ReadCAFile("PLEX_CA_FILE", caPath)
if err != nil {
    return err
}
tr, err := httpclient.CATransport(pemBytes)
if err != nil {
    return err
}
client := httpclient.NewRetry(tr, httpclient.DefaultRedirectPolicy, httpclient.TransportConfig{MaxAttempts: 3})
```

`CertPool(pem)` returns the pool `CATransport` trusts. Each call builds a fresh pool from the certificates in `pem` that parse, skips a block that does not, and adds no other anchor. With none it returns a nil pool and `ErrNoCertsInPEM`. Check that error before you set `RootCAs`, because a nil `RootCAs` trusts the system roots. Use it when you build a `tls.Config` of your own, for example to present a client certificate, and keep TLS 1.2 as the minimum and verification on, as `CATransport` does.

`Transport()` returns a new transport built the same way, with no proxy unless you pass `WithProxy`, for you to change, for example to set a per-attempt `ResponseHeaderTimeout` or `MaxIdleConnsPerHost`, without changing every other client in the process.

### Reading the CA file

`ReadCAFile(setting, path)` reads the CA file your app's setting names and returns its PEM bytes, for `CATransport` or a client library's CA option. `setting` is the name of that setting, such as an environment variable, and every error names it. A path an operator configured can hold a deployment's secret, so no error shows the path or the file's content, and `errors.As` reaches no `*fs.PathError`. Read the file once at start and fail start on an error.

- The path must be absolute and hold no NUL byte: `<setting>: the CA file path is not a valid absolute path`.
- It reads at most 1 MiB, more than four times a full public CA bundle: `<setting>: the CA file is larger than 1 MiB`.
- It reads only a regular file, following symlinks, and refuses a directory, a named pipe or a device without blocking: `<setting>: the CA file is not a regular file`.
- A missing or unreadable file names the operating system's reason, such as `<setting>: cannot read the CA file: no such file or directory`. `errors.Is` matches `fs.ErrNotExist` or `fs.ErrPermission`.
- A file holding no certificate is refused at once: `<setting>: the CA file holds no PEM certificate`, matching `ErrNoCertsInPEM`.

### A connection that carries a key

`CredentialTransport` builds the transport for a client that sends a key with every request:

```go
transport, err := httpclient.CredentialTransport(httpclient.CredentialConfig{
	CAPEM:         caPEM, // nil trusts the system's certificates
	Proxy:         proxy, // nil dials direct
	HeaderTimeout: 30 * time.Second,
})
```

It speaks TLS 1.2 or later. It also closes a gap in Go: with `GODEBUG=http2debug=1` in its environment, a program logs the headers of every HTTP/2 request, and your key is one of them. The transport reads that setting as the program was started with it, and then speaks HTTP/1.1 only. It does the same where it cannot read it, such as in a container without `/proc`. Do not hand the transport to `ConfigureTransport` of `golang.org/x/net/http2`, which turns HTTP/2 on again.

Over plain HTTP a key can be read on the way. `CleartextCredentialRisk(url)` answers whether that is so: true for `http` to anything but this machine, a name without a dot, such as a container's, and the names a container has for its own host. It looks at the address alone, not at a proxy on the way. Write one warning at the start with it, in your own words, and name the setting and not the address.

### Test certificates

The `github.com/cplieger/go/httpclient/v2/certtest` package makes throwaway certificates. Only `_test.go` files import it, so its code never reaches a production binary.

```go
ca := certtest.NewCA(t)
leaf := ca.Issue(t, nil) // a server at localhost, 127.0.0.1 and ::1
server.TLS = &tls.Config{Certificates: []tls.Certificate{leaf.TLSCertificate()}}
transport, err := httpclient.CATransport(ca.PEM())
```

- `ca.Issue(t, tmpl)` signs a leaf for a template of your own and fills in what it leaves at zero. For a leaf that has expired, set its `NotAfter`.
- `ca.Sub(t)` makes an intermediate CA. A leaf it signs carries it in `Chain`, and `TLSCertificate` sends it along.
- `WithKey` picks `ECDSA`, the default, `RSA` or `Ed25519`.
- `CertPEM` and `KeyPEM` write certificate and key files. A key has the form `PKCS8` or, for RSA and ECDSA, `Traditional`.
- `SelfSignedCA(t)` and `WriteSelfSignedCA(t)` give the certificate of a new CA, as bytes or as a file, where a test needs no leaf.

Each call makes a new key, so two CAs never trust each other. That lets a test show that a pin holds.

## URLs in logs and errors

Credentials in logs are [CWE-532](https://cwe.mitre.org/data/definitions/532.html). `GetBytes` and `StatusError.RequestOrigin` render a request URL as its scheme and host alone, with no option to show more. The library cannot tell a path that carries a credential from one that does not, so it keeps none of them. An address whose host may be the first half of a password, such as `http://bob:12/x@nas.example/`, reads `[url withheld]`, by the rule of [urlform](../../urlform/docs/contract.md#a-password-that-hides). An address such as `http://nas:4873/@scope/name` looks the same and is withheld too. Write `%40` for the `@` to see the server's name in the line.

- Every `url` attribute in a `GetBytes` log line is `<scheme>://<host>`. The userinfo, the path, the query and the fragment are dropped. A URL that does not parse is logged as a fixed placeholder.
- `StatusError.Error()` shows `HTTP <code>` and no host at all. The origin of the URL the call was given is behind `StatusError.RequestOrigin()`, in that same `<scheme>://<host>` form, so no `fmt` verb, `encoding/json`, slog handler or copy of the value reaches it unless you read it.
- A transport `*url.Error` embeds the full URL, so it is reduced to its cause before it is logged or returned, at any depth, a `*url.Error` a RoundTripper or redirect policy returned under net/http's own included.
- `WithLabel` names a `Do` or `GetBytes` call on its log lines, so name the call there rather than reading it from the URL.

### Values an error keeps in public

Every operand an error of this package holds is behind an accessor, so no `fmt` verb, `encoding/json`, slog handler or copy of the value reaches it: `StatusError.RetryAfter()`, `StatusError.RequestOrigin()`, `ResponseTooLargeError.Limit()` and `RedirectRefusedError.ResolvedOrigin()`. Two exported fields are deliberate exceptions, recorded here rather than left for a reader to infer:

- `StatusError.Code`. The status is peer-selected, and a caller branches on it, logs it and serializes it; an error record with no status identifies nothing. A reduced error is not itself a `*StatusError`: `errors.As` hands out a copy of it, which carries `Code`. It is an `int` that keeps the status it was given, as the response or your code supplied it; HTTP requires three digits (RFC 9110 section 15), so a conforming peer's status carries no tenant, path or credential.
- `RedirectRefusedError.Origin`. It is the one fact about a refusal a caller cannot obtain any other way, and consumers read it for control flow and render it. It holds an authority the peer named and nothing else, which is why the inherited case leaves it empty.

`LogSafeError(err)` is the reduction httpclient applies to every transport error it logs, to the errors `GetBytes` and the retry round tripper return, and to what an observer receives. Use it when you wrap transport errors into your own messages: reduce first, then wrap. It rebuilds the error so that its text comes from types alone, and it never turns a non-nil error into nil. It equals `RedactTransportError(err, "", "")`. Each error in the tree is rebuilt by what it is:

- This package's own errors keep their fixed text. A `*ResponseTooLargeError`, `ReadCAFile`'s errors and the package's sentinels stay as they are. A `*StatusError`, a `*ProxyError` and a `*RedirectRefusedError` render their own text, and the value stays behind a box, so no `%#v` prints a field such as `Origin`: `errors.As` hands out a fresh copy of each on every call, and `errors.Is` still matches the original. A `*ProxyConnectError` is rebuilt over its reduced cause. The marks (`Permanent`, `MarkTransient`, `AttemptTimeout`), the transport's steps, the `ErrMaxElapsed` stop and `GetBytes`'s `retries exhausted after` error are rebuilt in their own types over the reduced cause.
- A `*url.Error` renders its cause and still counts as one error, so a reduction read again is charged as its original was. One with no cause, and a nil pointer of one of this package's types, renders `request failed`.
- The standard sentinels stay as they are, by identity: `io.EOF`, `io.ErrUnexpectedEOF`, `io.ErrClosedPipe`, `io.ErrNoProgress`, `http.ErrSchemeMismatch`, `http.ErrBodyReadAfterClose`, `context.Canceled`, `context.DeadlineExceeded`, `os.ErrDeadlineExceeded` and `net.ErrClosed`. So does an errno (`syscall.Errno`), whose text is the system's. Given alone, each comes back as itself; under a stripped `*url.Error`, `errors.Is` and `errors.As` reach it in the result.
- A `*net.OpError`, a `*net.DNSError` and an `*os.SyscallError` become copies that hold no address, host name or message text: the copy of a `*net.OpError` keeps `Op` and `Net` and drops `Source` and `Addr`, that of a `*net.DNSError` keeps `IsTimeout`, `IsTemporary` and `IsNotFound` and drops `Err`, `Name` and `Server`, and that of an `*os.SyscallError` keeps `Syscall`, each over its reduced cause. `Op`, `Net` and `Syscall` are labels the code that built the error chose, copied as they are: the standard library's are fixed words, and net/http dials with `"tcp"`. `Net` is kept as your dialer passed it, so a dial hook of yours that passes text a user supplied as the network must sanitize it first, and so must one that puts such text into an `Op` or `Syscall` label of its own. A failed tunnel, a `*net.OpError` with `Op` `"proxyconnect"` or `"socks connect"`, becomes its `*ProxyConnectError` over the copy. A copy is reached only through `errors.As`, by its concrete type, as a fresh copy each time: `Unwrap` on the result returns the reduced causes, so a walk by `Unwrap` alone never meets a copy.
- Any other error, whatever its type, renders the class its type names, else its reduced causes (a join's branches one per line), else `transport failure`; a join left with no branch renders `request failed`. Its own words are never read. The one exception is a SOCKS5 proxy's reply text, which net/http writes as plain text and which is read once into a `ProxyConnectReason`.

The classes a type names:

| Class | The type, and what its own text would have rendered |
| --- | --- |
| `bad request url` | `net/url`'s escape and host errors, each of which quotes the URL it refused |
| `malformed response header` | `net/textproto`'s refusal, which quotes the bytes the peer sent |
| `tls: certificate is not valid for the host`, `tls: certificate signed by unknown authority`, `tls: certificate is not valid` | `crypto/x509`'s errors, which carry a certificate's names |
| `http2: stream error`, `http2: malformed response header`, `http2: server sent GOAWAY and closed the connection` | net/http's HTTP/2 errors, which carry a header field the peer sent or a GOAWAY's debug data |
| `unsupported transfer encoding` | net/http's refusal of a `Transfer-Encoding` the peer sent |
| `file operation failed` | an `*fs.PathError`, which reports the path a body reader or a retried callback was reading |
| `transport failure` | an error of any other type with no cause: a parse error net/http writes as plain text (a bad `Location`, a malformed status line or `Content-Length`, an invalid outgoing header), a proxy's reason phrase, a certificate that does not parse, a `CheckRedirect` refusal you wrote, and an error a `RoundTripper`, `CheckRedirect`, `GetBody` or `PrepareRetry` of yours returned |

The last row is the rule: text this package did not write is text it cannot vouch for, so a type it recognises is named and everything else is opaque. A third party's own error type, such as `golang.org/x/oauth2`'s `*RetrieveError`, which renders the token endpoint's response body, reads `transport failure` like any other.

The result answers inspection without rendering what it reduced. `errors.Is` matches a value in the tree by identity, and each sentinel listed above by what that value's own `Is` answered. `errors.As` reaches each value by its concrete type: a network copy, or a copy of one of this package's errors with fields you can set, as a fresh copy each time, and any other value as the original. So a wrapper type of yours comes back as you built it, with all it holds, a `*url.Error` inside it and its URL included. Only the result's text and the copies are reduced; what you read through `errors.As` is yours to redact before you log it. An interface target gets a recorded answer instead. A `net.Error` target gets the `Timeout()` answer the reduction recorded, with `Temporary()` false; a kept sentinel that is a `net.Error` itself, such as `os.ErrDeadlineExceeded`, answers as itself. A `Transient` or `RetryAfterHint` target gets the answer recorded for the tree, and none for a tree not read whole. That binds the reduction's own answers only: a `MarkTransient` or `AttemptTimeout` mark, and `GetBytes`'s exhaustion error with its `RetryAfterHint`, keep their types in the result, so `errors.As` still finds a visible one in a tree not read whole. `CauseOf` and `IsTransient` read the record the reduction kept, frozen when it was read, so they answer what they answered on the input, also after the input changes. A value `Unwrap` hands out of the result, placed in a new error, is read as its place in the input was; a copy or an original value that `errors.As` hands out is read as the value it is.

The reduction reads its input once. It asks each method of a foreign error once per question in that read and never again however the result is read: `Unwrap`, `Timeout`, `IsTransient` and `RetryAfterHint` once, `Is` once for each sentinel listed above and errno `CauseOf` names, and `As` once for each type `CauseOf` and `IsTransient` read that the value does not implement itself. It never calls a foreign error's `Error`, `Format`, `GoString`, `LogValue` or marshaler, save the SOCKS5 reply text named above, read into a reason only. A pointer met again, in two branches, through both an `As` answer and `Unwrap`, or through a cycle, is asked once. A value with no pointer identity is asked at each place it appears, since two equal values are never taken for one. A method that panics counts as no answer for its question, and no `As` answer stands in for it; so does an `As` that says yes and leaves its target empty. What does not survive: a foreign error's own `As` answer, `errors.As` to a `*url.Error` or an `*fs.PathError` (the errno under a path error stays), the original `*net.OpError`, `*net.DNSError` and `*os.SyscallError` with their addresses and names, the identity of a mark you built, which matches only through its cause, and the identity of a reduced error placed inside a new one, which is read again from its record. What the rendering cutoff and the record each cover differ. The text stops at 32 errors, counting a stripped `*url.Error`, a nil branch of a join and each place a shared value appears; past them, or where a cycle closes, the result renders `transport failure`, and `errors.Is` and `errors.As` reach no value from there. `CauseOf` and `IsTransient` read the record of the original's tree, up to 128 slots, counting each place a value appears and each `As` answer; an error larger than that, or one that holds a cycle, is never retried, and no status or wait is read from it.

Inspect a value deliberately with `errors.As` when you need its fields, because nothing renders it for you.

### What the reduction cannot cover

`New` and `NewRetry` return a native `*http.Client`. The reduction runs inside `Do`, `GetBytes` and `RetryRoundTripper`, so a call you make yourself on that client, such as `client.Do(req)`, hands you net/http's own error with the request URL in its `*url.Error` envelope. Pass it through `LogSafeError` before you log it. net/http also writes one line of its own on `log.Default()`, for an unsolicited response on an idle connection, and no option of this package reaches it.

The errors the transport builds itself render fixed text: `max elapsed time exceeded`, `httpclient: rewind request body`, `httpclient: prepare retry` and `httpclient: check retry`. None names the `MaxElapsedTime` you configured. None renders its cause, so a URL or a file path in the error your `GetBody` or `PrepareRetry` returned, or in the last attempt's error, never reaches the message. Each wraps that cause as `LogSafeError` reduces it, so `errors.Is` and `errors.As` reach it, and no URL or path is in the chain.

`Do` and `GetBytes` write their own fixed messages too. A `WithLabel` value goes to each line as its `operation` attribute, never into the message, so do not put a secret in a label. A failed attempt is named by its `cause` and `status` alone, never by the error's text, the `Retry-After` wait or anything else the far end sent.

### Why drain errors are not logged

The URL reduction strips an envelope httpclient added, so it cannot clean text the far end wrote. net/http reports a malformed chunked trailer as `malformed MIME header: missing colon: "<remote bytes>"`. For a URL that carries its credential in the path, such as a webhook token, a server that echoes the request URI puts the credential in those bytes.

`Drain` and `DrainClose` log on `slog.Default()`, which no option can reroute (only the bodies `GetBytes` drains log on its `WithLogger`), so they drop the read error instead of logging it. Nothing you can act on is lost, because a drain runs only where the body is already being thrown away and the outcome is reported by the code that threw it away.

## Redacting a secret you hold

- `RedactSecretString(s, secret)` replaces every copy of `secret` in `s` with `REDACTED`, also where JSON escaped its characters or a URL percent-encoded them, as a server does that repeats your key in its error.
- `RedactSecret(err, secret)` returns `LogSafeError(err)`: the reduced text holds no words an error's own type wrote, so nothing is left for the secret to be in.
- `RedactTransportError(err, prefix, secret)` reduces err, puts the prefix in front with the secret redacted from it, and keeps the chain.

`RedactSecretString` and `RedactTransportError` take the secret as the `Secret` type, so the secret and the text to scan cannot be swapped. A swapped call would return the secret untouched, and it does not compile. An untyped string constant converts by itself, so only a `string` variable needs `httpclient.Secret(token)`. `RedactSecret` takes a plain string, because its two parameters already differ in type.

Convert to `Secret` at the call and never store one. Printing or logging a `Secret` shows the value. An empty secret turns redaction off, so treat an empty credential as "nothing redacted".

Apart from those two encodings the match is exact, byte for byte, which puts three rules on you:

1. Pass the secret as you send it, not encoded. It does not match text in another encoding, such as base64 or HTML, and nothing tells you.
2. Redact on both sides of any transform that rewrites text, such as a sanitizer, Unicode normalization, unquoting or unescaping. Redacting only before it misses a secret the transform builds. Redacting only after it misses a secret the transform changes.
3. Apply any length cap last. A cut through the secret leaves a prefix the full value no longer matches.

Together, the order is redact, normalize, redact, cap.
