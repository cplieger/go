module github.com/cplieger/go/chartdata/v2/internal/gen

go 1.27.5

require (
	github.com/cplieger/go/chartdata/v2 v2.0.0-dev.21
	github.com/cplieger/go/wiregen/v3 v3.0.0-dev.104
	golang.org/x/mod v0.44.0
)

require (
	github.com/cplieger/go/core v1.0.0-dev.26 // indirect
	github.com/cplieger/go/health/v2 v2.1.0-dev.30 // indirect
	github.com/cplieger/go/httpserver/v3 v3.0.0-dev.100 // indirect
	github.com/cplieger/go/httpwire v1.0.0-dev.147 // indirect
	github.com/cplieger/go/measure/v3 v3.0.0-dev.9 // indirect
	github.com/cplieger/go/proxyrule v1.0.0-dev.5 // indirect
	github.com/cplieger/go/sse/v3 v3.0.0-dev.55 // indirect
	github.com/cplieger/go/ssrf/v2 v2.0.0-dev.31 // indirect
	github.com/cplieger/go/textfold v1.0.0-dev.2 // indirect
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	golang.org/x/tools v0.54.0 // indirect
)

replace github.com/cplieger/go/chartdata/v2 => ../..

replace github.com/cplieger/go/wiregen/v3 => ../../../wiregen
