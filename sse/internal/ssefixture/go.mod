module github.com/cplieger/go/sse/v2/internal/ssefixture

go 1.27.5

require (
	github.com/cplieger/go/httpserver/v2 v2.0.4
	github.com/cplieger/go/sse/v2 v2.0.0-00010101000000-000000000000
)

require (
	github.com/cplieger/go/ssrf v1.1.2 // indirect
	github.com/cplieger/go/textsafe v1.1.1 // indirect
	github.com/cplieger/go/urlform v1.2.1 // indirect
	golang.org/x/net v0.65.0 // indirect
)

replace github.com/cplieger/go/sse/v2 => ../..
