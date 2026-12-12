// Package httpserver is server-side HTTP plumbing on top of net/http:
// request-id and bounded access logging (Logging), composable middleware
// (Chain, Recoverer, SecurityHeaders, Gzip, RouteTimeout, RouteDeadline,
// RateLimiter, KeyedRateLimiter, NoStore, LoopbackOnly), a spoof-aware
// ClientIP and ResolveClient, a Host allowlist (HostPolicy), a cross-origin
// write guard (CrossOrigin), one JSON error envelope (WriteError), request
// preludes (LimitBody, RequireMethod, DecodeBody), StaticHandler, single-page
// app serving (SPA, OutagePage), static credential checks, ClassifyBind, a
// graceful server (New, Run, Listen), the ops listener (ListenOps, RunWithOps)
// and the two-port listener (OpenCerts, ListenTLS, NewAuthorities,
// NewTrustedProxies, HTTPSGate, HTTPGate). Package httpservertest checks an
// app's use of them.
//
// Middleware is func(http.Handler) http.Handler and Chain lists the outermost
// first, so Chain(mux, Logging(), Recoverer(), SecurityHeaders()) logs a
// recovered panic as its 500.
package httpserver
