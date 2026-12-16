# Server and shutdown

This page is for a developer starting and stopping a httpserver server. It covers the server defaults, routing `net/http`'s own errors into `slog`, the shutdown sequence `Run` follows and the ops listener that serves `/healthz`, `/readyz` and `/metrics`.

## New

`New(handler, opts...)` returns an `*http.Server` with defaults that suit streaming:

| Field | Default |
| --- | --- |
| `ReadHeaderTimeout` | 10s, a slowloris guard |
| `IdleTimeout` | 120s |
| `MaxHeaderBytes` | 1 MiB |
| `ReadTimeout` | unset |
| `WriteTimeout` | unset |
| `ErrorLog` | the standard logger, or `WithSlogErrorLog` |

To change one, assign the field on the returned server, such as `srv.ReadTimeout = 30 * time.Second`. `New` has an option only where the option does more than assign a field, so `WithSlogErrorLog` is its one option.

With no read or write timeout, SSE, WebSocket and other long-lived responses work. A streaming app never sets `WriteTimeout`, because a write deadline cuts off a stream in progress.

Only header reading is bounded by time, so a slow request body is not. A handler that does not stream sets `ReadTimeout`. A streaming handler sets per-request deadlines with `http.ResponseController.SetReadDeadline` and `SetWriteDeadline` instead. `LimitBody` bounds the size of a body, not the time it takes to send.

`srv.MaxHeaderValueCount = 64` caps how many header values a request may carry, 500 (`http.DefaultMaxHeaderValueCount`) when left alone. A request refused by that cap, or by `MaxHeaderBytes`, gets its 431 below the handler. It therefore produces no access line and no security headers. Cap the header count at a proxy, or watch the server's own error log, if that refusal matters to you.

`New` leaves `Protocols` nil, `net/http`'s default set, which does not include unencrypted HTTP/2. Go 1.27 clears the header deadline once it accepts an unencrypted HTTP/2 connection, so adding `UnencryptedHTTP2` to `Protocols` takes away the `ReadHeaderTimeout` guard on those connections. `New` also leaves `DisableClientPriority` alone. Set it to true to schedule HTTP/2 streams round-robin in place of Go 1.27's RFC 9218 client priorities.

### net/http's own errors

`WithSlogErrorLog(level)` sends `net/http`'s connection-level lines into `slog` at `level`. The main one is `http: Accept error: ...; retrying`, the sign that the process has run out of file descriptors, which no request log reports.

The level is your choice. An accept failure is fatal for a service whose only job is answering probes, and a recoverable problem for one that retries.

Two of those lines can quote bytes the peer sent or the address your listener is bound to, and the option logs the length of that part in its place, keeping the remote address:

- `http2: server: error reading preface from client <addr>: bogus greeting "..."`, when an HTTP/2 client opens with something other than the connection preface, becomes `... bogus greeting of <n> bytes (redacted)`. Any other reason on that line, such as a socket read failure, whose text names the bound address, becomes `... reason of <n> bytes (redacted)`.
- `http: TLS handshake error from <addr>: <reason>` becomes `... reason of <n> bytes (redacted)`, because `crypto/tls` can quote the client's offer in the reason, such as the application protocols it asked for. `net/http`'s own reason for a plaintext request on a TLS port, `client sent an HTTP request to an HTTPS server`, is kept as it is.

Every other line passes through unchanged.

The option reads `slog.Default()` as each line is logged, so a server built before you install your process logger still logs through it. Any other `*log.Logger` is an assignment to `srv.ErrorLog`. With neither, `net/http`'s standard logger is used.

## Run

`Run(ctx, srv, ln, opts...)` serves `srv` on `ln` until `ctx` is cancelled, then shuts down. Bind `ln` before you call it, for example with `Listen`, so a port still in use fails before serving starts. `srv` and `ln` must not be nil.

When `ctx` is cancelled, `Run` sets one deadline, now plus the grace, and runs three steps against it:

1. The `WithPreDrain` hook, if one is registered.
2. `srv.Shutdown`, which drains in-flight requests.
3. The `WithTeardown` hook, if one is registered, for your application's teardown: closing what the handlers used.

Each step gets what the earlier steps left of the one budget, not a fresh window. `WithShutdownGrace(d)` sets the grace, 5 seconds by default.

Once `srv.Shutdown` starts, `Run` closes every connection that has not sent a request yet. `net/http` would otherwise count each one as active for up to 5 seconds ([golang/go#22682](https://go.dev/issue/22682)), so one silent client would hold the drain open. `Run` tracks this through `srv.ConnState`, and a hook you set there before calling `Run` still sees every state change.

`Run` treats `http.ErrServerClosed` as a clean stop. It returns a serve error joined with any shutdown error, the shutdown error alone, or nil after a clean stop.

`Run` serves your listener through a wrapper that keeps the bound address out of its errors, because net's own accept and close errors quote it. An accept failure reads as `httpserver: the listener could not accept a connection: too many open files`, and a close failure that `srv.Shutdown` or `srv.Close` returns reads as `httpserver: the listener could not be closed: the close failed`. The reasons are the socket-error phrases listed under [`RunWithOps`](#the-ops-listener). Each error wraps your listener's own, so `errors.Is` and `errors.As` still reach it, and a temporary accept failure is still retried. This covers `net/http`'s `http: Accept error: ...; retrying` line too, which quotes the same error. `Addr` is your listener's own; `srv.BaseContext` receives the wrapper, not your listener.

### The listener you give Run

While `Run` serves, `net/http` calls your listener's own `Accept`, and `srv.Shutdown` calls its `Close`. Both calls run in goroutines `Run` starts. So a panic in either ends the process, and a `recover` of yours around the `Run` call never sees it. A listener whose methods can panic is yours to contain, by wrapping it before you pass it in.

That is the one value of yours this package hands to the standard library, because serving a listener is `net/http` calling it. The close reasons below, `closing it panicked` among them, cover the listeners `RunWithOps` closes itself, which are the ones it is not serving.

Your `RunOption`s and your `WithPreDrain`, `WithTeardown` and `WithServeExit` hooks run in the `Run` call's own goroutine. A panic in one reaches your own `recover` around that call. Under `RunWithOps` the same options and hooks run in a goroutine it starts, so a panic there ends the process. Contain a hook that can panic before you pass it in.

### The pre-drain hook

`WithPreDrain(fn)` runs after `ctx` is cancelled and strictly before the drain starts. Use it to mark the instance unready so a load balancer stops sending traffic, and to end long-lived connections. The signal a load balancer reads is `/readyz` on [the ops listener](#the-ops-listener), so the hook clears what its `Readyz` handler reads. `/healthz` keeps answering 200 through the drain: a [health](https://github.com/cplieger/go/tree/main/health) `CheckHandler` answers 503 only once a check it reads turns unhealthy, so call `BeginDrain` on the `health.Status` that check reads, in this hook, if `/healthz` should report the drain too. Ending long-lived connections can mean cancelling the server's `BaseContext` or closing an SSE hub. Cancelling `BaseContext` ends every request's context, short ones included. To let those finish, cancel a context only your long-lived handlers watch. Otherwise `Shutdown` waits the whole grace for those connections. A nil `fn` is ignored, here and in `WithTeardown` and `WithServeExit`, so a nil never clears a hook set earlier.

### When Serve stops on its own

`Run` has two exits, and only one is the graceful sequence. When `Serve` returns before `ctx` is cancelled, because the accept loop died or you called `Shutdown` or `Close` yourself, only the listener is gone: the connections `Serve` already accepted keep running their handlers. `Run` still calls `srv.Shutdown` to wait for them, within the same grace. Neither `WithPreDrain` nor `WithTeardown` runs, and `Run` returns the serve error joined with any shutdown error, or the shutdown error alone after a stop you drove.

`WithServeExit(fn)` registers the teardown for that path. It runs after the drain, so `fn` waits, up to the grace, for every handler `Shutdown` waits for, and gets what the drain left of the grace. `Shutdown` does not wait for a hijacked connection, such as a WebSocket, and after your own `Close` it has nothing left to wait for, because `Close` lets go of every connection while its handler may still be running. A drain that times out still runs `fn`. Exactly one of the two paths runs per call. Without the option, `Run` drains and returns.

Because `fn` runs after the drain, it cannot end a handler the drain waits on. `net/http`'s `Shutdown` never cancels a request's context, so a handler that waits on a context only `fn` would cancel, such as a long-lived stream, holds the drain for the whole grace. Cancel that work from a function you register with `srv.RegisterOnShutdown`, which `Shutdown` starts as the drain begins, for example by cancelling the context your `srv.BaseContext` returns. Cancelling `BaseContext` ends every request's context, short ones included. To let those finish, cancel a context only your long-lived handlers watch. That function runs on the graceful path too, when its drain starts after the `WithPreDrain` hook.

`ctx` is still live there. So a teardown that waits on a goroutine stopped by the same signal context must cancel that context inside `fn`, or it waits out the whole grace. A teardown that does not depend on cancellation can go in both places: `Run(ctx, srv, ln, WithTeardown(teardown), WithServeExit(teardown))`.

### Telling errors apart

`Run`'s error can carry a deadline from two places. One is your own deadline inside a serve error, and the other is the shutdown grace running out. Both satisfy `errors.Is(err, context.DeadlineExceeded)`. A grace expiry is also wrapped in `ErrShutdownGraceExpired`, so `errors.Is(err, httpserver.ErrShutdownGraceExpired)` identifies it. A real serve error comes first and is never marked. A shutdown error that comes with it is joined after it, unmarked, so the mark means the grace expiry was the only failure.

`Run` reads both of the standard library's own sentinels by identity, never through your value's `Is` or `Unwrap`. A clean stop is `http.ErrServerClosed` itself, which is what `Serve` returns; an accept error of your listener's own that wraps that sentinel is returned to you, as the accept failure above, instead of being read as a clean stop. The grace expiry is the deadline this package set, which `Shutdown` answers as a bare `context.DeadlineExceeded`; a listener's own `Close` error returned by `Shutdown` is returned as the close failure above, unmarked, even one that wraps `context.DeadlineExceeded`.

`CausedByCancellation(ctx, err)` reports whether `err` is this context's cancellation, so a boundary can tell a routine stop from a fault that happened at the same moment. A true answer means `ctx` is ended at the moment of the query and `err` carries its stable `ctx.Err()` or its cancellation cause. A recorded `Listen` interruption also says what that bind observed at the handoff. A nil context, a nil error or a live context report false.

A cancellation cause whose value cannot be compared never matches by direct equality. A true answer then comes from the stable `ctx.Err()`, which a recorded `Listen` interruption always carries. It matches `context.Cause(ctx)` as well as `ctx.Err()`, which is what makes it usable at a `net/http` boundary. A cause given to `context.WithCancelCause` need not wrap `context.Canceled`, and `net/http` reports a cancelled operation as that cause itself.

A true answer is ordering, never causation. Two contexts cancelled the same way are indistinguishable, because `ctx.Err()` is a package-level sentinel, so what to do with a true answer stays your own policy.

### Waiting in a teardown

`AwaitDone(ctx, done)` waits until `done` closes or `ctx` expires, and reports whether `done` closed in time. It creates no timeout of its own and logs nothing. The `WithTeardown` hook already receives what is left of the grace, so a fresh deadline would be a budget the shutdown does not have.

After `ctx` fires, it checks `done` once more. A drain that used the whole grace hands the teardown an expired context. A `select` with both cases ready picks one at random, so the plain two-case wait sometimes reports a finished teardown as still running. A nil `done` never closes, so the wait then ends with `ctx`.

What to log, at which level, and what exit code to use stay your decisions for all three helpers.

## The HTTPS listener

`ListenTLS(ctx, setting, certs)` binds `setting` as `Listen` does and serves TLS on it from `certs.TLSConfig()`: HTTP/2, then HTTP/1.1, by ALPN, no session tickets, and the live serving certificate on every handshake, so a re-issued certificate is served from the next connection. Its errors are `Listen`'s. Set no `TLSConfig` on the `http.Server` you give `Run` for it: the listener carries it. The plain HTTP port of the [two-port listener](listener.md) binds with `Listen`, under the setting name `PLAIN_LISTEN_ADDR`.

## The ops listener

`/healthz`, `/readyz` and `/metrics` live on a listener of their own, the ops listener, so they never share a port with the app's product routes or its API. An app with no product port uses the same listener alone.

```go
listenAddr := httpserver.ListenAddr(envx.String("LISTEN_ADDR"), ":9737")
opsAddr := httpserver.ListenAddr(envx.String("OPS_LISTEN_ADDR"), ":9738")
if err := httpserver.CheckListenAddrs(
	httpserver.ListenSetting{Name: "LISTEN_ADDR", Addr: listenAddr},
	httpserver.ListenSetting{Name: "OPS_LISTEN_ADDR", Addr: opsAddr},
); err != nil {
	return err
}
var ready atomic.Bool
readyz := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
	if !ready.Load() {
		w.WriteHeader(http.StatusServiceUnavailable)
	}
})
ops, err := httpserver.ListenOps(ctx, httpserver.OpsConfig{
	Setting:      "OPS_LISTEN_ADDR",
	Addr:         opsAddr,
	Metrics:      reg.Handler(),
	Healthz:      health.CheckHandler(checks...),
	Readyz:       readyz,
	Hosts:        []string{"app.example.com", "prometheus.lan"},
	HostsSetting: "ALLOWED_HOSTS",
	Errors:       catalog.Responder(),
})
if err != nil {
	return err
}
ln, err := httpserver.Listen(ctx, httpserver.ListenSetting{Name: "LISTEN_ADDR", Addr: listenAddr})
if err != nil {
	return err
}
ready.Store(true) // the kernel queues connections from here, and Run serves them
return httpserver.RunWithOps(ctx, ops, httpserver.Served{
	Server:   httpserver.New(handler),
	Listener: ln,
	Options: []httpserver.RunOption{httpserver.WithPreDrain(func(ctx context.Context) {
		ready.Store(false) // the drain stops the product listener next
		release(ctx)
	})},
})
```

- `ListenAddr(value, def)` reads every listener setting, `LISTEN_ADDR` and `OPS_LISTEN_ADDR` alike. It cuts edge spaces and invisible runes (a zero-width space, a byte-order mark, a pasted line ending) from the raw value and answers `def` for a blank one. The app documents each `def`, such as `:9737` for `LISTEN_ADDR` and `:9738` for `OPS_LISTEN_ADDR`. With `def` `""`, a blank value turns that listener off: for `OPS_LISTEN_ADDR`, `ListenOps` binds nothing, `Addr` is nil and `RunWithOps` serves the product listeners alone. `Listen`, `CheckListenAddrs` and `ListenOps` read each address through the same trim, so a raw value passed straight to them is read as `ListenAddr` would read it. httpserver reads no environment.
- `CheckListenAddrs` takes every TCP listener the app opens, once, and refuses any two that would bind one socket, naming both settings and neither value, not even the port they share. Ports compare as `net.Listen` resolves them (`09737` is `9737`, `http` is `80`). A blank value, port 0 and a value with no resolvable port pass, and `net.Listen` reports the last.
  - Two addresses on one port clash when their hosts are equal after unmapping (`[::ffff:127.0.0.1]` is `127.0.0.1`). They clash when either host is unspecified (empty, `0.0.0.0` or `[::]`), and when either is a host name, which may resolve to the other's address.
  - On Linux Go's `tcp` listener on `[::]` also takes IPv4, so `[::]:9737` beside `0.0.0.0:9737` is refused.
- `Listen(ctx, setting)` binds one TCP listener. A blank address is an error. A held port (`EADDRINUSE`, or `WSAEADDRINUSE` on Windows) is retried every 250 ms for up to 5 s, for a restarted container whose previous process still holds it. Any other error, or `ctx` ending, fails at once. `ctx` is read before every attempt and again before the listener is handed back, and if that final check observes cancellation, `Listen` closes the listener and returns an error. Bind each product listener with it.
- `Listen`'s error names the setting and one fixed reason, as in `httpserver: cannot listen on LISTEN_ADDR: port already in use`. It carries neither the address nor the cause's own text, because a miswired setting can hold a credential and a resolver's error quotes the value it was given. To see which address failed, read that setting's value in your own configuration. The promise covers the error `Listen` returns, under every formatting verb, `%#v` included.
- Pass a setting identifier such as `LISTEN_ADDR` in `Name`. It is the one piece of caller text the message carries, cut to one line and 64 bytes of content, with `...` marking a longer name.
- `Listen`'s reasons are:
  - `no address` for a blank value.
  - `interrupted before the listener was bound` when `ctx` had already ended by the time the listener would have been handed back. `ctx` is read before every attempt and again after a bind succeeds, where the listener is closed instead of returned. `CausedByCancellation` reports that ordering on the returned error, never that the cancellation explains a failure. A bind that failed on its own while a signal arrived keeps its own reason, even when the cancellation cause carries the same errno. A resolver's own DNS timeout keeps the resolution reason while your `ctx` is live.
  - `port already in use` when the port is still held past the retry window.
  - `the host or port does not resolve` for a `*net.DNSError`.
  - one of a `*net.AddrError`'s fixed phrases, such as `missing port in address` or `invalid port`.
  - one of the socket-error phrases listed below.
  - `the address cannot be bound` for any other failure. That includes a `*net.AddrError` phrase net does not build from a constant of its own, because on some platforms that field holds caller text.
- The cause stays wrapped, so `errors.Is(err, syscall.EADDRINUSE)`, which holds on Windows too where Winsock answers `WSAEADDRINUSE`, `errors.As` to `*net.DNSError` or `*net.AddrError`, and `CausedByCancellation` all see through it.
  - For a bind that failed, one `Unwrap` yields the raw cause net returned, and that cause does carry the address. For a bind a cancellation stopped, it yields a join of `ctx.Err()` and the cancellation cause. That cause is whatever the caller gave `context.WithCancelCause`, except a cause that is itself an error value holding a nil pointer, which is dropped. The same rule drops `ctx.Err()` from that join when a context of your own answers it with such a value.
  - A cause whose own tree holds one is stored whole, and so is a cause whose value cannot be compared, such as a struct holding a slice. Walking a stored typed nil can panic. `errors.Is` calls `Unwrap` on every node, and a type whose `Unwrap` reads its receiver, such as `*net.OpError`, panics on a nil one. A typed nil of a type with no such method, such as `*net.AddrError`, is walked without a panic. `CausedByCancellation` compares a cause only when the compared value's own dynamic value is comparable, so an uncomparable one answers false rather than matching, and `==` on two distinct structs sharing an uncomparable dynamic field type never runs. Keep both out of a cancellation cause.
  - So log the error `Listen` returned, never a cause taken out of it. Hand `err.Error()`, not the error value, to anything that unwraps an error or walks its fields, such as a recursive field dumper or a handler that logs a cause. The value's redaction promise covers its own rendering and not what one `Unwrap` reaches.
  - Do not assert them with Testify's `assert.ErrorIs` or `assert.ErrorAs` either. A failed assertion there unwraps the error and prints each child's `Error()`, which writes the address into the test log. Assert a boolean `errors.Is` or `errors.As` check instead, and report `err.Error()` as the diagnostic. Formatting the error value itself, with `%v` or any other verb, stays safe.
  - No setting of this package puts the address back in its output, and the promise covers the output this package writes. Other parts of the process can still print the value. `Listen` itself writes no log line, but for a value holding a host name `GODEBUG=netdns=2` makes net's resolver print that name to stderr, and an `httptrace.DNSStart` hook you install receives the raw host.
  - A context of your own is read by this package alone, in your own goroutine. The network operation receives an adapter that forwards no method of yours: `Done` answers the channel read when the bind starts, `Deadline` answers what your context held at that moment, `Value` answers nil, and `Err()` answers nil while that channel is open and `context.Canceled`, or `context.DeadlineExceeded` for a deadline already passed, once it closes. net reads a context from goroutines of its own, `Done()` from the resolver's while a host name is looked up, and a panic there ends the process where no `recover` of yours can catch it. The cost of the nil `Value` is that an `httptrace` hook you install no longer observes `Listen`'s own resolution.
  - A context whose `Err()`, `Done()`, `Deadline()` or `Value()` panics panics the call that read it, in your own goroutine, where your own `recover` sees your own value. Four calls read your context: `Listen`, `ListenOps`, `RunWithOps` and `CausedByCancellation`. Put your `recover` at each one you call. Nothing of that value is rendered, logged or stored. No goroutine of this package or of the standard library calls those methods, because no context derived here has yours as its parent.
- Four sentences classify a socket failure against one closed set of phrases: `Listen`'s error, an accept failure on a listener `Run` serves, a close failure and an ops serve stop. The phrases are this package's own words and never the platform's text, because an unrecognised `syscall.Errno` prints as `errno` and its number, and that number can be the port from your own setting. They are `port already in use`, `the address is not available on this host`, `the address family is not supported`, `permission denied`, `the operation is not permitted`, `too many open files`, `the host has too many open files`, `no buffer space available`, `the host is out of memory`, `an input or output error`, `its descriptor is not valid`, `its descriptor is not a socket`, `the connection was aborted`, `the connection was reset`, `the operation timed out`, `an argument was invalid` and `its listener was closed`.
  - A failure outside that set takes the sentence's own generic reason, and the original error stays reachable with `errors.Is` and `errors.As`. The error value your listener returns is never rendered, because its `Is`, `Unwrap`, `As` and `Error` are your code.
  - On the pre-serve paths, the close paths and the two serve-stop classifications this package calls no method of a value whose type it does not own. It also hands no context and no error of yours to standard-library code that will call one, and the only listener it hands over is the one you give `Run` to serve. Both halves are the promise. Every escape this replaced was the standard library calling your method for this package: a watcher registered against your context, a forwarded `Value`, a child context derived from yours. The first half covers the closed set of methods these paths touch: an error's `Is`, `Unwrap`, `As` and `Error`, a context's `Done`, `Err`, `Value` and `Deadline`, a `net.Error`'s `Timeout` and `Temporary`, a listener's `Accept`, `Close` and `Addr`, and a `net.Addr`'s `String`. The second half means every context this package derives from, watches, or gives to a bind is one it built itself, out of values read once in your goroutine. Your listener reaches `net/http`'s accept loop under the boundary stated above, which is the one handoff left. Classification is a type switch over the standard library's own concrete error structs that reads their fields. So a hostile method of yours is never invoked, and classification cannot be panicked out of. An error of any other type is opaque and takes the generic reason. The reads this package does make are listed above: your context, in your own goroutine, and the two calls a listener answers.
  - The one call that cannot be avoided is `Close` itself. It runs in a worker whose result starts as a failure, so a `Close` that panics reports `closing it panicked`, one that ends without returning reports `closing it did not finish`, and one still running after one second reports `closing it did not finish in time`. The cleanup still closes every listener left. The bound is one second because closing a listener is a syscall: waiting past it would park the call, and the one `sync.Once` of the ops listener, for the life of the process.
- `ListenOps` binds through `Listen` before it returns, `Setting` naming the listener in its error. A nil `Metrics`, `Healthz` or `Readyz` is an error even with the listener off. When `ctx` ends before `RunWithOps` takes the listener, the listener closes.
- `Readyz` answers 200 once the app's own prerequisites are open and, where the app has one, its product listener serves, which is why the example sets `ready` after the product `Listen`. It answers 503 again from the pre-drain hook, as the example's `WithPreDrain` does, because the product listener stops serving when the drain starts while the ops listener answers until every product `Run` returns. An app with nothing to wait on answers 200 at once. It never fails because an upstream the app calls is unreachable: a readiness probe that tracks an upstream flaps on an outage the app cannot fix and takes the app out of service for someone else's failure.
- It answers `GET` and `HEAD` on `/healthz`, `/readyz` and `/metrics` only. Another path answers `not_found` and another method `method_not_allowed` with `Allow: GET, HEAD`, both as the error envelope through `Errors` (nil is `WriteError`). It matches the path exactly and never redirects, so `//healthz` and `/%2e/healthz` answer `not_found`, and it needs no `CanonicalPaths`.
- The listener checks `Host` in one of three forms, described below.
- All three routes log at Debug (`WithProbeLogLevel`) to `Logger`, and `Recoverer` answers a panic with `internal_error`. `ReadTimeout` is 10 s and `WriteTimeout` 30 s, since each route answers in one short response.
- `RunWithOps` serves each `Served` with `Run` and its `Options`, and the ops listener beside them, until `ctx` ends or one fails. A product listener's return, or an ops failure, stops the rest, and every error is returned, joined. The ops listener stops only after every product `Run` has returned, so `/healthz` answers through the drain. With no `Served`, it serves the ops listener alone.
  - Its own grace is then 1 s, and a request still running at its end is cut and logged at Warn, never returned. An ops failure drains within the same 1 s and closes the connections left before it stops the product listeners, which also starts cancelling each probe's request context. `Close` does not wait for a handler, so a probe that ignores its request context can still be running when a product `WithTeardown` runs. Keep such a probe off what the teardown closes.
  - One `Ops` serves once. The second call closes the listeners it was given and returns an error, so passing the same `Served` twice closes what the first call is serving.
  - A listener it owns that will not close is reported as `httpserver: OPS_LISTEN_ADDR could not be closed: too many open files` for the ops listener and `httpserver: the listener of Served 0 could not be closed: too many open files` for a product one. A join over several listeners identifies each listener whose `Close` reported an error, with no address. It does not say that any socket stayed open, because a listener can release its socket and still return an error.
  - The reasons are the socket-error phrases above, `the close failed` for anything else, `closing it panicked` when `Close` itself panicked, `closing it did not finish` when the call ended without returning a result, and `closing it did not finish in time` when it was still running one second in. The close's own cause stays wrapped, except a panic, whose value is dropped.
  - A close result that is only an already-closed condition is not a failure. That means `net.ErrClosed` itself, or a nest of `*net.OpError` and `*os.SyscallError` whose innermost `Err` field holds that sentinel, the shapes net returns for a second close, read up to eight levels deep.
  - A close error that wraps `net.ErrClosed` in another type, an `errors.Join` included, is reported with the generic reason instead. That is deliberate: hiding a real cleanup failure is the worse outcome, and a wrapper of your own can report `net.ErrClosed` through `Unwrap` while reporting a genuine `EIO` through its own `Is`. The whole result stays wrapped, so `errors.Is` on the report still reaches both.
- An ops serve loop that fails reads as `httpserver: OPS_LISTEN_ADDR stopped: its listener was closed`. It names the setting and one fixed reason. It never names the bound address or its port, because those are that setting's value and a miswired value can be a credential, the port included. The reasons are the socket-error phrases above and `the serve loop failed` for anything else.
  - The cause stays wrapped as `Listen`'s is, so `errors.Is(err, net.ErrClosed)` and `errors.As` to a `*net.OpError` both see through it.
  - A product listener's accept and close errors name it as `the listener of Served 0`, and so on by index, and carry no address either.
  - Never log a cause taken out of these errors, because net's own accept error quotes the bound address. The Warn line for a request cut at the grace's end names the setting and the grace, not the address.
- A stop that ends `ctx` can close the ops listener before `RunWithOps` claims it. Every app that passes one signal context to both `ListenOps` and `RunWithOps` has that window, which runs from the moment `ListenOps` returns to the moment `RunWithOps` claims the listener. A signal that arrives before the product `Listen` above takes that call's error return instead.
  - A requested stop is a clean stop: every listener given closes and `RunWithOps` returns nil, or the close failure above when one of them would not close. A Warn line names the setting and one fixed reason for what the listen context observed, so the stop is not lost. The reasons are `its context was cancelled`, `its context's deadline passed` and `its context ended`.
  - That line says the run context has ended and claims no shared cause, because two contexts can end from unrelated events and the call observes only that both ended. No caller needs an `errors.Is` arm for it.
  - With `ctx` still live there, `ListenOps`'s context alone ended, and the error is `httpserver: OPS_LISTEN_ADDR closed before serving: its context was cancelled`, built from that same set of reasons.
  - The return is a join, so `errors.Unwrap` on it answers nil. The cancellation cause stays reachable with `errors.Is` and `errors.As` on the returned error, dropped on the same typed-nil rule as `Listen`'s. The listen context's own sentinel is not joined there, so `errors.Is(err, context.Canceled)` can be false on it where it holds on an interrupted bind. Read this error with `CausedByCancellation` given the context you passed `ListenOps`, which reads the recorded interruption and answers true. Given the `RunWithOps` context, which is still live, it answers false, as it does for the nil return above whatever context it is given.

### The ops listener's host check

A DNS rebinding page on the network can point its own name at the ops port and read what `/healthz`, `/readyz` and `/metrics` answer. Pick the form that matches what those routes hold:

- **A fixed `Hosts` list**, the default. A `Host` outside the list answers 403 `host_not_allowed`, as on every listener. With no `Hosts` (nil, empty or all blank) and no `HostPolicy`, the list is empty and only a request from this host's own network stack passes, as described below, so a scraper that reaches the port by a name or an address must have it listed. Bind `Addr` to `127.0.0.1`, or to a network only your scrapers reach, to keep the port private. An entry is a host name or an IP literal (`192.0.2.10`, `2001:db8::1` or `[2001:db8::1]`), compared exactly after `CanonicalHost`. An entry no `Host` can match is dropped and the check stays on: `ListenOps` starts and logs one Warn line, `httpserver: dropped the ops host entries no Host can match; the Host check stays active`, whose `setting` attribute names `HostsSetting`, the setting the entries came from (`OpsConfig.Hosts` when it is blank), and whose `positions` attribute holds the dropped entries' positions counting from 1, never their text, so a bad first entry logs as 1. `HostSettingRefusals`, which `ParseHostSetting` returns, stays zero-based. The refusal's remediation names `HostsSetting` too, `Add this request's host name to ALLOWED_HOSTS, or use a host name it lists.`, when `Errors` is nil. When `Errors` writes from your app's catalog, give the catalog `HostRefusalSpecs(HostsSetting)`. A blank `HostsSetting` keeps `CodeSpecs`' sentence.
- **A live `HostPolicy`.** Use it when your `/metrics` or `/healthz` names something a page on the network must not read, such as private repository names, and the names the port answers change at run time or include any IP literal. `HostPolicy` is called on each request, from many goroutines at once, and the `Host` is checked against the `*HostPolicy` it returns, so a policy the app swaps in (for a public URL saved in its settings) applies from the next request with no restart. Build the policy with `ParseHostSetting`, adding `WithDirectHosts(true)` to admit any address and `localhost`. A refusal answers `host_not_allowed` through `Errors`, not the policy's `WithHostResponder`, or, when `Errors` is nil, with `WriteError`'s envelope carrying the policy's own remediation, and logs through the policy's `WithHostAllowlistLogger`. The returned policy always checks, even one parsed from no non-blank entry: before a public URL is saved, `ParseHostSetting` over no entries with `WithDirectHosts(true)` admits only IP literals and `localhost`. A nil return refuses every `Host` that `LoopbackRequest` does not pass, logged to `Logger`, so a live source with nothing to say keeps the port closed. Setting `HostPolicy` beside a non-blank `Hosts` fails `ListenOps`, naming both fields.

```go
var live atomic.Pointer[httpserver.HostPolicy]
live.Store(publicPolicy(settings.PublicURL())) // and again whenever the setting is saved
ops, err := httpserver.ListenOps(ctx, httpserver.OpsConfig{
	Setting:    "OPS_LISTEN_ADDR",
	Addr:       opsAddr,
	Metrics:    reg.Handler(),
	Healthz:    health.CheckHandler(checks...),
	Readyz:     readyz,
	HostPolicy: live.Load,
	Errors:     catalog.Responder(),
})
```

Under the fixed list and the live policy alike, a request passes whatever the list or policy says only when `LoopbackRequest` holds: the socket peer and the `Host` both name this host, either a loopback peer with `localhost` or a loopback address as its `Host`, or a peer at the listener's own address with that address as its `Host`. So the image's healthcheck on `127.0.0.1` works, while a page that resolves its own name to `127.0.0.1` is still refused.
