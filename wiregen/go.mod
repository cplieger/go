module github.com/cplieger/go/wiregen/v3

go 1.27.5

require (
	github.com/cplieger/go/core v1.0.0-dev.26
	github.com/cplieger/go/httpserver/v3 v3.0.0-dev.101
	github.com/cplieger/go/httpwire v1.0.0-dev.146
	github.com/santhosh-tekuri/jsonschema/v6 v6.0.3
	golang.org/x/tools v0.54.0
)

require (
	github.com/cplieger/go/health/v2 v2.1.0-dev.31 // indirect
	github.com/cplieger/go/proxyrule v1.0.0-dev.6 // indirect
	github.com/cplieger/go/sse/v3 v3.0.0-dev.55 // indirect
	github.com/cplieger/go/ssrf/v2 v2.0.0-dev.32 // indirect
	github.com/cplieger/go/textfold v1.0.0-dev.2 // indirect
	golang.org/x/mod v0.44.0 // indirect
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/text v0.45.0 // indirect
)

retract v3.0.0-dev.12 // requires httpwire v1.0.0-dev.15, which lacks the API it uses, so it does not build outside the workspace
