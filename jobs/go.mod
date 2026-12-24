module github.com/cplieger/go/jobs

go 1.27.5

require (
	github.com/cplieger/go/api v0.0.0
	github.com/cplieger/go/process v0.0.0
)

require github.com/cplieger/go/core v0.0.0 // indirect

replace github.com/cplieger/go/core => ../core

replace github.com/cplieger/go/process => ../process

replace github.com/cplieger/go/api => /data/tmp/owners/api/go/api
