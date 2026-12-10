# Upgrading

This page lists, newest first, what each release of httpcache asks you to change. A release not listed here needs no change on your side.

## Upgrading to vX.Y.Z-dev.N

These changes ship in `httpcache/vX.Y.Z-dev.N`.

1. A `nil` next given to `NewRoundTripper` or `Guard` no longer follows `HTTP_PROXY` or `HTTPS_PROXY`: it sends through one shared clone of `http.DefaultTransport`, taken when httpcache initialized, that dials every host direct, and a later change to `http.DefaultTransport` no longer reaches it. To keep a proxy, pass a transport built with httpclient's `WithProxy`: read the proxy settings once in your app, build the proxy function with `httpclient.ProxyFunc(httpProxy, httpsProxy, noProxy)` and pass `httpclient.CloneDefaultTransport(httpclient.WithProxy(proxy))`'s transport as next.
2. A `nil` next panics when the constructor is called if another package had replaced `http.DefaultTransport` with a type other than `*http.Transport` before httpcache initialized. Pass a transport of your own there.
3. httpcache now requires `github.com/cplieger/go/httpclient/v2` `v2.0.0-dev.3`, and through it `golang.org/x/net`.
