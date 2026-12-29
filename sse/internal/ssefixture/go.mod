module github.com/cplieger/go/sse/v3/internal/ssefixture

go 1.27.5

require (
	github.com/cplieger/go/httpserver/v3 v3.0.0-dev.88.0.20261229100211-4af3aa8a6419
	github.com/cplieger/go/sse/v3 v3.0.0-dev.51.0.20261229100221-f07c2fd38eea
)

require (
	github.com/cplieger/go/core v1.0.0-dev.3.0.20261229100134-dbf51ecb4665 // indirect
	github.com/cplieger/go/health/v2 v2.1.0-dev.18.0.20261229100147-febf90da4901 // indirect
	github.com/cplieger/go/proxyrule v1.0.0-dev.3.0.20261229100147-febf90da4901 // indirect
	github.com/cplieger/go/ssrf/v2 v2.0.0-dev.26.0.20261229100158-4b6f8d28dd0d // indirect
	golang.org/x/net v0.65.0 // indirect
)

replace github.com/cplieger/go/sse/v3 => ../..
