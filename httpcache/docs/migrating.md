# Upgrading

This page lists, newest first, what each release of httpcache asks you to change. A release not listed here needs no change on your side. To find the steps between your pin and the new one, run `git diff httpcache/<your version>..httpcache/<new version> -- httpcache/docs/migrating.md` in a clone of cplieger/go, such as `git diff httpcache/v1.2.0-dev.24..httpcache/v2.0.0-dev.1 -- httpcache/docs/migrating.md`, and do the edits it adds oldest first.

## The module path ends in /v2

The next section changes what `Guard` and `Send` do, so the version after `v1` is `v2`, and Go wants that at the end of the path.

1. Change `github.com/cplieger/go/httpcache` to `github.com/cplieger/go/httpcache/v2` in every import, run `go get github.com/cplieger/go/httpcache/v2@v2.0.0-dev.1`, or a later version, and then `go mod tidy`. The package name stays `httpcache`.

## A 304 is read by its header alone

1. `Send` no longer fails when the body of a `304` cannot be read. Delete code that waited for it. The `304` reaches you with an empty body, and `Discarded` takes its header only when the read is sent again.
2. If you send a request with an `If-None-Match` or `If-Modified-Since` of your own through `Begin`, the cache no longer replaces it. Its `304` comes back to you once, without a second request.
3. `prepare` no longer writes the held copy's validator into your request. `Guard` adds it right before the request is sent, so a round tripper above the guard does not see it, and neither does the `Request` of the answer. One beneath it does.
4. A `GET` with a body is sent as it is and no longer kept, because the key does not name the body.
5. If you sent other requests through `Guard` and relied on it to remove their validators, remove them yourself. It now leaves them as they are.
6. httpcache no longer requires `httpclient`. If your code uses httpclient, name it in your own `go.mod`.

## Upgrading to v1.2.0-dev.10

These changes ship in `httpcache/v1.2.0-dev.10`.

1. httpcache now requires `github.com/cplieger/go/httpclient/v2` `v2.0.0-dev.11`, where `CloneDefaultTransport(opts...)` is renamed `Transport(opts...)` and returns no error. Where your code calls `CloneDefaultTransport`, the proxy transport you pass as next included, rename the call to `Transport` and delete its error branch.
2. A `nil` next no longer panics when another package replaced `http.DefaultTransport` before httpcache initialized, and no change to that global reaches it. A transport you passed only to avoid that panic can go.

## Upgrading to v1.2.0-dev.3

These changes ship in `httpcache/v1.2.0-dev.3`.

1. A `nil` next given to `NewRoundTripper` or `Guard` no longer follows `HTTP_PROXY` or `HTTPS_PROXY`. It sends through one shared clone of `http.DefaultTransport`, taken when httpcache initialized, which dials every host direct, so a later change to `http.DefaultTransport` no longer reaches it. To keep a proxy, pass a transport built with httpclient's `WithProxy`. Read the proxy settings once in your app, build the proxy function with `httpclient.ProxyFunc(httpProxy, httpsProxy, noProxy)`, and pass the transport that `httpclient.CloneDefaultTransport(httpclient.WithProxy(proxy))` returns as next.
2. A `nil` next panics when the constructor is called if another package had replaced `http.DefaultTransport` with a type other than `*http.Transport` before httpcache initialized. Pass a transport of your own there.
3. httpcache now requires `github.com/cplieger/go/httpclient/v2` `v2.0.0-dev.3`, and through it `golang.org/x/net`.
