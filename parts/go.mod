module github.com/cplieger/go/parts

go 1.27.5

require (
	github.com/cplieger/bolttable/v2 v2.0.0
	github.com/cplieger/go/api v0.0.0
	github.com/cplieger/go/process v0.0.0
)

require (
	github.com/cplieger/go/core v0.0.0 // indirect
	github.com/cplieger/go/filesafe v1.3.0-dev.18 // indirect
	github.com/cplieger/go/slogx v1.2.0-dev.6 // indirect
	go.etcd.io/bbolt v1.5.1 // indirect
	golang.org/x/sys v0.51.0 // indirect
)

replace github.com/cplieger/go/core => ../core

replace github.com/cplieger/go/process => ../process

replace github.com/cplieger/go/api => ../api

replace github.com/cplieger/bolttable/v2 => ../bolttable
