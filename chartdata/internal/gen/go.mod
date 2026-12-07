module github.com/cplieger/go/chartdata/internal/gen

go 1.27.4

require (
	github.com/cplieger/go/chartdata v0.0.0-00010101000000-000000000000
	github.com/cplieger/go/wiregen/v3 v3.0.0-00010101000000-000000000000
)

require (
	github.com/cplieger/go/errcode v1.0.0-dev.1 // indirect
	github.com/cplieger/go/filesafe v1.3.0-dev.1 // indirect
	github.com/cplieger/go/httpserver/v2 v2.0.0-dev.16 // indirect
	github.com/cplieger/go/httpwire v1.0.0-dev.20 // indirect
	github.com/cplieger/go/masked v1.0.0 // indirect
	github.com/cplieger/go/measure/v2 v2.1.0 // indirect
	github.com/cplieger/go/sealed v1.0.0-dev.6 // indirect
	github.com/cplieger/go/sse/v2 v2.3.0-dev.28 // indirect
	github.com/cplieger/go/ssrf v1.1.0 // indirect
	github.com/cplieger/go/textsafe v1.1.0 // indirect
	github.com/cplieger/go/urlform v1.2.0 // indirect
	golang.org/x/mod v0.43.0 // indirect
	golang.org/x/net v0.63.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/tools v0.53.0 // indirect
)

replace github.com/cplieger/go/chartdata => ../..

replace github.com/cplieger/go/wiregen/v3 => ../../../wiregen
