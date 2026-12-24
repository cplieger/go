module github.com/cplieger/go/outbound

go 1.27.5

require (
	github.com/cplieger/go/core v0.0.0
	golang.org/x/net v0.65.0
	pgregory.net/rapid v1.3.0
)

require golang.org/x/text v0.45.0 // indirect

replace github.com/cplieger/go/core => ../core
