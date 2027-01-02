# httpserver

[![Go Reference](https://pkg.go.dev/badge/github.com/cplieger/go/httpserver/v3.svg)](https://pkg.go.dev/github.com/cplieger/go/httpserver/v3) [![Go version](https://img.shields.io/github/go-mod/go-version/cplieger/go?filename=httpserver%2Fgo.mod)](https://github.com/cplieger/go/blob/main/httpserver/go.mod)

httpserver hardens your Go `net/http` server with access logging, security headers, a client IP that cannot be spoofed and graceful shutdown, serves a single-page app under a strict Content-Security-Policy, and gives a self-hosted app an HTTPS port under its own local root beside a guarded plain HTTP port. It supports Linux only.

Every piece is a plain `http.Handler` around `http.ServeMux`, so your app keeps its own routes and error codes. It ships no router, depends only on the standard library, `golang.org/x/net/html`, `go/errcode`, `go/filesafe`, `go/health`, `go/jsonx/v2`, `go/slogx`, `go/ssrf` and `go/textsafe`, plus `golang.org/x/sync` for `imagecache`, and is licensed under Apache-2.0.

## Why use it

httpserver is built for a Go service on `http.ServeMux` that faces a browser or sits behind a proxy.

- `ResolveClient` reads `X-Forwarded-For` only from a proxy you trust, so a client cannot fake its address. `ForwarderCheck` spots a container runtime's forwarder posing as a local client.
- A Host allowlist stops DNS rebinding, and `CrossOrigin` refuses a cookie-authenticated write, or with `EveryWrite` any write, and a page's WebSocket from any origin but your own.
- Every refusal is one JSON envelope with a code, a message, a remediation and the request id.
- `DecodeBody` refuses a JSON body that is not valid Unicode text, repeats a key, names a member the destination struct has no field for or nests past a fixed bound, so a handler never gets text the client did not send and a misspelt member is never dropped silently.
- `MultipartParts` hands a handler each uploaded file as it arrives, within limits on the size, the number of files and the time a client may be silent
- `SPA` serves only the files your bundle's manifest lists, with the policy on every answer and year-long caching for hashed assets. A stable entry, such as a service worker, keeps one URL at the root and revalidates on every load. `httpservertest.CheckSPA` checks every path in a test.
- The access log caps the path and method it writes, and metric labels stay bounded.
- `imagecache` serves an upstream's images from your own origin, each one's type checked against its bytes, kept in a bounded directory and answered with an ETag.
- [`OpenPorts`](docs/listener.md#opening-it) opens an app's HTTPS, HTTP and ops ports with their certificates, checks and limits in one call, takes a change of the settings while they run, and closes everything after the last request.
- The [two-port listener](docs/listener.md) serves HTTPS from the first start under a root the app creates once and keeps, and answers its plain HTTP port with only a redirect, a trusted proxy's forwarded HTTPS, a protocol surface's read routes and, where you allow it, an API key from home, refusing everything else before any route runs and before the body is read.
- `New` leaves the write timeout off, so streams stay open. `Run` drains in-flight requests within a grace period, and the ops listener keeps `/healthz` answering through the drain.

Consider [chi](https://github.com/go-chi/chi) for route groups and sub-routers, or [golang.org/x/time/rate](https://pkg.go.dev/golang.org/x/time/rate) for a limiter that waits instead of refusing.

## Install

```sh
go get github.com/cplieger/go/httpserver/v3@latest
```

## Usage

```go
package main

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"os/signal"
	"syscall"

	"github.com/cplieger/go/httpserver/v3"
)

func main() {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /things", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name string `json:"name"`
		}
		if !httpserver.DecodeBody(w, r, &body, "invalid thing payload") {
			return
		}
		httpserver.WriteJSONStatus(w, http.StatusCreated, body)
	})

	// The first middleware listed is the outermost. Logging sits outside
	// Recoverer so a recovered panic is logged as its 500.
	handler := httpserver.Chain(mux,
		httpserver.Logging(
			httpserver.WithSkipPaths("/events"), // a long-lived stream
			httpserver.WithRecordRouteMetric(func(m httpserver.RequestMetric) {
				// m.Method and m.Path are bounded labels. Feed your metrics here.
			}),
		),
		httpserver.Recoverer(),
		httpserver.SecurityHeaders(),
	)

	// Only header reads and idle connections time out, so streams stay open.
	// Every other http.Server field is a plain assignment.
	srv := httpserver.New(handler, httpserver.WithSlogErrorLog(slog.LevelError))
	streams, endStreams := context.WithCancel(context.Background())
	srv.BaseContext = func(net.Listener) context.Context { return streams }

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Bind first, so a port still in use after Listen's 5 s retry fails here.
	ln, err := httpserver.Listen(ctx, httpserver.ListenSetting{Name: "LISTEN_ADDR", Addr: ":8080"})
	if err != nil {
		panic(err)
	}

	if err := httpserver.Run(ctx, srv, ln,
		// End long-lived streams so they do not hold the drain open.
		httpserver.WithPreDrain(func(context.Context) { endStreams() }),
		httpserver.WithTeardown(func(context.Context) {
			// close what the handlers used, after the drain
		}),
	); err != nil {
		panic(err)
	}
}
```

A service that browsers reach should also refuse unknown `Host` names. Build a `HostPolicy` with `ParseHostSetting`, naming the setting its entries came from, and put its `Middleware(nil)` in the chain ahead of `CrossOrigin`, which guards the routes that change state or open a WebSocket. An entry no `Host` can match is dropped and the policy keeps checking: `ParseHostSetting` returns its zero-based position, never its text, in `HostSettingRefusals` for the app to report at start, and a refusal tells the operator which setting to edit. Mount `CanonicalPaths` directly below it, so no route or path match sees a path it refuses. It answers 400 `non_canonical_path` to a path `ServeMux` would silently redirect, or one holding an encoded dot segment or an encoded `/` or `\`. An app on the [two-port listener](docs/listener.md) mounts `HTTPSGate` and `HTTPGate` instead, which apply the Host check, the path check, `SecurityHeaders` and `CrossOrigin` themselves, so it mounts none of the four on a product port. Each refusal logs one Warn line naming the reason and the host. An API that only machines call can skip it. The examples on pkg.go.dev run under `go test`, which keeps them true.

## API

- Middleware: `Chain`, `Recoverer`, `SecurityHeaders`, `CanonicalPaths`, `Gzip`, `Logging`, `RouteTimeout`, `RouteDeadline`, `RateLimiter`, `NewKeyedRateLimiter` (`KeyedRate`, `KeyedRateLimiter`), `NoStore`.
- Logging and metrics: `Logging`'s options with `WithProbeLogLevel` and `WithRecordRouteMetric` (`RequestMetric`, whose `Refusal` names a gate's or `CanonicalPaths`' refusal), `AddLogAttrs` for a handler's own access-line attributes, the request-id helpers (`HeaderRequestID`, `NewRequestID`, `ValidRequestID`, `RequestID`, `RequestIDFromContext`, `WithRequestID`), `StatusRecorder` and `NewStatusRecorder`.
- Trust checks: `ClientIP`, `ResolveClient` (`ClientResolution`), `ParseHostSetting` (`HostSettingRefusals`), `SplitHostSetting`, `HostRefusalSpecs` and `HostPolicy` (with `WithLoopbackExempt`, `WithDirectHosts`, `WithHostSource`, `WithHostAllowlistLogger` and `LogRefusal`), `CanonicalHost`, `CrossOrigin` (`CrossOriginConfig`), `LoopbackOnly`, `LoopbackRequest`, `ProxiedRequest`, `ExposedBind`, `ClassifyBind` and `ClassifyBindHost`, `NewForwarderCheck` (`ForwarderCheck`), `NewStaticTokenVerifier`, `NewTokenSet` (`TokenSet`, `TokenSetRefusals`, `MaxTokenBytes`), `NewFailureLimiter` (`FailureLimiter`, `FailureLimits`), `SetChallenge`.
- Requests and responses: `WriteJSON`, `WriteJSONStatus`, `OK`, `JSONHeaders`, `WriteError` with `ErrorResponse` and `ErrorResponder`, `NewErrorResponse` and `WriteErrorBody` (`ErrorBody`) for an envelope with its own remediation or fields, `CodeSpecs`, `PreRouteCodes`, `DecodeBody`, `DecodeJSONInto` with `DecodeRefusalError` and `DecodeRefusalReason`, `MaxJSONBody`, `LimitBody`, `MultipartParts` with `MultipartLimits`, `MultipartError` and `MultipartReason`, `MuxRefusals`, `RequireMethod`, `MethodNotAllowed`, `SetAllow`, `IfMatchFails`, `IfNoneMatch`, `CanonicalRequestPath`.
- Static files: `StaticHandler` with `WithStaticCacheControl` and `WithStaticETags`, `ContentTypes`, `InlineScriptHashes`, `InlineStyleHashes`.
- Single-page apps: `SPA` (`SPAConfig`), `Page`, `CheckPages`, `NewPageMatcher` (`PageMatcher`, `PageMatch`), `NotFound`, the manifest (`BundlePath`, `ReadBundle`, `Bundle`, `BundleEntry`, `BundleKind`), `SPAPolicy`, `CheckShell`, and `OutagePage` (`OutageConfig`, `OutageFile`, `OutageClass`).
- Upstream images in `imagecache`: `New` (`Options`, `Key`, `Image`, `Fetch`), `Cache.Serve`, `Forget`, `ForgetSpace`, `Shutdown`, `CodeSpecs`.
- Test helpers in `httpservertest`: `CheckSPA`, `CheckNoUI`, `CheckCodeSpecs`.
- All ports in one call: `OpenPorts` (`PortsConfig`, `PortAddrs`, `PortSettings`, `ErrPortsCertificates`), whose `Ports` has `Run` (`Site`), `Close`, `Visitor`, `Check` (`PortsCheck`), `CheckFiles` (`CertFilesCheck`), `Apply`, `Conditions`, `OpsHosts`, `Addrs`, `Certs` and `TrustedProxies`.
- The two-port listener: `NewAuthorities` (`Authorities` with `Admits`, `AuthorityRefusals`), `OpenCerts` (`CertConfig`, `Certs` with `TLSConfig`, `Authorities`, `Save`, `RootFingerprint`, `ServingFingerprint`, `RootExpiry`, `RootFinalWindow`, `StageRoot`, `ActivateRoot`, `UseFiles`, `Facts` and `Close`, `CertFiles`, `CertFilesError`, `CertFilesReason`, `CertFacts`, `RootRefusalError`), `ListenTLS`, `NewTrustedProxies` (`TrustedProxies` with `Replace`, `Check`, `Live`, `Refused` and `Close`, `ProxyRefusals`), `HTTPSGate` and `HTTPGate` (`GateConfig` with `HSTS`, `CredentialNames`, `ProtocolSurface`), `MatchedAuthority`, `CountsAsHTTPS`, `CrossOriginCovers`, `WithTestAuthority`, `WithTestAuthorityCovering`, `ConditionCodes`.
- Server: `New` with `WithSlogErrorLog`, `Run` with `WithPreDrain`, `WithTeardown`, `WithServeExit` and `WithShutdownGrace`, `ErrShutdownGraceExpired`, `AwaitDone`, `CausedByCancellation`, and the ops listener for `/healthz`, `/readyz` and `/metrics`: `ListenAddr`, `ListenOps` (`OpsConfig`, `Ops`), `RunWithOps` (`Served`), and `Listen` and `CheckListenAddrs` over `ListenSetting`.

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/cplieger/go/httpserver/v3).

A module holding one of httpserver's types on its own exported surface names it only when it forwards that type to httpserver, as httpwire's `Catalog.Responder` returns an `httpserver.ErrorResponder` for the app to pass to `OpsConfig.Errors`. A module that consumes the type itself declares its own equivalent, or for a behavioural type the interface it actually uses: a library that calls an error responder declares its own function type of that shape, and a caller passing `httpserver.WriteError` still compiles, because a function declaration's type is unnamed and assignable to any named function type of its signature. The test is whether the type travels onward to its owner or stops with the consumer.

## Middleware order and safety rules

`Chain(h, A, B, C)` builds `A(B(C(h)))`, so the first entry sees the request first. Any `func(http.Handler) http.Handler` fits. Put `Recoverer` inside `Logging` and `Gzip` inside `Recoverer`, as in `Chain(mux, Logging(), Recoverer(), Gzip())`. Otherwise the access log can show 200 where the client got 500, or a panic can lose its 500.

Place a `HostPolicy` before any cross-origin or CSRF check. In a DNS rebinding attack, the page's `Origin` and the request's `Host` both name the attacker's domain, so a cross-origin check passes it and only the Host allowlist refuses it. Place `CanonicalPaths` directly below the Host check and above anything that matches on the path, so an encoded dot segment cannot carry a request past a path match. Place `NoStore` innermost, so a handler that sets its own `Cache-Control` still wins.

`SecurityHeaders` always sends `X-Content-Type-Options: nosniff`, and by default `X-Frame-Options: DENY` and `Referrer-Policy: strict-origin-when-cross-origin`. It builds no Content-Security-Policy until you pass `WithCSP`, and it never sends HSTS. The listener's gates send HSTS from `GateConfig.HSTS`, on every answer to a request that counts as HTTPS and on no other. A browser that has seen the header refuses plain-HTTP and untrusted-certificate connections to the host for the whole max-age.

`RouteTimeout` buffers the whole response, so never wrap a streaming or hijacking handler with it. If the handler is still running at its deadline, it answers 503 without stopping it, so never wrap a handler that changes state with it either. Use `RouteDeadline` for that one. [Middleware](docs/middleware.md) has each option and default.

Behind a proxy, `ClientIP` is safe only when the trusted set holds every proxy hop. It reads at most 64 entries of each forwarding header and treats a longer header as invalid. `LoopbackOnly` is not authentication, because a proxy on the same host that sends no forwarding header passes it, and nginx sends none by default. An empty `NewStaticTokenVerifier` secret denies every value. When a page carries inline scripts, treat an empty `InlineScriptHashes` result as a startup error and never fall back to `'unsafe-inline'`.

## Graceful shutdown

When `ctx` is cancelled, `Run` runs the `WithPreDrain` hook, then `srv.Shutdown` drains in-flight requests, then the `WithTeardown` hook runs. All three share one grace budget, 5 seconds unless you set `WithShutdownGrace`. Use the pre-drain hook to mark the instance unready or close long-lived streams, so they do not hold the drain open.

When `Serve` returns before `ctx` is cancelled, for example because the listener failed, `Run` still waits for in-flight requests, but neither hook runs. Pass `WithServeExit` to run your teardown after that wait too. When the grace running out is the whole result, the `Run` error wraps `ErrShutdownGraceExpired`. A serve error joined with an expired drain is not marked, and carries `context.DeadlineExceeded` instead. [Server and shutdown](docs/server.md) has the full sequence.

## Moving from v1

- Change every import of `github.com/cplieger/go/httpserver` to `github.com/cplieger/go/httpserver/v3`.
- Read an error body's `message` key, which replaces `error`. `code`, `remediation` and `request_id` are always present.
- Drop `WithHostAllowlistError`. The refusal is always 403 `host_not_allowed`, and `HostPolicy.Middleware` writes it through your own `ErrorResponder`.
- Give every `WriteError` call and every `ErrorResponder` a non-empty code. The empty code is now malformed and answers `invalid_error_code`.
- Replace `ListenMetrics`, `MetricsHandlers` and `MetricsServer` with `ListenOps` and `RunWithOps`, and pass every listener's address to `CheckListenAddrs` at start.
- A client matching `Recoverer`'s 500 message reads `internal error`.
- `ClientResolution.IgnoredPublic` judges an ignored forwarded address as `go/ssrf`'s `IsPublicAddr` does, so a shared (RFC 6598), documentation or other non-routable address no longer sets it.
- A `StaticHandler` file with an extension outside the content-type table, such as `.jpg` or `.woff`, now answers `application/octet-stream`. Convert it to a listed format, or serve it with your own handler.
- Code written against `v2.0.0-dev.1` or `v2.0.0-dev.2` calls `ListenAddr` where it called `OpsAddr`, with the same arguments.
- A shell written against `v2.0.0-dev.1` or `v2.0.0-dev.2` that carries an `on…` event-handler attribute, such as `onclick`, is now refused by `SPA` and `CheckShell`. The policy already blocked the handler in the browser, so attach it from the bundle's script with `addEventListener`.
- A shell that ends inside a `<script>` is now refused too, because the browser never ran that script: close it with `</script>`.
- A shell nested deeper than 512 elements, or holding a `<template>` inside an `<svg>` or `<math>` integration point such as `<foreignObject>`, is now refused, because the check cannot read all of it: flatten the nesting, or move the `<template>` out of the `<svg>` or `<math>`. A `<template>` in svg markup itself is read as usual. A shell that spells `<template` more than 16 times after the first `<svg` or `<math` in its bytes, comments and attribute values included, is refused too: move the templates before it or into the bundle ([the SPA policy](docs/spa.md#the-content-security-policy)).
- `SPA` and `OutagePage` answer a `Range` request with the whole file and 200, and send no `Last-Modified`. An `If-Match` the file does not hold answers 412 `precondition_failed` through your `ErrorResponder`, where `http.FileServer` answered 416 and 412 in plain text.
- `ParseHostList` and `ParseCIDRs` return the zero-based indexes of the entries they refused, a `[]int`, where `v2.0.0-dev.15` and earlier returned those entries' text. An index points into the slice you passed, so you read the entry in your own configuration, and add one to write a position a person reads. A caller that only counts refusals with `len` is unchanged. A miswired setting can hold a credential, which is why no entry text comes back. Every element takes an index, blank or not, so in `a,,b` the entry `b` is index 2.
- Check every use of that second return by hand, because the compiler catches only some of them. Passing it where a string is wanted stops the build. A `%q` or `%s` verb still compiles, but `go vet` and `go test` report the wrong argument type, `%s` at any language version and `%q` from `go1.26` on. A `%v` or `%d` verb, a `fmt.Println` and a `slog` attribute report nothing at all. The message turns from the entry's text into a number such as `[64 65]`, and the operator loses the position. Render `idx+1` yourself at each of those sites.
- `ListenOps` refuses a malformed `ALLOWED_HOSTS` or `OpsConfig.Hosts` entry by its position, `httpserver: ALLOWED_HOSTS: no Host can match entry 2: give a bare host name or IP address, with no scheme, path or CIDR prefix`, where it quoted the entry. Several refused entries read `entries 2, 5`. A test or a log alert matching the quoted text matches `entry 2` instead. The `httpserver: <setting>:` prefix is unchanged.
- `NewTokenSet`'s refusal counts the tokens it names from one. The first configured secret reads `httpserver: token 1: token is empty`, where it printed the index. `TokenSetError.Index` and `First` still count from zero, as indexes into the slice you passed. A test or a log alert matching the old number reads one lower than the message now does.
- Then do the steps of every release in [Upgrading](docs/migrating.md), oldest first, since this list is the v1 to v2 move alone.

## Related projects

- [httpclient](https://github.com/cplieger/go/tree/main/httpclient) makes the requests your service sends out survive flaky servers. httpserver handles the requests coming in.
- [health](https://github.com/cplieger/go/tree/main/health) is the container liveness probe for a Docker `HEALTHCHECK`, and its `CheckHandler` answers a load balancer's readiness check.
- [access](https://github.com/cplieger/access) handles user logins and sessions. `NewStaticTokenVerifier` checks one configured machine credential, and `TokenSet` several.

## Documentation

- [Middleware](docs/middleware.md) covers ordering, recovery, security headers, compression, timeouts and rate limits.
- [Log lines](docs/logs.md) lists every line httpserver writes, with its level and fields.
- [Access logging and metrics](docs/access-logging.md) covers request ids, the log line and the metric hook.
- [Client IP, hosts and credentials](docs/trust-checks.md) covers proxy trust, the Host allowlist, cross-origin writes, loopback checks, credentials and failed-authentication limits.
- [Requests and responses](docs/requests-and-responses.md) covers the JSON helpers, the error envelope and its codes, body decoding and path checks.
- [Static assets and CSP hashes](docs/static-assets.md) covers embedded files, content types, caching and entity-tags.
- [Single-page apps and the outage page](docs/spa.md) covers `SPA`, its manifest, pages, policy and caching, the test helpers and `OutagePage`.
- [The two-port listener](docs/listener.md) covers the HTTPS and HTTP ports, the authority list, the local root and its rotation, the gates, protocol surfaces, trusted proxies, the conditions and what an app documents for its operator.
- [Server and shutdown](docs/server.md) covers timeouts, shutdown order, `ListenTLS` and the ops listener with its two forms of host check: a fixed `Hosts` list or a live `HostPolicy`.
- [Upstream images](docs/imagecache.md) covers `imagecache`: its options, what it keeps, serving and 304, its codes, eviction, restart and shutdown.
- [Upgrading](docs/migrating.md) lists, newest first, what each breaking v2 release asks you to change.

## Credits

`RateLimiter`'s refill and `Retry-After` math follows [golang.org/x/time/rate](https://pkg.go.dev/golang.org/x/time/rate), including its guard against a clock that moves backwards.

## Contributing

Issues and pull requests are welcome. See [CONTRIBUTING.md](CONTRIBUTING.md).

## Disclaimer

This project is built with care and follows security best practices, but it is intended for personal / self-hosted use. No guarantees of fitness for production environments. Use at your own risk.

This project was built with AI assistance. The human maintainer defines architecture, supervises implementation, and makes all final decisions.

## License

Apache-2.0. See [LICENSE](LICENSE).
