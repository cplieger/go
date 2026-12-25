# outbound

Calls from a Go service to other services: what went wrong and whether to try again, addresses a stranger may name, and answers that cost nothing twice.

```sh
go get github.com/cplieger/go/outbound@latest
```

| Package | For |
| --- | --- |
| [httpclient](#httpclient) | a client that repeats what is worth repeating and keeps keys out of logs |
| [rest](#rest) | another program's JSON API, such as Plex's or Sonarr's |
| [site](site) | one pace for one foreign site: wait when told, stop after a refused key |
| [ssrf](#ssrf) | requests to an address a stranger wrote |
| [httpcache](#httpcache) | repeated reads at the price of a question |
| [webpush](webpush) | a message to a browser whose page is closed |
| [hook](hook) | a message to a chat, a phone or a program: one request in the form a person gives |

They stand on each other as transports: `httpclient.NewRetry(s.Wrap(httpclient.Transport()), ...)` repeats through a site's pace, and a request the site holds back is not repeated. With a cache the site comes last: `httpcache.NewRoundTripper(s.Wrap(...), ...)`, so that it hears what the server says now and not what was kept.

## httpclient

It repeats what is worth repeating, names the cause of a failure, and keeps an address with a key in it out of your logs.

```go
client := httpclient.New(10 * time.Second)
body, err := httpclient.GetBytes(ctx, client, "https://api.example.com/items?key="+key)
if err != nil {
	log.Warn("no items", "cause", httpclient.CauseOf(err), "error", err) // never shows the key
}
```

- Give each call a context that ends. `New`'s timeout covers one try with its body; `NewRetry` has none.
- `GetBytes` gets a body, `Do` repeats a function of your own, and `NewRetry` makes an `http.Client` that repeats by itself. All three wait longer each time, or as long as the server asks, at most a minute.
- `CauseOf` answers `dns`, `refused`, `reset`, `timeout`, `tls`, `too_large` or `unknown`; a status is a `*StatusError`.
- `LogSafeError` makes the error of your own `client.Do` safe to log.
- `New` stays on the first host when a server redirects; `client.CheckRedirect = httpclient.RedirectPolicy(...)` or `RefuseAllRedirects` changes that.
- `CATransport` trusts one private CA.
- `New(time.Minute, httpclient.WithHeaderTimeout(15*time.Second))` waits a minute for a long answer, but not for a dead server.
- One try is one request, but Go itself sends a GET again when a connection that was kept breaks before the answer. For a GET that changes something use `rest` with `Once`, or set `DisableKeepAlives` on the `Transport`.
- **Proxy:** the environment does not count unless the app says so:

```go
proxy, err := httpclient.ProxyFromEnv(os.LookupEnv) // HTTP_PROXY, HTTPS_PROXY, NO_PROXY; ProxyFunc for settings of your own
if err != nil {
	return err // names the setting, not its value
}
client := httpclient.New(10*time.Second, httpclient.WithProxy(proxy))
```

`ProxyConnectErrorOf` tells a proxy that failed from a server that did.

It does not break the circuit, share a budget of tries between calls, or make up an `Idempotency-Key`: the app knows when two requests are the same.

## rest

Another program's JSON API: the address a person typed, the key, the tries, the limit and an error that says where the answer does not fit.

```go
plex, err := rest.New(address, httpclient.New(30*time.Second), func(r *http.Request) {
	r.Header.Set("X-Plex-Token", token.Reveal())
})
if err != nil {
	return fmt.Errorf("PLEX_URL: %w", err) // such as "the address must begin with http:// or https://"
}
var show Show
err = plex.Do(ctx, rest.Request{Route: "/library/metadata/{id}", Path: []string{id}}, &show)
// GET /library/metadata/{id}: the answer does not fit at /Metadata/[]/year: it has a text, wanted is int
```

- A GET is tried three times, also when its answer breaks off; everything else once, and so is a GET with `Once: true`, for a service that takes changes as GET. `Retry` changes that.
- A `Body` of `url.Values` goes as a form, any other as JSON. A `*[]byte` in place of `&show` gets the answer as it came, such as a picture. `Max` limits one answer.
- Errors: `*httpclient.StatusError`, `*httpclient.ResponseTooLargeError`, or `*rest.AnswerError` for an answer that came whole and does not fit; `rest.NewAnswerError` makes one for a library that finds more missing than the types say. No text holds the address, a value, the key or a word of the answer. What a server wrote with a refusal your code gets from `(*rest.RefusedError).Said`.
- `rest.ErrNotSent`: certainly nothing left, so it is safe to do it again. After any other failure without a status it may have happened.
- It reads as `core/jsonx` does, but a text that is no UTF-8, such as an old file name, comes with a mark in place of the broken letter and does not cost the whole answer. `jsonx.Int` and `jsonx.LooseInt` are for numbers that sometimes come as text.
- A read follows a redirect below the address you gave, anything else none: Go would take a key in a header of its own along, and send a POST again.

## ssrf

A transport that connects to public addresses only, for a URL that a stranger wrote.

```go
policy := ssrf.NewURLPolicy("https")
client := &http.Client{
	Transport:     ssrf.SafeRoundTripper(ssrf.WithURLPolicy(policy)),
	CheckRedirect: policy.RedirectPolicy(nil),
	Timeout:       10 * time.Second,
}
```

- A refusal is an `*ssrf.Error`: its `Kind` says why, for a message of your own, and its text never repeats what the stranger wrote.
- Every address of the name is checked, and then the one the socket connects to, so a name that changes its answer in between gains nothing.
- `WithAddressPolicy` and `WithAllowedPorts` open what your app needs, such as one host at home.
- `WithProxy` goes through an http, https or socks5 proxy, which is given the checked address and not the name, except for the names your code lists in `WithFixedHosts`.
- An app in a container with a network of its own cannot tell the public IPv6 addresses of the home around it from any other: keep it from those with a firewall.

It has no list of forbidden names and no option for every port, and it does not limit a body: read it with `httpclient.ReadLimitedBody`. A URL that only passed `URLPolicy.Validate` can still lead to a private address.

## httpcache

Repeated GET requests at the price of a question. The server says each time whether the kept answer still holds. GitHub does not count that against the limit of a request with a credential.

```go
cache := httpcache.NewRoundTripper(nil, httpcache.Config{FreeNotModified: true})
client := &http.Client{Transport: cache, Timeout: 30 * time.Second}
```

- An answer belongs to the whole request with all its headers, credential included. Two callers never get each other's, as long as the credential is on the request when it reaches the cache.
- It keeps 32 MiB unless you say otherwise, in memory alone. An answer of more than a quarter of that goes through without being kept.
- To retry too, put `httpclient.NewRetryRoundTripper` beneath it, in place of `nil`.
- `httpcache.New` is for a client that keeps what it decoded, not the bytes.

It never answers by age, without the server, and it writes nothing to disk.

## Good to know

- Linux only.
- The one dependency besides Go is `golang.org/x/net`, for the rules of `NO_PROXY`.
- An app compiles only the packages it imports.
