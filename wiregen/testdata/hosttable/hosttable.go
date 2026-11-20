// Package hosttable holds a second fixture httpwire table, a host's own
// API beside the product table, generated to a document of its own.
package hosttable

import (
	"net/http"
	"reflect"

	"github.com/cplieger/go/httpwire"
)

// Status is the host's status.
type Status struct {
	Version string `json:"version"`
	Uptime  int64  `json:"uptime_s"`
}

// Restart is a restart request's body.
type Restart struct {
	Reason string `json:"reason"`
}

// Table answers a fresh, underived host table.
func Table() *httpwire.Table {
	public := httpwire.Access{Class: httpwire.Public}
	return &httpwire.Table{
		Catalog: httpwire.NewCatalog(),
		Prefix:  "/host",
		Endpoints: []httpwire.Endpoint{
			{
				Name: "host.status", Method: http.MethodGet, Path: "/host/status", Summary: "Host status", Description: "Reads the host's status.",
				Response: reflect.TypeFor[Status](), Access: public,
			},
			{
				Name: "host.restart", Method: http.MethodPost, Path: "/host/restart", Summary: "Restart", Description: "Restarts the host.",
				Request: reflect.TypeFor[Restart](), Access: public,
			},
		},
	}
}
