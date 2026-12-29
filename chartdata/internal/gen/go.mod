module github.com/cplieger/go/chartdata/v2/internal/gen

go 1.27.5

require (
	github.com/cplieger/go/chartdata/v2 v2.0.0-00010101000000-000000000000
	github.com/cplieger/go/wiregen/v3 v3.0.0-00010101000000-000000000000
	golang.org/x/mod v0.44.0
)

require (
	github.com/cplieger/go/errcode v1.0.0-dev.10 // indirect
	github.com/cplieger/go/filesafe v1.3.0-dev.24 // indirect
	github.com/cplieger/go/health/v2 v2.1.0-dev.18 // indirect
	github.com/cplieger/go/httpserver/v3 v3.0.0-dev.86 // indirect
	github.com/cplieger/go/httpwire v1.0.0-dev.116 // indirect
	github.com/cplieger/go/jsonx/v2 v2.0.0-dev.3 // indirect
	github.com/cplieger/go/masked v1.1.0-dev.5 // indirect
	github.com/cplieger/go/measure/v3 v3.0.0-dev.7 // indirect
	github.com/cplieger/go/proxyrule v1.0.0-dev.3 // indirect
	github.com/cplieger/go/sealed/v2 v2.0.0-dev.21 // indirect
	github.com/cplieger/go/slogx v1.2.0-dev.8 // indirect
	github.com/cplieger/go/sse/v3 v3.0.0-dev.46 // indirect
	github.com/cplieger/go/ssrf/v2 v2.0.0-dev.25 // indirect
	github.com/cplieger/go/textsafe v1.2.0-dev.4 // indirect
	github.com/cplieger/go/urlform v1.3.0-dev.6 // indirect
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/tools v0.54.0 // indirect
)

replace github.com/cplieger/go/chartdata/v2 => ../..

replace github.com/cplieger/go/wiregen/v3 => ../../../wiregen
