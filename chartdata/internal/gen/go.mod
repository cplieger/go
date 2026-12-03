module github.com/cplieger/go/chartdata/internal/gen

go 1.27.4

require (
	github.com/cplieger/go/chartdata v0.0.0-00010101000000-000000000000
	github.com/cplieger/go/wiregen/v2 v2.4.0-dev.6
)

require (
	github.com/cplieger/go/errcode v1.0.0-dev.1 // indirect
	github.com/cplieger/go/filesafe v1.2.0 // indirect
	github.com/cplieger/go/measure/v2 v2.1.0 // indirect
	golang.org/x/mod v0.43.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/tools v0.53.0 // indirect
)

replace github.com/cplieger/go/chartdata => ../..

replace github.com/cplieger/go/wiregen/v2 => ../../../wiregen
