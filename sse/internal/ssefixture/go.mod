module github.com/cplieger/go/sse/v3/internal/ssefixture

go 1.27.5

require (
	github.com/cplieger/go/httpserver/v3 v3.0.0-dev.93
	github.com/cplieger/go/sse/v3 v3.0.0-dev.55
)

require (
	github.com/cplieger/go/core v1.0.0-dev.21 // indirect
	github.com/cplieger/go/health/v2 v2.1.0-dev.21 // indirect
	github.com/cplieger/go/proxyrule v1.0.0-dev.4 // indirect
	github.com/cplieger/go/ssrf/v2 v2.0.0-dev.29 // indirect
	golang.org/x/net v0.65.0 // indirect
)

replace github.com/cplieger/go/sse/v3 => ../..
