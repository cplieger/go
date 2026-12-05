// Package wirefixture is the table jobhttp's tests serve: the job rows and
// two start rows, from which wiregen writes testdata/openapi.gen.json.
package wirefixture

import (
	"net/http"
	"reflect"

	"github.com/cplieger/go/httpserver/v2"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/jobhttp"
)

// The fixture's start rows: a scan, which waits for its kind's slot, and
// a batch, whose items take the slot one by one.
const (
	StartRow = "scans.start"
	BatchRow = "batches.start"
)

// Target is a scan's target, at most 64 bytes.
type Target string

// MaxBytes bounds a Target.
func (Target) MaxBytes() int { return 64 }

// Mode tells the fixture's job what to do, at most 16 bytes.
type Mode string

// MaxBytes bounds a Mode.
func (Mode) MaxBytes() int { return 16 }

// Items is a scan's item count, 0 to 10.
type Items int

// Range bounds Items.
func (Items) Range() (lo, hi int64) { return 0, 10 }

// ScanBody is the start row's request.
type ScanBody struct {
	Target Target `json:"target"`
	Mode   Mode   `json:"mode,omitempty"`
	Items  Items  `json:"items,omitempty"`
}

// Read and Write are the fixture's accesses: any session reads, and only a
// principal holding the write scope changes a job.
var (
	Read  = httpwire.Access{Class: httpwire.Session}
	Write = httpwire.Access{Class: httpwire.Scoped, Scope: WriteScope}
)

// WriteScope is the scope Write asks for.
const WriteScope = "write"

// Table answers the fixture table.
func Table() (*httpwire.Table, error) {
	c := httpwire.NewCatalog()
	if err := c.AddOwned(jobhttp.CodeSpecs()); err != nil {
		return nil, err
	}
	if err := c.Add("auth_required", httpserver.CodeSpec{Status: http.StatusUnauthorized, Remediation: "Sign in, then resend the request."}); err != nil {
		return nil, err
	}
	if err := c.Add("auth_forbidden", httpserver.CodeSpec{Status: http.StatusForbidden, Remediation: "Ask for a role that may change jobs."}); err != nil {
		return nil, err
	}
	return &httpwire.Table{
		Catalog: c,
		Prefix:  "/api",
		Endpoints: append(jobhttp.Endpoints(Read, Write),
			jobhttp.Start(StartRow, "/scans", Write, reflect.TypeFor[ScanBody]()),
			jobhttp.Start(BatchRow, "/batches", Write, reflect.TypeFor[ScanBody]())),
		Sources: []httpwire.FeedSource{{Name: "store", Log: true}, {Name: "live"}},
		Kinds:   []httpwire.FeedKind{{Name: "jobs", Source: "store"}, {Name: "job_counts", Source: "live"}},
	}, nil
}

// GuardCodes are the fixture guard's codes.
func GuardCodes(a httpwire.Access) []httpserver.ErrorCode {
	switch {
	case a.Class == httpwire.Public:
		return nil
	case a.Scope != "":
		return []httpserver.ErrorCode{"auth_required", "auth_forbidden"}
	}
	return []httpserver.ErrorCode{"auth_required"}
}
