// Package wirefixture is the table jobhttp's tests serve: the job rows'
// adapter and two start rows, from which wiregen writes
// testdata/openapi.gen.json.
package wirefixture

import (
	"net/http"
	"reflect"

	"github.com/cplieger/go/errcode"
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

// Bytes bounds a Target.
func (Target) Bytes() (lo, hi int) { return 1, 64 }

// Mode tells the fixture's job what to do, at most 16 bytes.
type Mode string

// Bytes bounds a Mode.
func (Mode) Bytes() (lo, hi int) { return 0, 16 }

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
	Read  = httpwire.Access{Class: httpwire.Session, Schemes: []string{SessionScheme}}
	Write = httpwire.Access{Class: httpwire.Scoped, Schemes: []string{SessionScheme}, Scope: writeScope}
)

// SessionScheme is the fixture's one scheme, a session cookie.
const SessionScheme = "session"

// writeScope is the scope Write asks for.
const writeScope = "write"

// The fixture guard's refusals.
const (
	codeAuthRequired  errcode.Code = "auth_required"
	codeAuthForbidden errcode.Code = "auth_forbidden"
)

// Table answers the fixture table, mounting every row of a, jobhttp's
// adapter.
func Table(a *httpwire.Adapter) (*httpwire.Table, error) {
	c, err := httpwire.NewCatalog(map[errcode.Code]httpwire.Spec{
		codeAuthRequired:  {Status: http.StatusUnauthorized, Remediation: "Sign in, then resend the request.", NoEffect: true, PreLookup: true},
		codeAuthForbidden: {Status: http.StatusForbidden, Remediation: "Ask for a role that may use this request.", NoEffect: true, PreLookup: true},
	})
	if err != nil {
		return nil, err
	}
	return &httpwire.Table{
		Catalog: c,
		Prefix:  "/api",
		Schemes: []httpwire.Scheme{{Name: SessionScheme, Kind: httpwire.SchemeAPIKeyCookie, Param: "session"}},
		Endpoints: []httpwire.Endpoint{
			jobhttp.Start(StartRow, "/scans", Write, reflect.TypeFor[ScanBody]()),
			jobhttp.Start(BatchRow, "/batches", Write, reflect.TypeFor[ScanBody]()),
		},
		Adapters: []httpwire.AdapterUse{{
			Adapter: a,
			Mount:   []string{jobhttp.RowList, jobhttp.RowGet, jobhttp.RowHistory, jobhttp.RowCancel, jobhttp.RowDismiss, jobhttp.RowWake},
		}},
		Areas: []httpwire.Area{
			{Name: "scans", Description: "The fixture's scans, each started as a job."},
			{Name: "batches", Description: "The fixture's batches, each started as a job with one line per item."},
		},
		Sources: []httpwire.FeedSource{{Name: "store", Log: true}, {Name: "live"}},
		Kinds:   []httpwire.FeedKind{{Name: "jobs", Source: "store"}, {Name: "job_counts", Source: "live"}},
	}, nil
}

// GuardCodes are the fixture guard's codes.
func GuardCodes(a httpwire.Access) []errcode.Code {
	switch {
	case a.Class == httpwire.Public:
		return nil
	case a.Scope != "":
		return []errcode.Code{codeAuthRequired, codeAuthForbidden}
	}
	return []errcode.Code{codeAuthRequired}
}
