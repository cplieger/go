module github.com/cplieger/go/parts

go 1.27.5

require (
	github.com/cplieger/bolttable/v2 v2.0.0
	github.com/cplieger/go/api v0.0.0
	github.com/cplieger/go/core v0.0.0
	github.com/cplieger/go/outbound v0.0.0
	github.com/cplieger/go/process v0.0.0
)

require (
	go.etcd.io/bbolt v1.5.1 // indirect
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/text v0.45.0 // indirect
)

replace github.com/cplieger/go/core => ../core

replace github.com/cplieger/go/process => ../process

replace github.com/cplieger/go/api => ../api

replace github.com/cplieger/bolttable/v2 => ../bolttable

replace github.com/cplieger/go/outbound => ../outbound
