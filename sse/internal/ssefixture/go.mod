module github.com/cplieger/go/sse/v3/internal/ssefixture

go 1.27.4

require (
	github.com/cplieger/go/httpserver/v3 v3.0.0-dev.2
	github.com/cplieger/go/sse/v3 v3.0.0-00010101000000-000000000000
)

require (
	github.com/cplieger/go/errcode v1.0.0-dev.2 // indirect
	github.com/cplieger/go/ssrf v1.1.0 // indirect
	github.com/cplieger/go/textsafe v1.1.0 // indirect
	github.com/cplieger/go/urlform v1.2.0 // indirect
	golang.org/x/net v0.63.0 // indirect
)

replace github.com/cplieger/go/sse/v3 => ../..
