// Package hosttable holds a runner host's two listeners, trimmed from
// manade's host API: Table, the host's own rows under /api, and Ops, the
// operations rows at the root. Each table is generated to a document of its
// own and serves it as an ordinary row.
package hosttable

import (
	"net/http"
	"reflect"

	"github.com/cplieger/go/httpwire"
)

// Status is the host's status.
type Status struct {
	InstanceID string `json:"instance_id"`
	Version    string `json:"version"`
	Ready      bool   `json:"ready"`
}

// RunnerName is a runner's container name.
type RunnerName string

// Bytes bounds a runner name.
func (RunnerName) Bytes() (lo, hi int) { return 0, 64 }

// RunnerParams is a runner row's path.
type RunnerParams struct {
	Name RunnerName `json:"name"`
}

// Runner is one runner the host holds.
type Runner struct {
	Name    RunnerName `json:"name"`
	Profile string     `json:"profile"`
}

// RunnerList is every runner the host holds.
type RunnerList struct {
	Runners []Runner `json:"runners"`
}

// Event is one runner change, or a heartbeat with no runner.
type Event struct {
	Runner RunnerName `json:"runner,omitempty"`
}

// Health is the ops listener's liveness answer.
type Health struct {
	OK bool `json:"ok"`
}

// public admits every row: the listener that admitted the connection
// authenticates it before any row runs.
var public = httpwire.Access{Class: httpwire.Public}

// Table answers a fresh, underived table of the host's own rows.
func Table() *httpwire.Table {
	return &httpwire.Table{
		Catalog: emptyCatalog(),
		Prefix:  "/api",
		Areas: []httpwire.Area{
			{Name: "events", Description: "The host's change stream."},
			{Name: "runners", Description: "The runners the host holds."},
			{Name: "machine", Description: "The host itself."},
		},
		Endpoints: []httpwire.Endpoint{
			{
				Name: "machine.get", Method: http.MethodGet, Path: "/machine", Access: public,
				Summary: "Read the host's status", Description: "Answers the host's instance, version and readiness.",
				Response: reflect.TypeFor[Status](),
			},
			{
				Name: "runners.all", Method: http.MethodGet, Path: "/runners/all", Access: public,
				Summary: "List the runners", Description: "Answers every runner the host holds.",
				Response: reflect.TypeFor[RunnerList](),
			},
			{
				Name: "runners.delete", Method: http.MethodDelete, Path: "/runners/{name}", Access: public,
				Summary:     "Remove a runner",
				Description: "Removes the runner, answering its diagnostics tar, or 204 when it has none.",
				Kind:        httpwire.Raw, ContentTypes: []string{"application/x-tar"},
				Successes: []httpwire.Success{{Status: http.StatusNoContent}},
				Params:    reflect.TypeFor[RunnerParams](),
			},
			{
				Name: "events.stream", Method: http.MethodGet, Path: "/events", Access: public,
				Summary: "Stream runner changes", Description: "Streams each runner change and a heartbeat while none changes.",
				Kind: httpwire.Stream,
				Events: []httpwire.Event{
					{Name: "heartbeat", Data: reflect.TypeFor[Event]()},
					{Name: "runner", Data: reflect.TypeFor[Event]()},
				},
			},
		},
		Adapters: documentOnly(),
	}
}

// Ops answers a fresh, underived table of the operations listener's rows,
// at the root.
func Ops() *httpwire.Table {
	return &httpwire.Table{
		Catalog: emptyCatalog(),
		Areas:   []httpwire.Area{{Name: "ops", Description: "The operations listener's liveness and metrics."}},
		Endpoints: []httpwire.Endpoint{
			{
				Name: "ops.healthz", Method: http.MethodGet, Path: "/healthz", Access: public,
				Summary: "Read liveness", Description: "Answers while the process serves.",
				Response: reflect.TypeFor[Health](),
			},
			{
				Name: "ops.metrics", Method: http.MethodGet, Path: "/metrics", Access: public,
				Summary: "Read the metrics", Description: "Answers the process's metrics in the Prometheus text format.",
				Kind: httpwire.Raw, ContentTypes: []string{"text/plain"},
			},
		},
		Adapters: documentOnly(),
	}
}

// documentOnly lists a fresh DescriptionAdapter mounting its document row
// alone.
func documentOnly() []httpwire.AdapterUse {
	d := httpwire.DescriptionAdapter()
	return []httpwire.AdapterUse{{Adapter: &d, Mount: []string{httpwire.DocumentRow, httpwire.VersionRow}, Skip: []string{httpwire.ReferenceRow, httpwire.APICatalogRow}}}
}

// emptyCatalog is httpwire's built-in catalog, which never fails to build.
func emptyCatalog() *httpwire.Catalog {
	c, err := httpwire.NewCatalog()
	if err != nil {
		panic(err)
	}
	return c
}
