module github.com/cplieger/go/sse/v3/internal/ssefixture

go 1.27.5

require (
	github.com/cplieger/go/httpserver/v3 v3.0.0-dev.89
	github.com/cplieger/go/sse/v3 v3.0.0-dev.51.0.20261229100221-f07c2fd38eea
)

require (
	github.com/cplieger/go/core v1.0.0-dev.4 // indirect
	github.com/cplieger/go/health/v2 v2.1.0-dev.19 // indirect
	github.com/cplieger/go/proxyrule v1.0.0-dev.4 // indirect
	github.com/cplieger/go/ssrf/v2 v2.0.0-dev.27 // indirect
	golang.org/x/net v0.65.0 // indirect
)

replace github.com/cplieger/go/sse/v3 => ../..
