package httpwire_test

import (
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
)

type (
	jobID    string
	jobState string
	jobQuery struct {
		State jobState `json:"state,omitempty"`
	}
	// jobsQuery is the List row's query: a page and the state filter.
	jobsQuery struct {
		httpwire.Page
		State jobState `json:"state,omitempty"`
	}
	jobParams struct {
		ID jobID `json:"id"`
	}
	// aParams and bParams are the ambiguous pair's wildcards.
	aParams struct {
		A jobID `json:"a"`
	}
	bParams struct {
		B jobID `json:"b"`
	}
	job struct {
		ID string `json:"id"`
	}
	startRequest struct {
		Kind string `json:"kind"`
	}
	nudge struct {
		At int64 `json:"at"`
	}
	otherBody struct {
		Name string `json:"name"`
	}
	changed struct {
		Kinds []string `json:"kinds"`
	}
)

func (jobID) Bytes() (lo, hi int)    { return 0, 64 }
func (jobState) Bytes() (lo, hi int) { return 0, 16 }

var (
	errJobMissing = errors.New("job missing")
	errRunMissing = errors.New("run missing")
	errLocked     = errors.New("locked")
	errStray      = errors.New("stray")
)

// jobOwner answers two sentinels with one code and keeps a third inside.
func jobOwner() *httpwire.Owner {
	return &httpwire.Owner{
		Name: "jobs",
		Codes: []httpwire.OwnerCode{
			{Err: errJobMissing, Code: "job_missing"},
			{Err: errRunMissing, Code: "job_missing"},
		},
		Sentinels: map[string]error{"ErrJobMissing": errJobMissing, "ErrRunMissing": errRunMissing, "ErrLocked": errLocked},
		Outside:   map[string]string{"ErrLocked": "retried inside the package"},
	}
}

// fixtureCatalog holds fixtureSpecs and more.
func fixtureCatalog(t testing.TB, more ...map[errcode.Code]httpwire.Spec) *httpwire.Catalog {
	t.Helper()
	return newCatalog(t, append([]map[errcode.Code]httpwire.Spec{fixtureSpecs()}, more...)...)
}

// fixtureSpecs is the fixture table's own codes.
func fixtureSpecs() map[errcode.Code]httpwire.Spec {
	specs := guardSpecs(map[errcode.Code]int{
		"auth_required":             http.StatusUnauthorized,
		"auth_forbidden":            http.StatusForbidden,
		"auth_recent_auth_required": http.StatusForbidden,
	})
	for code, status := range map[errcode.Code]int{
		"job_missing":      http.StatusNotFound,
		"job_running":      http.StatusConflict,
		"auth_bad_request": http.StatusBadRequest,
	} {
		specs[code] = httpwire.Spec{Status: status, Remediation: "Fix it."}
	}
	return specs
}

// guardSpecs is the fixture guard's refusals: PreLookup, as a Guard's codes
// must be, and NoEffect.
func guardSpecs(codes map[errcode.Code]int) map[errcode.Code]httpwire.Spec {
	out := map[errcode.Code]httpwire.Spec{}
	for code, status := range codes {
		out[code] = httpwire.Spec{Status: status, Remediation: "Sign in.", NoEffect: true, PreLookup: true}
	}
	return out
}

// guardCodes is a fixture guard's codes: every authenticated class may be
// unauthenticated, a key may lack its scope, a key on a PersonOnly row is
// refused, and a step-up may be due.
func guardCodes(a httpwire.Access) []errcode.Code {
	var codes []errcode.Code
	switch a.Class {
	case httpwire.Public:
		return nil
	case httpwire.Session:
		codes = []errcode.Code{"auth_required"}
		if a.Scope != "" {
			codes = append(codes, "auth_forbidden")
		}
	case httpwire.Key, httpwire.Scoped:
		codes = []errcode.Code{"auth_required", "auth_forbidden"}
	}
	if a.PersonOnly {
		codes = append(codes, "person_required")
	}
	if a.RecentAuth != 0 {
		codes = append(codes, "auth_recent_auth_required")
	}
	return codes
}

var (
	session = httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}}
	public  = httpwire.Access{Class: httpwire.Public}
)

// fixtureSchemes is the session cookie every fixture table with a row that
// is not Public offers, and the rows accept.
func fixtureSchemes() []httpwire.Scheme {
	return []httpwire.Scheme{{Name: "session", Kind: httpwire.SchemeAPIKeyCookie, Param: "sid"}}
}

// keyScheme is an API key as a bearer token, for a table with a row
// accepting one.
var keyScheme = httpwire.Scheme{Name: "key", Kind: httpwire.SchemeBearer}

// fixtureTable holds one row per feature; Derive accepts it.
func fixtureTable(t *testing.T) *httpwire.Table {
	t.Helper()
	return &httpwire.Table{
		Schemes:       fixtureSchemes(),
		Prefix:        "/api",
		Catalog:       fixtureCatalog(t),
		ClientVersion: true,
		Areas:         fixtureAreas(),
		Lists:         session,
		Endpoints: []httpwire.Endpoint{
			{
				Name: "jobs.list", Method: http.MethodGet, Path: "/jobs", Summary: "List jobs", Description: "Lists the jobs.", List: true,
				Query: reflect.TypeFor[jobsQuery](), Response: reflect.TypeFor[httpwire.List[job]](), Access: session, Changes: []string{"jobs", "status"},
			},
			{
				Name: "job.get", Method: http.MethodGet, Path: "/jobs/{id}", Summary: "Read a job", Description: "Reads one job.",
				Params: reflect.TypeFor[jobParams](), Response: reflect.TypeFor[job](), Access: session, Owners: []*httpwire.Owner{jobOwner()},
				Changes: []string{"jobs"},
			},
			{
				Name: "jobs.start", Method: http.MethodPost, Path: "/jobs", Summary: "Start a job", Description: "Starts a job.",
				Request: reflect.TypeFor[startRequest](), Response: reflect.TypeFor[job](), Status: http.StatusAccepted,
				Access: httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session"}, Scope: "operate"}, Codes: []errcode.Code{"job_running"},
				Keyed: true, Window: 24 * time.Hour,
				Reasons: map[errcode.Code]httpwire.ReasonSet{"job_running": {Listed: []string{"running"}}},
			},
			{
				Name: "settings.save", Method: http.MethodPut, Path: "/settings", Summary: "Save sign-in", Description: "Saves the sign-in methods.",
				Request: reflect.TypeFor[otherBody](), Access: httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}, PersonOnly: true, RecentAuth: httpwire.RecentStepUp},
				PersonActions: []string{"sign_in_methods"}, IfMatch: true,
			},
			{
				Name: "archive.export", Method: http.MethodPost, Path: "/archive/export", Summary: "Export", Description: "Exports an archive.",
				Kind: httpwire.Raw, ContentTypes: []string{"application/zip"}, Access: session, PersonActions: []string{"accounts_archive"},
			},
			{
				Name: "events.wait", Method: http.MethodGet, Path: "/events/wait", Summary: "Wait", Description: "Waits for a nudge.",
				Response: reflect.TypeFor[nudge](), Successes: []httpwire.Success{{Status: http.StatusNoContent}}, Access: session, Held: true,
			},
			{
				Name: "live.stream", Method: http.MethodGet, Path: "/stream", Summary: "Stream", Description: "Streams changes.",
				Kind: httpwire.Stream, Access: session, Events: []httpwire.Event{{Name: "changed", Data: reflect.TypeFor[changed]()}},
			},
			{
				Name: "auth.sso", Method: http.MethodGet, Path: "/sso", Summary: "Sign in", Description: "Redirects to the provider.",
				Kind: httpwire.Redirect, Access: public,
			},
		},
	}
}

func row(tb *httpwire.Table, name string) *httpwire.Endpoint {
	for i := range tb.Endpoints {
		if tb.Endpoints[i].Name == name {
			return &tb.Endpoints[i]
		}
	}
	panic("no fixture row " + name)
}

func TestDeriveAcceptsFixtureTable(t *testing.T) {
	got, err := httpwire.Derive(described(fixtureTable(t)), guardCodes)
	if err != nil {
		t.Fatalf("Derive: %v", err)
	}
	if got.MaxBody != 64<<10 {
		t.Errorf("MaxBody = %d, want the 64 KiB default", got.MaxBody)
	}
	if len(got.Endpoints) != 10 {
		t.Errorf("Derive answers %d rows, want the fixture's eight and the two of its live lists", len(got.Endpoints))
	}
}

// Derive writes each row's default Status, as it fills Errors and MaxBody,
// and keeps a Status the row sets.
func TestDeriveWritesTheDefaultStatus(t *testing.T) {
	got, err := httpwire.Derive(described(fixtureTable(t)), guardCodes)
	if err != nil {
		t.Fatalf("Derive: %v", err)
	}
	for name, want := range map[string]int{
		"jobs.list":      http.StatusOK,
		"archive.export": http.StatusOK,
		"settings.save":  http.StatusNoContent,
		"auth.sso":       http.StatusFound,
		"jobs.start":     http.StatusAccepted,
		"live.stream":    http.StatusOK,
		"events.wait":    http.StatusOK,
	} {
		if st := row(got, name).Status; st != want {
			t.Errorf("%s: Status = %d, want %d", name, st, want)
		}
	}
}

func TestDeriveKeepsAnExplicitMaxBody(t *testing.T) {
	tb := fixtureTable(t)
	tb.MaxBody = 1 << 20
	got, err := httpwire.Derive(described(tb), guardCodes)
	if err != nil {
		t.Fatal(err)
	}
	if got.MaxBody != 1<<20 {
		t.Errorf("MaxBody = %d, want 1 MiB", got.MaxBody)
	}
}

func TestDeriveLeavesItsInputAlone(t *testing.T) {
	tb := fixtureTable(t)
	row(tb, "jobs.list").Access.Scope, row(tb, "jobs.list").Access.Or = "read", []string{"edit"}
	row(tb, "live.stream").Events[0].Readers = httpwire.Access{Class: httpwire.Scoped, Scope: "read", Or: []string{"edit"}}
	got, err := httpwire.Derive(described(tb), guardCodes)
	if err != nil {
		t.Fatal(err)
	}
	if tb.MaxBody != 0 {
		t.Errorf("input MaxBody = %d, want 0", tb.MaxBody)
	}
	for _, name := range []string{"jobs.list", "job.get"} {
		if e := row(tb, name).Errors; e != nil {
			t.Errorf("input row %s Errors = %v, want nil", name, e)
		}
	}
	row(got, "jobs.start").Codes[0] = "changed"
	row(got, "jobs.start").Reasons["job_running"].Listed[0] = "changed"
	row(got, "job.get").Changes[0] = "changed"
	row(got, "jobs.list").Access.Or[0] = "changed"
	row(got, "live.stream").Events[0].Readers.Or[0] = "changed"
	if c := row(tb, "jobs.start").Codes[0]; c != "job_running" {
		t.Errorf("an edit of the derived Codes reached the input: %q", c)
	}
	if r := row(tb, "jobs.start").Reasons["job_running"].Listed[0]; r != "running" {
		t.Errorf("an edit of the derived Reasons reached the input: %q", r)
	}
	if c := row(tb, "job.get").Changes[0]; c != "jobs" {
		t.Errorf("an edit of the derived Changes reached the input: %q", c)
	}
	if s := row(tb, "jobs.list").Access.Or[0]; s != "edit" {
		t.Errorf("an edit of the derived Access reached the input: %q", s)
	}
	if s := row(tb, "live.stream").Events[0].Readers.Or[0]; s != "edit" {
		t.Errorf("an edit of the derived Readers reached the input: %q", s)
	}
}

// everyRow is every row's tail: the codes the gates answer before any
// route, then httpwire's own, then account_mismatch on a row that is not
// Public.
var everyRow = slices.Concat(httpserver.PreRouteCodes(), []errcode.Code{"internal_error", "internal_not_run", "not_found", "method_not_allowed", "account_mismatch"})

var keyedCodes = []errcode.Code{
	"idempotency_key_invalid", "idempotency_key_required", "idempotency_key_reused", "idempotency_in_flight",
	"idempotency_store_full",
	"idempotency_credential_changed", "store_unavailable", "outcome_unknown",
}

func join(parts ...[]errcode.Code) []errcode.Code { return slices.Concat(parts...) }

func TestUnionOfEachRow(t *testing.T) {
	want := map[string][]errcode.Code{
		"jobs.list": join([]errcode.Code{"bad_query", "cursor_invalid", "sealing_key_unavailable", "idempotency_key_unsupported", "upgrade_required", "auth_required"}, everyRow),
		"job.get":   join([]errcode.Code{"job_missing", "invalid_path", "idempotency_key_unsupported", "upgrade_required", "auth_required"}, everyRow),
		"jobs.start": join([]errcode.Code{"job_running", "unsupported_media_type", "bad_body", "body_too_large", "invalid_body"}, keyedCodes,
			[]errcode.Code{"wire_mismatch", "rate_limited", "upgrade_required", "auth_required", "auth_forbidden"}, everyRow),
		"settings.save": join([]errcode.Code{
			"unsupported_media_type", "bad_body", "body_too_large", "invalid_body", "if_match_required", "if_match_invalid", "stale_version", "idempotency_key_unsupported",
			"wire_mismatch", "person_required", "upgrade_required", "auth_required", "auth_recent_auth_required",
		}, everyRow),
		"archive.export": join([]errcode.Code{
			"http11_required", "idempotency_key_unsupported", "wire_mismatch", "person_required",
			"upgrade_required", "auth_required", "auth_recent_auth_required",
		}, everyRow),
		"events.wait": join([]errcode.Code{"idempotency_key_unsupported", "held_limit", "upgrade_required", "auth_required"}, everyRow),
		"live.stream": join([]errcode.Code{"idempotency_key_unsupported", "held_limit", "upgrade_required", "auth_required"}, everyRow),
		// A Public row reads no account, so account_mismatch is not in its union.
		"auth.sso": join([]errcode.Code{"idempotency_key_unsupported", "upgrade_required"}, everyRow[:len(everyRow)-1]),
	}
	got, err := httpwire.Derive(described(fixtureTable(t)), guardCodes)
	if err != nil {
		t.Fatal(err)
	}
	for name, w := range want {
		t.Run(name, func(t *testing.T) {
			ep := row(got, name)
			if !slices.Equal(ep.Errors, w) {
				t.Errorf("Errors =\n %v\nwant\n %v", ep.Errors, w)
			}
			if u := httpwire.Union(got, ep, guardCodes); !slices.Equal(u, ep.Errors) {
				t.Errorf("Union = %v, want Derive's Errors %v", u, ep.Errors)
			}
		})
	}
}

// A row publishes a store code exactly when it can answer it: through an
// owner mapping the store's error, through its Guard's Codes, or, for
// store_unavailable, through its replay store on a Keyed row.
func TestUnionHoldsAStoreCodeOnlyFromItsSource(t *testing.T) {
	withAccounts := func(a httpwire.Access) []errcode.Code {
		if a.Class == httpwire.Public {
			return nil
		}
		return append(guardCodes(a), "accounts_unavailable")
	}
	for name, tc := range map[string]struct {
		row   string
		edit  func(*httpwire.Endpoint)
		guard func(httpwire.Access) []errcode.Code
		code  errcode.Code
		want  bool
	}{
		"a row listing no store owner":           {"job.get", nil, guardCodes, "store_unavailable", false},
		"a row whose owner maps the store error": {"job.get", func(ep *httpwire.Endpoint) { ep.Owners = append(ep.Owners, storeOwner()) }, guardCodes, "store_unavailable", true},
		"a Keyed row, through its replay store":  {"jobs.start", nil, guardCodes, "store_unavailable", true},
		"a Guard whose Codes omit the accounts":  {"job.get", nil, guardCodes, "accounts_unavailable", false},
		"a Guard whose Codes list the accounts":  {"job.get", nil, withAccounts, "accounts_unavailable", true},
		"a Public row under that Guard":          {"auth.sso", nil, withAccounts, "accounts_unavailable", false},
		"no Guard":                               {"job.get", nil, nil, "accounts_unavailable", false},
	} {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			ep := row(tb, tc.row)
			if tc.edit != nil {
				tc.edit(ep)
			}
			if got := slices.Contains(httpwire.Union(tb, ep, tc.guard), tc.code); got != tc.want {
				t.Errorf("%s in the union = %v, want %v", tc.code, got, tc.want)
			}
		})
	}
}

func TestUnionWithoutClientVersionOrGuard(t *testing.T) {
	tb := fixtureTable(t)
	tb.ClientVersion = false
	want := join([]errcode.Code{"bad_query", "cursor_invalid", "sealing_key_unavailable", "idempotency_key_unsupported"}, everyRow)
	if e := httpwire.Union(tb, row(tb, "jobs.list"), nil); !slices.Equal(e, want) {
		t.Errorf("Errors = %v, want %v", e, want)
	}
}

func TestUnionListRowCarriesItsCursorCodes(t *testing.T) {
	tb := fixtureTable(t)
	u := httpwire.Union(tb, row(tb, "jobs.list"), guardCodes)
	want := join([]errcode.Code{"bad_query", "cursor_invalid", "sealing_key_unavailable", "idempotency_key_unsupported", "upgrade_required", "auth_required"}, everyRow)
	if !slices.Equal(u, want) {
		t.Errorf("Union = %v, want %v", u, want)
	}
}

func TestUnionHoldsSealingKeyUnavailableOnListRowsOnly(t *testing.T) {
	for name, tc := range map[string]struct {
		row  string
		edit func(*httpwire.Endpoint)
		want bool
	}{
		"a List row":        {"jobs.list", nil, true},
		"a Public List row": {"jobs.list", func(ep *httpwire.Endpoint) { ep.Access = public }, true},
		"a Held GET":        {"events.wait", nil, false},
		"a JSON GET":        {"job.get", nil, false},
		"a Stream row":      {"live.stream", nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			ep := row(tb, tc.row)
			if tc.edit != nil {
				tc.edit(ep)
			}
			if got := slices.Contains(httpwire.Union(tb, ep, guardCodes), "sealing_key_unavailable"); got != tc.want {
				t.Errorf("the union holds sealing_key_unavailable: %v, want %v", got, tc.want)
			}
		})
	}
}

// A list is one person's or everybody's: one kind is not both, but in a table
// for one person, where the two are the same.
func TestDeriveKeepsPersonalListsApart(t *testing.T) {
	tb := fixtureTable(t)
	row(tb, "jobs.list").Personal = true
	_, err := httpwire.Derive(described(tb), guardCodes)
	want := `row "job.get": Changes names "jobs", which a Personal read names and one that is not: it is one person's list or everybody's`
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Derive = %v, want a refusal holding %q", err, want)
	}
	t.Run("OnePerson", func(t *testing.T) {
		tb.OnePerson = true
		if _, err := httpwire.Derive(described(tb), guardCodes); err != nil {
			t.Errorf("Derive in a OnePerson table = %v, want nil", err)
		}
	})
	t.Run("every read of the kind", func(t *testing.T) {
		tb := fixtureTable(t)
		row(tb, "jobs.list").Personal, row(tb, "job.get").Personal = true, true
		if _, err := httpwire.Derive(described(tb), guardCodes); err != nil {
			t.Errorf("Derive of a list that is one person's = %v, want nil", err)
		}
	})
	t.Run("a Public read", func(t *testing.T) {
		tb := fixtureTable(t)
		ep := row(tb, "events.wait")
		ep.Access, ep.Held, ep.Personal, ep.Changes = public, false, true, []string{"own"}
		want := `row "events.wait": a Public row names no list that is one person's`
		if _, err := httpwire.Derive(described(tb), guardCodes); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Derive = %v, want a refusal holding %q", err, want)
		}
	})
}

func TestDeriveListsEveryCaseInOneError(t *testing.T) {
	tb := fixtureTable(t)
	row(tb, "jobs.list").Summary = ""
	row(tb, "job.get").Description = ""
	row(tb, "events.wait").Description = ""
	_, err := httpwire.Derive(described(tb), guardCodes)
	if err == nil {
		t.Fatal("Derive accepted three broken rows")
	}
	for _, want := range []string{`row "jobs.list"`, `row "job.get"`, `row "events.wait"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %s", err, want)
		}
	}
}

// gatesRule is httpwire's text for the segments httpserver's CanonicalPaths
// refuses in front of every route.
const gatesRule = `httpserver's CanonicalPaths refuses (".", "..", either written or percent-encoded, a "\", or a percent-encoded "/" or "\")`

// gates is the reason Derive gives for a segment the gates refuse.
const gates = "is one " + gatesRule + ", so the listener refuses every request spelling it"

// canary is the text a refused route holds in TestDeriveNamesNoPathText.
const canary = "zq9canary"

// Derive refuses each fault of a Prefix or a row's Path wherever a route is
// built from text: the Prefix, an app row, a mounted adapter row and a
// /.well-known/ row. The error names the row, the field and the segment's
// number with a fixed reason, and never holds the path's text, whatever else
// the path breaks; a percent-encoded "%" before "2F" is literal text the
// gates pass.
func TestDeriveNamesNoPathText(t *testing.T) {
	wellKnown := func(method, path string, access httpwire.Access) func(*httpwire.Table) {
		return addRow(httpwire.Endpoint{Name: "meta." + strings.ToLower(method), Method: method, Path: path, Access: access})
	}
	public := httpwire.Access{Class: httpwire.Public}
	for name, tc := range map[string]struct {
		edit func(*httpwire.Table)
		want string
	}{
		"prefix, a gates segment":                   {func(tb *httpwire.Table) { tb.Prefix = "/" + canary + "/v%2F1" }, "Prefix segment 2 " + gates},
		"prefix, a trailing slash":                  {func(tb *httpwire.Table) { tb.Prefix = "/" + canary + "/" }, "Prefix segment 2 is empty"},
		"prefix, an empty segment":                  {func(tb *httpwire.Table) { tb.Prefix = "/" + canary + "//x" }, "Prefix segment 2 is empty"},
		"prefix, no leading slash":                  {func(tb *httpwire.Table) { tb.Prefix = canary }, `Prefix does not start with "/"`},
		"prefix, a wildcard":                        {func(tb *httpwire.Table) { tb.Prefix = "/" + canary + "/{id}" }, "Prefix segment 2 is not a literal"},
		"prefix, a malformed escape":                {func(tb *httpwire.Table) { tb.Prefix = "/" + canary + "/v%2F1%z" }, "Prefix segment 2 " + gates},
		"prefix, an empty segment then a gates one": {func(tb *httpwire.Table) { tb.Prefix = "/" + canary + "//x%2F" }, "Prefix segment 3 " + gates},
		"prefix under /.well-known/":                {func(tb *httpwire.Table) { tb.Prefix = "/.well-known/" + canary }, `Prefix segment 1 is ".well-known" once decoded`},
		"prefix under an encoded root":              {func(tb *httpwire.Table) { tb.Prefix = "/%2Ewell-known/" + canary }, `Prefix segment 1 is ".well-known" once decoded`},
		"row, a gates segment":                      {edit("jobs.list", func(e *httpwire.Endpoint) { e.Path = "/" + canary + "/v%2F1" }), `row "jobs.list": Path segment 2 ` + gates},
		"row, a backslash":                          {edit("jobs.list", func(e *httpwire.Endpoint) { e.Path = "/" + canary + `\x` }), `row "jobs.list": Path segment 1 ` + gates},
		"row, a malformed segment first":            {edit("jobs.list", func(e *httpwire.Endpoint) { e.Path = "/jo bs/" + canary + "/v%2F1" }), `row "jobs.list": Path segment 3 ` + gates},
		"row, no leading slash":                     {edit("jobs.list", func(e *httpwire.Endpoint) { e.Path = canary + "/v%2F1" }), `row "jobs.list": Path segment 2 ` + gates},
		"row, no leading slash only":                {edit("jobs.list", func(e *httpwire.Endpoint) { e.Path = canary + "/x" }), `row "jobs.list": Path does not start with "/"`},
		"row, an empty segment then a gates one":    {edit("jobs.list", func(e *httpwire.Endpoint) { e.Path = "/" + canary + "//x%2F" }), `row "jobs.list": Path segment 3 ` + gates},
		"row, a method":                             {edit("jobs.list", func(e *httpwire.Endpoint) { e.Method = "GET /" + canary }), `row "jobs.list": the method is not GET, POST, PUT or DELETE`},
		"row, a wildcard with no Params field":      {edit("job.get", func(e *httpwire.Endpoint) { e.Path = "/jobs/{" + canary + "}" }), `row "job.get": Path segment 2's wildcard has no Params field`},
		"row, a root wildcard under no Prefix": {func(tb *httpwire.Table) {
			tb.Prefix = ""
			row(tb, "job.get").Path = "/{" + canary + "}/info"
		}, `row "job.get": Path segment 1 is a wildcard on a table with no Prefix, so the row would serve paths under /.well-known/`},
		"row, an empty segment":      {edit("jobs.list", func(e *httpwire.Endpoint) { e.Path = "/" + canary + "//x" }), `row "jobs.list": Path segment 2 is empty`},
		"row, a trailing slash":      {edit("jobs.list", func(e *httpwire.Endpoint) { e.Path = "/" + canary + "/" }), `row "jobs.list": Path segment 2 is empty`},
		"row, a wildcard used twice": {edit("job.get", func(e *httpwire.Endpoint) { e.Path = "/jobs/{id}/" + canary + "/{id}" }), `row "job.get": Path segment 4 is not a whole {name} wildcard`},
		"row, a rest wildcard":       {edit("job.get", func(e *httpwire.Endpoint) { e.Path = "/" + canary + "/{id...}" }), `row "job.get": Path segment 2 is not a whole {name} wildcard`},
		"row, an encoded well-known": {edit("jobs.list", func(e *httpwire.Endpoint) { e.Path = "/%2Ewell-known/" + canary }), `row "jobs.list": Path segment 1 decodes to ".well-known"`},
		"adapter row, an empty segment": {func(tb *httpwire.Table) {
			a := toastAdapter()
			a.Endpoints[0].Path = "/toasts//" + canary
			mountToasts(tb, a)
		}, `row "toasts.all" (adapter "toasthttp"): Path segment 2 is empty`},
		"well-known, a gates suffix":   {wellKnown(http.MethodGet, "/.well-known/"+canary+"%2F1", public), `row "meta.get": Path segment 2 ` + gates},
		"well-known, two segments":     {wellKnown(http.MethodGet, "/.well-known/"+canary+"/x", public), `row "meta.get": Path is under /.well-known/, so it is /.well-known/ then one literal suffix segment`},
		"well-known, an empty segment": {wellKnown(http.MethodGet, "/.well-known/"+canary+"//tail", session), `row "meta.get": Path segment 3 is empty`},
		"well-known, not Public":       {wellKnown(http.MethodGet, "/.well-known/"+canary, session), `row "meta.get": Path is under /.well-known/, outside the Prefix, so the row is Public`},
		"well-known, one suffix twice": {func(tb *httpwire.Table) {
			wellKnown(http.MethodGet, "/.well-known/"+canary, public)(tb)
			wellKnown(http.MethodPost, "/.well-known/zq9canar%79", public)(tb)
		}, `row "meta.get" and row "meta.post" declare one /.well-known/ suffix`},
	} {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			tc.edit(tb)
			_, err := httpwire.Derive(described(tb), guardCodes)
			if err == nil {
				t.Fatal("Derive accepted the table")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not hold %q", err, tc.want)
			}
			if strings.Contains(err.Error(), canary) || strings.Contains(err.Error(), "zq9canar%79") {
				t.Errorf("error %q quotes the path", err)
			}
		})
	}
	tb := fixtureTable(t)
	row(tb, "jobs.list").Path = "/jobs%252Fall"
	if _, err := httpwire.Derive(described(tb), guardCodes); err != nil {
		t.Errorf("Derive refused a path whose %%25 escapes the %%: %v", err)
	}
}

// ambiguousPair is two GET rows one request (/api/x/y/c) matches, neither
// pattern more specific, each sound alone.
func ambiguousPair() []httpwire.Endpoint {
	return []httpwire.Endpoint{
		{Name: "x.get", Method: http.MethodGet, Path: "/x/{b}/c", Params: reflect.TypeFor[bParams](), Response: reflect.TypeFor[job]()},
		{Name: "y.get", Method: http.MethodGet, Path: "/{a}/y/c", Params: reflect.TypeFor[aParams](), Response: reflect.TypeFor[job]()},
	}
}

// Each row of the ambiguous pair derives alone, so the pair's refusal is
// their overlap and no fault of either row.
func TestTheAmbiguousPairDerivesAlone(t *testing.T) {
	for _, ep := range ambiguousPair() {
		tb := fixtureTable(t)
		addRow(ep)(tb)
		if _, err := httpwire.Derive(described(tb), guardCodes); err != nil {
			t.Errorf("Derive with row %q alone = %v, want the table", ep.Name, err)
		}
	}
}

// A custom method's path off its verb is refused by the segment's number
// and the segment it wants, never the path's text, and a path the route
// scan refuses carries that refusal alone.
func TestDeriveNamesNoPathTextOfACustomMethod(t *testing.T) {
	for name, tc := range map[string]struct {
		path, want string
		suffix     bool
	}{
		"a path off its verb": {"/" + canary + "/archive", `row "archive.export": Path segment 2 is not "export"`, true},
		"a malformed path":    {"/" + canary + "//x", `row "archive.export": Path segment 2 is empty`, false},
	} {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			row(tb, "archive.export").Path = tc.path
			_, err := httpwire.Derive(described(tb), guardCodes)
			switch {
			case err == nil:
				t.Fatal("Derive accepted the table")
			case !strings.Contains(err.Error(), tc.want):
				t.Errorf("error %q does not hold %q", err, tc.want)
			case strings.Contains(err.Error(), canary):
				t.Errorf("error %q quotes the path", err)
			case strings.Contains(err.Error(), "a custom method's path ends in its verb") != tc.suffix:
				t.Errorf("error %q: the suffix refusal there is %v, want %v", err, !tc.suffix, tc.suffix)
			}
		})
	}
}

func TestDeriveRefusesNilTable(t *testing.T) {
	if _, err := httpwire.Derive(nil, guardCodes); err == nil {
		t.Error("Derive(nil) = nil error")
	}
}

type refusal struct {
	mutate func(*httpwire.Table)
	want   []string // fragments the error must hold
}

func edit(name string, f func(*httpwire.Endpoint)) func(*httpwire.Table) {
	return func(tb *httpwire.Table) { f(row(tb, name)) }
}

func addRow(ep httpwire.Endpoint) func(*httpwire.Table) {
	return func(tb *httpwire.Table) {
		if ep.Summary == "" {
			ep.Summary, ep.Description = "Extra", "An extra row."
		}
		if ep.Access.Class == 0 {
			ep.Access = session
		}
		tb.Endpoints = append(tb.Endpoints, ep)
	}
}

func runRefusals(t *testing.T, cases map[string]refusal) {
	t.Helper()
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			c.mutate(tb)
			_, err := httpwire.Derive(described(tb), guardCodes)
			if err == nil {
				t.Fatal("Derive accepted the table")
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q does not hold %q", err, w)
				}
			}
		})
	}
}

func TestDeriveRefusesTableShape(t *testing.T) {
	runRefusals(t, map[string]refusal{
		"no catalog":            {func(tb *httpwire.Table) { tb.Catalog = nil }, []string{"Catalog"}},
		"relative prefix":       {func(tb *httpwire.Table) { tb.Prefix = "api" }, []string{"Prefix"}},
		"prefix trailing slash": {func(tb *httpwire.Table) { tb.Prefix = "/api/" }, []string{"Prefix"}},
		"prefix wildcard":       {func(tb *httpwire.Table) { tb.Prefix = "/{v}" }, []string{"Prefix"}},
		// httpserver's CanonicalPaths refuses these segments in front of
		// every route, so it refuses every request under such a Prefix.
		"prefix encoded slash":       {func(tb *httpwire.Table) { tb.Prefix = "/a%2Fb" }, []string{"Prefix segment 1 " + gates}},
		"prefix encoded backslash":   {func(tb *httpwire.Table) { tb.Prefix = "/a%5cb" }, []string{"Prefix segment 1 " + gates}},
		"prefix dot segment":         {func(tb *httpwire.Table) { tb.Prefix = "/api/." }, []string{"Prefix segment 2 " + gates}},
		"prefix encoded dot segment": {func(tb *httpwire.Table) { tb.Prefix = "/%2E%2e" }, []string{"Prefix segment 1 " + gates}},
		"negative MaxBody":           {func(tb *httpwire.Table) { tb.MaxBody = -1 }, []string{"MaxBody"}},
		"window under minute":        {func(tb *httpwire.Table) { tb.Window = 59 * time.Second }, []string{"the table's Window"}},
		"window over 7 days":         {func(tb *httpwire.Table) { tb.Window = 7*24*time.Hour + time.Second }, []string{"the table's Window"}},
		"Lists with no read that names one": {func(tb *httpwire.Table) {
			for i := range tb.Endpoints {
				tb.Endpoints[i].Changes = nil
			}
		}, []string{"the table's Lists is set, and no read names Changes"}},
		"a list and no Lists": {func(tb *httpwire.Table) { tb.Lists = httpwire.Access{} }, []string{
			"a read names Changes, and the table's Lists does not say who may be told of them",
		}},
		"Lists of no class": {func(tb *httpwire.Table) { tb.Lists.Class = 0 }, []string{`row "lists.live"`, "Class"}},
	})
}

// A header scheme's field is the credential's alone: no row's Headers
// field or header the binder reads may share its name.
func TestDeriveRefusesASchemeHeaderSharedWithAnotherUse(t *testing.T) {
	scheme := func(param string) func(*httpwire.Table) {
		return func(tb *httpwire.Table) {
			tb.Schemes = append(tb.Schemes, httpwire.Scheme{Name: "agent", Kind: httpwire.SchemeAPIKeyHeader, Param: param})
			row(tb, "job.get").Access.Schemes = append(row(tb, "job.get").Access.Schemes, "agent")
		}
	}
	runRefusals(t, map[string]refusal{
		"a row's Headers field": {func(tb *httpwire.Table) {
			scheme("x-env")(tb)
			row(tb, "jobs.list").Headers = reflect.TypeFor[agentHeaders]()
		}, []string{`row "jobs.list"`, `"X-Env"`, `scheme "agent"`}},
		"Client-Version": {scheme("client-version"), []string{`scheme "agent"`, `Param "Client-Version" is a header httpwire or the platform owns`}},
		"Client-Version on a table with no floor": {func(tb *httpwire.Table) {
			tb.ClientVersion = false
			scheme("client-version")(tb)
		}, []string{`scheme "agent"`, `Param "Client-Version" is a header httpwire or the platform owns`}},
		"X-Request-Id":    {scheme("X-Request-Id"), []string{`scheme "agent"`, "X-Request-Id"}},
		"Account-Expect":  {scheme("account-expect"), []string{`scheme "agent"`, "Account-Expect"}},
		"Idempotency-Key": {scheme("Idempotency-Key"), []string{`scheme "agent"`, "Idempotency-Key"}},
		"Cookie":          {scheme("Cookie"), []string{`scheme "agent"`, "Cookie"}},
	})
}

func TestDeriveRefusesNamesMethodsAndPaths(t *testing.T) {
	runRefusals(t, map[string]refusal{
		"name with no area":    {edit("jobs.list", func(e *httpwire.Endpoint) { e.Name = "list" }), []string{`row "list"`, "name"}},
		"name uppercase start": {edit("jobs.list", func(e *httpwire.Endpoint) { e.Name = "Jobs.list" }), []string{`row "Jobs.list"`, "name"}},
		"name empty segment":   {edit("jobs.list", func(e *httpwire.Endpoint) { e.Name = "jobs..list" }), []string{`row "jobs..list"`, "name"}},
		"name punctuation":     {edit("jobs.list", func(e *httpwire.Endpoint) { e.Name = "jobs.get-all" }), []string{`row "jobs.get-all"`, "name"}},
		"name twice":           {edit("job.get", func(e *httpwire.Endpoint) { e.Name = "jobs.list" }), []string{`row "jobs.list"`, "twice"}},
		"method HEAD":          {edit("jobs.list", func(e *httpwire.Endpoint) { e.Method = http.MethodHead }), []string{`row "jobs.list"`, "method"}},
		"method PATCH":         {edit("settings.save", func(e *httpwire.Endpoint) { e.Method = http.MethodPatch }), []string{`row "settings.save"`, "the method is not GET, POST, PUT or DELETE"}},
		"path with no slash":   {edit("jobs.list", func(e *httpwire.Endpoint) { e.Path = "jobs" }), []string{`row "jobs.list"`, "Path"}},
		"empty segment":        {edit("jobs.list", func(e *httpwire.Endpoint) { e.Path = "//jobs" }), []string{`row "jobs.list"`, "Path"}},
		"partial wildcard":     {edit("job.get", func(e *httpwire.Endpoint) { e.Path = "/jobs/x{id}" }), []string{`row "job.get"`, "Path"}},
		"end anchor":           {edit("jobs.list", func(e *httpwire.Endpoint) { e.Path = "/jobs/{$}" }), []string{`row "jobs.list"`, "Path"}},
		"rest wildcard":        {edit("job.get", func(e *httpwire.Endpoint) { e.Path = "/jobs/{id...}" }), []string{`row "job.get"`, "Path"}},
		"wildcard twice":       {edit("job.get", func(e *httpwire.Endpoint) { e.Path = "/{id}/jobs/{id}" }), []string{`row "job.get"`, "Path"}},
		"bad escape":           {edit("jobs.list", func(e *httpwire.Endpoint) { e.Path = "/jobs%2" }), []string{`row "jobs.list"`, "Path"}},
		// httpserver's CanonicalPaths refuses these segments in front of
		// every route, so it refuses every request to the row as declared.
		"encoded slash":       {edit("jobs.list", func(e *httpwire.Endpoint) { e.Path = "/jobs/a%2Fb" }), []string{`row "jobs.list": Path segment 2 ` + gates}},
		"encoded backslash":   {edit("jobs.list", func(e *httpwire.Endpoint) { e.Path = "/jobs/a%5Cb" }), []string{`row "jobs.list": Path segment 2 ` + gates}},
		"backslash":           {edit("jobs.list", func(e *httpwire.Endpoint) { e.Path = `/jobs/a\b` }), []string{`row "jobs.list": Path segment 2 ` + gates}},
		"dot segment":         {edit("jobs.list", func(e *httpwire.Endpoint) { e.Path = "/jobs/../all" }), []string{`row "jobs.list": Path segment 2 ` + gates}},
		"single dot segment":  {edit("jobs.list", func(e *httpwire.Endpoint) { e.Path = "/jobs/." }), []string{`row "jobs.list": Path segment 2 ` + gates}},
		"encoded dot segment": {edit("jobs.list", func(e *httpwire.Endpoint) { e.Path = "/jobs/.%2e" }), []string{`row "jobs.list": Path segment 2 ` + gates}},
		"one method and pattern": {
			edit("job.get", func(e *httpwire.Endpoint) { e.Path, e.Params = "/jobs", nil }), []string{`"job.get"`, `"jobs.list"`},
		},
		"ambiguous patterns": {
			func(tb *httpwire.Table) {
				for _, ep := range ambiguousPair() {
					addRow(ep)(tb)
				}
			},
			[]string{`row "x.get" and row "y.get": their GET patterns overlap`},
		},
		"params with no wildcard": {edit("jobs.list", func(e *httpwire.Endpoint) { e.Params = reflect.TypeFor[jobParams]() }), []string{`row "jobs.list"`, "Params"}},
		"wildcard with no params": {edit("job.get", func(e *httpwire.Endpoint) { e.Params = nil }), []string{`row "job.get"`, "Params"}},
		"request on a GET":        {edit("jobs.list", func(e *httpwire.Endpoint) { e.Request = reflect.TypeFor[startRequest]() }), []string{`row "jobs.list"`, "Request"}},
		"empty summary":           {edit("jobs.list", func(e *httpwire.Endpoint) { e.Summary = "" }), []string{`row "jobs.list"`, "Summary"}},
		"empty description":       {edit("jobs.list", func(e *httpwire.Endpoint) { e.Description = " " }), []string{`row "jobs.list"`, "Description"}},
		"negative row MaxBody":    {edit("jobs.start", func(e *httpwire.Endpoint) { e.MaxBody = -1 }), []string{`row "jobs.start"`, "MaxBody"}},
	})
}

// TestRowNameGrammar holds Derive to the row-name grammar:
// two or more dot-separated segments of lowercase snake case, each a letter,
// then letters, digits and single underscores, not ending in one. An
// accepted name's row ends its path in its verb, as a custom method's must.
func TestRowNameGrammar(t *testing.T) {
	cases := []struct {
		name string
		ok   bool
	}{
		{"a.b", true},
		{"a.b_c", true},
		{"a.b2_c3", true},
		{"toasts.mark_seen", true},
		{"a.b.c_d", true},
		{"a.b__c", false},
		{"a.b_", false},
		{"a._b", false},
		{"a.B", false},
		{"a.bC", false},
		{"a.1b", false},
		{"a", false},
		{"a.", false},
		{".a", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			path := "/x"
			if c.ok {
				path += "/" + strings.ReplaceAll(c.name[strings.LastIndexByte(c.name, '.')+1:], "_", "-")
			}
			tb := &httpwire.Table{Catalog: fixtureCatalog(t), Endpoints: []httpwire.Endpoint{{
				Name: c.name, Method: http.MethodGet, Path: path, Summary: "Go", Description: "Redirects.",
				Kind: httpwire.Redirect, Access: public,
			}}}
			_, err := httpwire.Derive(described(tb), guardCodes)
			switch {
			case c.ok && err != nil:
				t.Fatalf("Derive refused %q: %v", c.name, err)
			case !c.ok && err == nil:
				t.Fatalf("Derive accepted %q", c.name)
			case !c.ok:
				want := fmt.Sprintf(`row %q: the name is not "<area>.<verb>", two or more dot-separated segments of lowercase snake case`, c.name)
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not hold %q", err, want)
				}
			}
		})
	}
}

func TestDeriveRefusesKindsAndStatuses(t *testing.T) {
	runRefusals(t, map[string]refusal{
		"unknown kind":           {edit("jobs.list", func(e *httpwire.Endpoint) { e.Kind = 9 }), []string{`row "jobs.list"`, "Kind"}},
		"content type on JSON":   {edit("jobs.list", func(e *httpwire.Endpoint) { e.ContentTypes = []string{"text/csv"} }), []string{`row "jobs.list"`, "ContentTypes"}},
		"raw with no type":       {edit("archive.export", func(e *httpwire.Endpoint) { e.ContentTypes = nil }), []string{`row "archive.export"`, "ContentTypes"}},
		"response on raw":        {edit("archive.export", func(e *httpwire.Endpoint) { e.Response = reflect.TypeFor[job]() }), []string{`row "archive.export"`, "Response"}},
		"stream on a POST":       {edit("live.stream", func(e *httpwire.Endpoint) { e.Method = http.MethodPost }), []string{`row "live.stream"`, "GET"}},
		"IfMatch on raw":         {edit("archive.export", func(e *httpwire.Endpoint) { e.IfMatch = true }), []string{`row "archive.export"`, "IfMatch"}},
		"JSON 205":               {edit("jobs.start", func(e *httpwire.Endpoint) { e.Status = http.StatusResetContent }), []string{`row "jobs.start"`, "205"}},
		"JSON 300":               {edit("jobs.start", func(e *httpwire.Endpoint) { e.Status = http.StatusMultipleChoices }), []string{`row "jobs.start"`, "300"}},
		"JSON 204 with a body":   {edit("jobs.start", func(e *httpwire.Endpoint) { e.Status = http.StatusNoContent }), []string{`row "jobs.start"`, "204"}},
		"JSON 200 with no body":  {edit("settings.save", func(e *httpwire.Endpoint) { e.Status = http.StatusOK }), []string{`row "settings.save"`, "200"}},
		"redirect 200":           {edit("auth.sso", func(e *httpwire.Endpoint) { e.Status = http.StatusOK }), []string{`row "auth.sso"`, "200"}},
		"raw 204":                {edit("archive.export", func(e *httpwire.Endpoint) { e.Status = http.StatusNoContent }), []string{`row "archive.export"`, "204"}},
		"stream not 200":         {edit("live.stream", func(e *httpwire.Endpoint) { e.Status = 299 }), []string{`row "live.stream"`, "200"}},
		"extra 204 with a body":  {edit("events.wait", func(e *httpwire.Endpoint) { e.Successes[0].Response = reflect.TypeFor[nudge]() }), []string{`row "events.wait"`, "204"}},
		"extra 201 with no body": {edit("events.wait", func(e *httpwire.Endpoint) { e.Successes[0].Status = http.StatusCreated }), []string{`row "events.wait"`, "201"}},
		"extra 205":              {edit("events.wait", func(e *httpwire.Endpoint) { e.Successes[0].Status = http.StatusResetContent }), []string{`row "events.wait"`, "205"}},
		"extra error status":     {edit("events.wait", func(e *httpwire.Endpoint) { e.Successes[0].Status = http.StatusNotFound }), []string{`row "events.wait"`, "404"}},
		"extra is the primary": {edit("events.wait", func(e *httpwire.Endpoint) {
			e.Successes[0] = httpwire.Success{Status: 200, Response: reflect.TypeFor[nudge]()}
		}), []string{`row "events.wait"`, "200"}},
		"extra twice":   {edit("job.get", func(e *httpwire.Endpoint) { e.Successes = []httpwire.Success{{Status: 204}, {Status: 204}} }), []string{`row "job.get"`, "twice"}},
		"raw extra 200": {edit("archive.export", func(e *httpwire.Endpoint) { e.Successes = []httpwire.Success{{Status: 201}} }), []string{`row "archive.export"`, "201"}},
		"stream extra with body": {edit("live.stream", func(e *httpwire.Endpoint) {
			e.Successes = []httpwire.Success{{Status: 204, Response: reflect.TypeFor[job]()}}
		}), []string{`row "live.stream"`, "Response"}},
		"redirect extra 200": {edit("auth.sso", func(e *httpwire.Endpoint) { e.Successes = []httpwire.Success{{Status: 200}} }), []string{`row "auth.sso"`, "200"}},
		"two body types": {
			edit("job.get", func(e *httpwire.Endpoint) {
				e.Successes = []httpwire.Success{{Status: http.StatusCreated, Response: reflect.TypeFor[otherBody]()}}
			}),
			[]string{`row "job.get"`, "httpwire_test.job", "httpwire_test.otherBody"},
		},
	})
}

func TestDeriveAcceptsSuccessesUnderEachKind(t *testing.T) {
	tb := fixtureTable(t)
	row(tb, "job.get").Successes = []httpwire.Success{{Status: http.StatusCreated, Response: reflect.TypeFor[job]()}, {Status: http.StatusNoContent}}
	row(tb, "archive.export").Successes = []httpwire.Success{{Status: http.StatusNoContent}}
	row(tb, "live.stream").Successes = []httpwire.Success{{Status: http.StatusNoContent}}
	row(tb, "auth.sso").Successes = []httpwire.Success{{Status: http.StatusSeeOther}, {Status: http.StatusTemporaryRedirect}}
	row(tb, "settings.save").Successes = []httpwire.Success{{Status: http.StatusOK, Response: reflect.TypeFor[otherBody]()}}
	if _, err := httpwire.Derive(described(tb), guardCodes); err != nil {
		t.Errorf("Derive = %v, want nil", err)
	}
}

func TestDeriveRefusesAccess(t *testing.T) {
	with := func(name string, a httpwire.Access) func(*httpwire.Table) {
		return edit(name, func(e *httpwire.Endpoint) { e.Access = a })
	}
	runRefusals(t, map[string]refusal{
		"zero class":               {with("jobs.list", httpwire.Access{}), []string{`row "jobs.list"`, "Class"}},
		"scope on public":          {with("auth.sso", httpwire.Access{Class: httpwire.Public, Scope: "read"}), []string{`row "auth.sso"`, "Scope"}},
		"the class after Scoped":   {with("jobs.list", httpwire.Access{Class: httpwire.Scoped + 1}), []string{`row "jobs.list"`, "not Public, Session, Key or Scoped"}},
		"scoped with no scope":     {with("jobs.start", httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session", "key"}}), []string{`row "jobs.start"`, "Scope"}},
		"scope outside grammar":    {with("jobs.start", httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session", "key"}, Scope: "Read All"}), []string{`row "jobs.start"`, "Scope"}},
		"passive on public":        {with("auth.sso", httpwire.Access{Class: httpwire.Public, Passive: true}), []string{`row "auth.sso"`, "Passive"}},
		"recent auth on public":    {with("auth.sso", httpwire.Access{Class: httpwire.Public, RecentAuth: httpwire.RecentStepUp}), []string{`row "auth.sso"`, "RecentAuth"}},
		"full sign-in on public":   {with("auth.sso", httpwire.Access{Class: httpwire.Public, RecentAuth: httpwire.RecentFullSignIn}), []string{`row "auth.sso"`, "RecentAuth"}},
		"recent auth past full":    {with("jobs.list", httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}, RecentAuth: httpwire.RecentFullSignIn + 1}), []string{`row "jobs.list"`, "RecentAuth 3"}},
		"person only on key":       {with("jobs.start", httpwire.Access{Class: httpwire.Key, Schemes: []string{"key"}, PersonOnly: true}), []string{`row "jobs.start"`, "PersonOnly"}},
		"person only on public":    {with("auth.sso", httpwire.Access{Class: httpwire.Public, PersonOnly: true}), []string{`row "auth.sso"`, "PersonOnly"}},
		"another scope on a write": {with("jobs.start", httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session", "key"}, Scope: "read", Or: []string{"operate"}}), []string{`row "jobs.start"`, "Access.Or is set only on a read"}},
		"another scope alone":      {with("jobs.list", httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}, Or: []string{"read"}}), []string{`row "jobs.list"`, "Or is set only beside a Scope"}},
		"another scope malformed":  {with("jobs.list", httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}, Scope: "read", Or: []string{"Read All"}}), []string{`row "jobs.list"`, `Or's "Read All" is not in the code grammar`}},
		"the scope itself again":   {with("jobs.list", httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}, Scope: "read", Or: []string{"read"}}), []string{`row "jobs.list"`, `Or names "read"`}},
		"another scope twice":      {with("jobs.list", httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}, Scope: "read", Or: []string{"edit", "edit"}}), []string{`row "jobs.list"`, `Or names "edit"`}},
		"event readers malformed":  {edit("live.stream", func(e *httpwire.Endpoint) { e.Events[0].Readers = httpwire.Access{Class: httpwire.Public, Scope: "x"} }), []string{`row "live.stream"`, `event "changed"`, "Scope"}},
		"event readers class zero": {edit("live.stream", func(e *httpwire.Endpoint) { e.Events[0].Readers = httpwire.Access{Passive: true} }), []string{`row "live.stream"`, `event "changed"`}},
	})
}

func TestDeriveAcceptsAccessForms(t *testing.T) {
	tb := fixtureTable(t)
	tb.Schemes = append(tb.Schemes, keyScheme)
	addRow(httpwire.Endpoint{Name: "key.any", Method: http.MethodGet, Path: "/k1/any", Access: httpwire.Access{Class: httpwire.Key, Schemes: []string{"key"}}})(tb)
	addRow(httpwire.Endpoint{Name: "key.scope", Method: http.MethodGet, Path: "/k2/scope", Access: httpwire.Access{Class: httpwire.Key, Schemes: []string{"key"}, Scope: "read"}})(tb)
	addRow(httpwire.Endpoint{Name: "key.scopes", Method: http.MethodGet, Path: "/k3/scopes", Access: httpwire.Access{Class: httpwire.Key, Schemes: []string{"key"}, Scope: "read", Or: []string{"edit", "admin"}}})(tb)
	addRow(httpwire.Endpoint{Name: "session.scope", Method: http.MethodGet, Path: "/s/scope", Access: httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}, Scope: "read"}})(tb)
	addRow(httpwire.Endpoint{Name: "person.scope", Method: http.MethodGet, Path: "/p/scope", Access: httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}, PersonOnly: true, Scope: "admin"}})(tb)
	addRow(httpwire.Endpoint{Name: "scoped.step", Method: http.MethodPost, Path: "/s/step", Access: httpwire.Access{Class: httpwire.Scoped, Schemes: []string{"session", "key"}, Scope: "admin", RecentAuth: httpwire.RecentStepUp}})(tb)
	addRow(httpwire.Endpoint{Name: "keys.rotate", Method: http.MethodPost, Path: "/kr/rotate", Access: httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}, PersonOnly: true, RecentAuth: httpwire.RecentFullSignIn}})(tb)
	addRow(httpwire.Endpoint{Name: "session.passive", Method: http.MethodGet, Path: "/r/passive", Access: httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}, Passive: true}})(tb)
	row(tb, "live.stream").Events[0].Readers = httpwire.Access{Class: httpwire.Scoped, Scope: "read", Or: []string{"edit"}}
	if _, err := httpwire.Derive(described(tb), guardCodes); err != nil {
		t.Errorf("Derive = %v, want nil", err)
	}
}

func TestAccessScopes(t *testing.T) {
	or := make([]string, 1, 4)
	or[0] = "edit"
	a := httpwire.Access{Scope: "read", Or: or}
	if got, want := a.Scopes(), []string{"read", "edit"}; !slices.Equal(got, want) {
		t.Errorf("Scopes = %q, want %q", got, want)
	}
	a.Scopes()[1] = "changed"
	if a.Or[0] != "edit" {
		t.Error("an edit of Scopes reached Or")
	}
	if got := (httpwire.Access{}).Scopes(); len(got) != 0 {
		t.Errorf("Scopes of a row that asks for none = %q", got)
	}
}

// A guard that stops at a scope it does not know stops at an event's too.
func TestDeriveAsksTheGuardForReaders(t *testing.T) {
	tb := fixtureTable(t)
	readers := httpwire.Access{Class: httpwire.Scoped, Scope: "raed"}
	row(tb, "live.stream").Events[0].Readers = readers
	asked := 0
	_, err := httpwire.Derive(described(tb), func(a httpwire.Access) []errcode.Code {
		if reflect.DeepEqual(a, readers) {
			asked++
		}
		return guardCodes(a)
	})
	if err != nil || asked != 1 {
		t.Errorf("the guard was asked %d times for the readers of an event, and Derive = %v; want once, and nil", asked, err)
	}
}

func TestDeriveRefusesKeyedAndHeldRows(t *testing.T) {
	runRefusals(t, map[string]refusal{
		"keyed public":        {edit("auth.sso", func(e *httpwire.Endpoint) { e.Keyed = true }), []string{`row "auth.sso"`, "Keyed", "Public"}},
		"keyed stream":        {edit("live.stream", func(e *httpwire.Endpoint) { e.Keyed = true }), []string{`row "live.stream"`, "Keyed", "Stream"}},
		"keyed shown once":    {edit("jobs.start", func(e *httpwire.Endpoint) { e.ShownOnce = true }), []string{`row "jobs.start"`, "ShownOnce"}},
		"window not keyed":    {edit("settings.save", func(e *httpwire.Endpoint) { e.Window = time.Hour }), []string{`row "settings.save"`, "Window"}},
		"window under minute": {edit("jobs.start", func(e *httpwire.Endpoint) { e.Window = 59 * time.Second }), []string{`row "jobs.start"`, "Window"}},
		"window over 7 days":  {edit("jobs.start", func(e *httpwire.Endpoint) { e.Window = 7*24*time.Hour + time.Second }), []string{`row "jobs.start"`, "Window"}},
		"keyed read":          {edit("job.get", func(e *httpwire.Endpoint) { e.Keyed = true }), []string{`row "job.get"`, "Keyed", "read"}},
		"keyed raw": {addRow(httpwire.Endpoint{
			Name: "files.put", Method: http.MethodPost, Path: "/files/put", Kind: httpwire.Raw, ContentTypes: []string{"text/plain"}, Keyed: true,
		}), []string{`row "files.put"`, "Keyed", "Raw"}},
		"keyed bytes request": {addRow(httpwire.Endpoint{
			Name: "files.import", Method: http.MethodPost, Path: "/files/import", RequestTypes: []string{"application/octet-stream"},
			Response: reflect.TypeFor[job](), Keyed: true,
		}), []string{`row "files.import"`, "Keyed", "RequestTypes"}},
		"keyed client certificate": {keyedOn(httpwire.Scheme{Name: "cert", Kind: httpwire.SchemeMutualTLS}), []string{`row "jobs.start"`, "Keyed", "cookie or header"}},
		"keyed ambient alone":      {keyedOn(bypassScheme), []string{`row "jobs.start"`, "Keyed", keyedSchemes}},
		"keyed two ambient": {func(tb *httpwire.Table) {
			tb.Schemes = append(tb.Schemes, bypassScheme, httpwire.Scheme{Name: "bypass2", Kind: httpwire.SchemeAmbient})
			row(tb, "jobs.start").Access.Schemes = []string{"session", "bypass", "bypass2"}
		}, []string{`row "jobs.start"`, "Keyed", keyedSchemes}},
		"held raw": {edit("archive.export", func(e *httpwire.Endpoint) { e.Held = true }), []string{`row "archive.export"`, "Held"}},
	})
}

// keyedSchemes is the part of Derive's refusal of a Keyed row's scheme
// count that names the rule.
const keyedSchemes = "names a cookie, header or bearer scheme in Access.Schemes, and at most one SchemeAmbient scheme beside it"

// bypassScheme is an ambient admission, a development bypass's.
var bypassScheme = httpwire.Scheme{Name: "bypass", Kind: httpwire.SchemeAmbient}

// keyedOn offers s on the fixture table and makes it jobs.start's only
// scheme.
func keyedOn(s httpwire.Scheme) func(*httpwire.Table) {
	return func(tb *httpwire.Table) {
		tb.Schemes = append(tb.Schemes, s)
		row(tb, "jobs.start").Access.Schemes = []string{s.Name}
	}
}

func TestDeriveAcceptsAKeyedRowOnOneCookieOrHeaderScheme(t *testing.T) {
	for name, s := range map[string]httpwire.Scheme{
		"a session cookie": {Name: "sid", Kind: httpwire.SchemeAPIKeyCookie, Param: "sid2"},
		"a key header":     {Name: "apikey", Kind: httpwire.SchemeAPIKeyHeader, Param: "X-Api-Key"},
		"a bearer token":   {Name: "token", Kind: httpwire.SchemeBearer},
	} {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			keyedOn(s)(tb)
			if _, err := httpwire.Derive(described(tb), guardCodes); err != nil {
				t.Errorf("Derive = %v, want nil", err)
			}
		})
	}
}

// A Keyed row may name one SchemeAmbient scheme beside its cookie, header
// or bearer one, in either order.
func TestDeriveAcceptsAKeyedRowBesideAnAmbientScheme(t *testing.T) {
	for name, schemes := range map[string][]string{
		"after the cookie":  {"session", "bypass"},
		"before the cookie": {"bypass", "session"},
	} {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			tb.Schemes = append(tb.Schemes, bypassScheme)
			row(tb, "jobs.start").Access.Schemes = schemes
			if _, err := httpwire.Derive(described(tb), guardCodes); err != nil {
				t.Errorf("Derive = %v, want nil", err)
			}
		})
	}
}

// A Keyed row's fingerprint takes its query and body as sent, so a type
// that decodes itself needs no marshaler.
func TestDeriveAcceptsAKeyedRowWhoseTypesDecodeThemselves(t *testing.T) {
	for name, edit := range map[string]func(*httpwire.Endpoint){
		"a query":     func(e *httpwire.Endpoint) { e.Query = reflect.TypeFor[oneWayQuery]() },
		"a text body": func(e *httpwire.Endpoint) { e.Request = reflect.TypeFor[oneWayBody]() },
		"a JSON body": func(e *httpwire.Endpoint) { e.Request = reflect.TypeFor[[]map[string]*oneWayJSON]() },
	} {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			edit(row(tb, "jobs.start"))
			if _, err := httpwire.Derive(described(tb), guardCodes); err != nil {
				t.Errorf("Derive = %v, want nil", err)
			}
		})
	}
}

// oneWayText and oneWayJSON decode into a field json.Marshal cannot see.
type (
	oneWayText struct{ v string }
	oneWayJSON struct{ v string }
	oneWayBody struct {
		V oneWayText `json:"v"`
	}
	oneWayQuery struct {
		V oneWayText `json:"v"`
	}
)

func (o *oneWayText) UnmarshalText(b []byte) error { o.v = string(b); return nil }
func (o *oneWayJSON) UnmarshalJSON(b []byte) error { o.v = string(b); return nil }

// The window a client may resend within is the table's, so the client
// generator, which reads only the table, publishes each Keyed row's.
func TestDeriveFillsEachKeyedRowsWindow(t *testing.T) {
	for name, tc := range map[string]struct {
		table, own, want time.Duration
	}{
		"the default":    {0, 0, 10 * time.Minute},
		"the table's":    {time.Hour, 0, time.Hour},
		"the row's own":  {time.Hour, 24 * time.Hour, 24 * time.Hour},
		"the low bound":  {time.Minute, 0, time.Minute},
		"the high bound": {7 * 24 * time.Hour, 0, 7 * 24 * time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			tb.Window = tc.table
			row(tb, "jobs.start").Window = tc.own
			d, err := httpwire.Derive(described(tb), guardCodes)
			if err != nil {
				t.Fatalf("Derive: %v", err)
			}
			if got := row(d, "jobs.start").Window; got != tc.want {
				t.Errorf("the Keyed row's Window = %v, want %v", got, tc.want)
			}
			if got := row(d, "settings.save").Window; got != 0 {
				t.Errorf("a row that is not Keyed has Window %v, want none", got)
			}
		})
	}
}

func TestDeriveAcceptsKeyedBounds(t *testing.T) {
	for name, w := range map[string]time.Duration{"one minute": time.Minute, "seven days": 7 * 24 * time.Hour} {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			row(tb, "jobs.start").Window = w
			if _, err := httpwire.Derive(described(tb), guardCodes); err != nil {
				t.Errorf("Derive = %v, want nil", err)
			}
		})
	}
}

func TestDeriveRefusesChangesAndEvents(t *testing.T) {
	runRefusals(t, map[string]refusal{
		"changes on a write":  {edit("jobs.start", func(e *httpwire.Endpoint) { e.Changes = []string{"jobs"} }), []string{`row "jobs.start"`, "write"}},
		"changes no code":     {edit("jobs.list", func(e *httpwire.Endpoint) { e.Changes = []string{"Runs"} }), []string{`row "jobs.list"`, `"Runs"`, "code grammar"}},
		"changes too long":    {edit("jobs.list", func(e *httpwire.Endpoint) { e.Changes = []string{strings.Repeat("k", 33)} }), []string{`row "jobs.list"`, "at most 32 bytes"}},
		"changes twice":       {edit("jobs.list", func(e *httpwire.Endpoint) { e.Changes = []string{"jobs", "jobs"} }), []string{`row "jobs.list"`, `"jobs"`, "twice"}},
		"events off a stream": {edit("jobs.list", func(e *httpwire.Endpoint) { e.Events = []httpwire.Event{{Name: "x", Data: reflect.TypeFor[job]()}} }), []string{`row "jobs.list"`, "Events"}},
		"event name grammar":  {edit("live.stream", func(e *httpwire.Endpoint) { e.Events[0].Name = "Changed" }), []string{`row "live.stream"`, `event "Changed"`}},
		"event with no data":  {edit("live.stream", func(e *httpwire.Endpoint) { e.Events[0].Data = nil }), []string{`row "live.stream"`, `event "changed"`, "Data"}},
		"event twice": {
			edit("live.stream", func(e *httpwire.Endpoint) { e.Events = append(e.Events, e.Events[0]) }), []string{`row "live.stream"`, `event "changed"`, "twice"},
		},
	})
}

// TestPersonActionNames pins Derive's rules for a row's PersonActions: a
// name is the row's own, held to the code grammar and the 64-byte bound of
// the envelope's reason, which carries it.
func TestPersonActionNames(t *testing.T) {
	name64 := strings.Repeat("a", 64)
	recentAuth := errcode.Code("auth_recent_auth_required")
	personOnlyWrite := httpwire.Endpoint{
		Name: "person.edit", Method: http.MethodPost, Path: "/person/edit", Request: reflect.TypeFor[otherBody](),
		Access: httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}, PersonOnly: true},
	}
	for name, tc := range map[string]struct {
		row     string
		mutate  func(*httpwire.Table)
		refused []string
		has     []errcode.Code
		lacks   []errcode.Code
	}{
		"a row's own name decided inside": {
			row: "archive.export", mutate: edit("archive.export", func(e *httpwire.Endpoint) { e.PersonActions = []string{"person_setting"} }),
			has: []errcode.Code{"person_required", recentAuth},
		},
		"a PersonOnly row's name": {
			row: "person.edit", mutate: func(tb *httpwire.Table) {
				ep := personOnlyWrite
				ep.PersonActions = []string{"person_setting"}
				addRow(ep)(tb)
			},
			// The binder asks PersonGuard.Person for it, whose step-up refusal
			// is a recent-auth code.
			has: []errcode.Code{"person_required", recentAuth},
		},
		"a 64-byte name": {
			row: "archive.export", mutate: edit("archive.export", func(e *httpwire.Endpoint) { e.PersonActions = []string{name64} }),
			has: []errcode.Code{"person_required"},
		},
		"a 65-byte name": {
			mutate:  edit("archive.export", func(e *httpwire.Endpoint) { e.PersonActions = []string{name64 + "a"} }),
			refused: []string{`row "archive.export"`, "grammar", "64 bytes"},
		},
		"an upper-case name": {
			mutate:  edit("archive.export", func(e *httpwire.Endpoint) { e.PersonActions = []string{"Person_Setting"} }),
			refused: []string{`row "archive.export"`, `"Person_Setting"`, "grammar"},
		},
		"a name twice": {
			mutate:  edit("archive.export", func(e *httpwire.Endpoint) { e.PersonActions = []string{"person_setting", "person_setting"} }),
			refused: []string{`row "archive.export"`, `"person_setting"`, "twice"},
		},
		"a Public row": {
			mutate:  edit("auth.sso", func(e *httpwire.Endpoint) { e.PersonActions = []string{"person_setting"} }),
			refused: []string{`row "auth.sso"`, "Public"},
		},
		"a GET row": {
			mutate:  edit("jobs.list", func(e *httpwire.Endpoint) { e.PersonActions = []string{"person_setting"} }),
			refused: []string{`row "jobs.list"`, "GET"},
		},
		// A kept answer must not depend on a decision taken inside the run
		// (replay-record "No effect").
		"an in-row action on a Keyed row": {
			mutate:  edit("jobs.start", func(e *httpwire.Endpoint) { e.PersonActions = []string{"person_setting"} }),
			refused: []string{`row "jobs.start"`, "Keyed", "PersonOnly"},
		},
		"a Keyed PersonOnly row's name": {
			row: "person.edit", mutate: func(tb *httpwire.Table) {
				ep := personOnlyWrite
				ep.Keyed, ep.PersonActions = true, []string{"person_setting"}
				addRow(ep)(tb)
			},
			has: []errcode.Code{"person_required", "idempotency_in_flight"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			tc.mutate(tb)
			got, err := httpwire.Derive(described(tb), guardCodes)
			if tc.refused != nil {
				if err == nil {
					t.Fatal("Derive accepted the table")
				}
				for _, w := range tc.refused {
					if !strings.Contains(err.Error(), w) {
						t.Errorf("error %q does not hold %q", err, w)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("Derive: %v", err)
			}
			union := row(got, tc.row).Errors
			for _, c := range tc.has {
				if !slices.Contains(union, c) {
					t.Errorf("union %v lacks %s", union, c)
				}
			}
			for _, c := range tc.lacks {
				if slices.Contains(union, c) {
					t.Errorf("union %v holds %s", union, c)
				}
			}
		})
	}
}

func TestDeriveRefusesReasons(t *testing.T) {
	reasons := func(name string, r map[errcode.Code]httpwire.ReasonSet) func(*httpwire.Table) {
		return edit(name, func(e *httpwire.Endpoint) { e.Reasons = r })
	}
	runRefusals(t, map[string]refusal{
		"code outside union": {reasons("jobs.list", map[errcode.Code]httpwire.ReasonSet{"job_running": {Listed: []string{"running"}}}), []string{`row "jobs.list"`, `"job_running"`, "union"}},
		"reason grammar":     {reasons("jobs.start", map[errcode.Code]httpwire.ReasonSet{"job_running": {Listed: []string{"Running"}}}), []string{`row "jobs.start"`, `"Running"`}},
		"reason too long":    {reasons("jobs.start", map[errcode.Code]httpwire.ReasonSet{"job_running": {Listed: []string{strings.Repeat("r", 65)}}}), []string{`row "jobs.start"`, "reason"}},
		"reason twice":       {reasons("jobs.start", map[errcode.Code]httpwire.ReasonSet{"job_running": {Listed: []string{"running", "running"}}}), []string{`row "jobs.start"`, `"running"`, "twice"}},
		"empty closed set":   {reasons("jobs.start", map[errcode.Code]httpwire.ReasonSet{"job_running": {}}), []string{`row "jobs.start"`, `"job_running"`}},
	})
}

func TestDeriveAcceptsAnOpenReasonSetWithNoList(t *testing.T) {
	tb := fixtureTable(t)
	row(tb, "jobs.start").Reasons = map[errcode.Code]httpwire.ReasonSet{"job_running": {Open: true}}
	got, err := httpwire.Derive(described(tb), guardCodes)
	if err != nil {
		t.Fatalf("Derive = %v, want nil", err)
	}
	if rs := row(got, "jobs.start").Reasons["job_running"]; !rs.Open || len(rs.Listed) != 0 {
		t.Errorf("derived reason set = %+v, want open with no list", rs)
	}
}

func TestDeriveRefusesCodesOutsideTheCatalog(t *testing.T) {
	runRefusals(t, map[string]refusal{
		"own code": {edit("jobs.start", func(e *httpwire.Endpoint) { e.Codes = []errcode.Code{"job_gone"} }), []string{`row "jobs.start"`, `"job_gone"`, "catalog"}},
		"guard code": {
			func(tb *httpwire.Table) { tb.Catalog = newCatalog(t) },
			[]string{`row "jobs.list"`, `"auth_required"`, "catalog"},
		},
	})
}

func TestDeriveRefusesOwners(t *testing.T) {
	owner := func(f func(o *httpwire.Owner)) func(*httpwire.Table) {
		return edit("job.get", func(e *httpwire.Endpoint) {
			o := jobOwner()
			f(o)
			e.Owners = []*httpwire.Owner{o}
		})
	}
	runRefusals(t, map[string]refusal{
		"nil owner":     {edit("job.get", func(e *httpwire.Endpoint) { e.Owners = []*httpwire.Owner{nil} }), []string{`row "job.get"`, "nil"}},
		"unnamed owner": {owner(func(o *httpwire.Owner) { o.Name = "" }), []string{`owner ""`, "Name"}},
		"nil err":       {owner(func(o *httpwire.Owner) { o.Codes[0].Err = nil }), []string{`owner "jobs"`, "Codes[0] sets neither Err nor Type"}},
		"empty code":    {owner(func(o *httpwire.Owner) { o.Codes[0].Code = "" }), []string{`owner "jobs"`, "ErrJobMissing", "code"}},
		"not a sentinel": {owner(func(o *httpwire.Owner) {
			o.Codes = append(o.Codes, httpwire.OwnerCode{Err: errStray, Code: "job_missing"})
		}), []string{`owner "jobs"`, fmt.Sprintf("Codes[2] maps an error of type %T", errStray), "Sentinels"}},
		"unlisted sentinel": {
			owner(func(o *httpwire.Owner) { o.Codes = o.Codes[:1] }), []string{`owner "jobs"`, "ErrRunMissing", "neither"},
		},
		"sentinel in both": {
			owner(func(o *httpwire.Owner) { o.Outside["ErrJobMissing"] = "kept inside" }), []string{`owner "jobs"`, "ErrJobMissing", "both"},
		},
		"sentinel under two codes": {
			owner(func(o *httpwire.Owner) {
				o.Codes = append(o.Codes, httpwire.OwnerCode{Err: errJobMissing, Code: "job_running"})
			}), []string{`owner "jobs"`, "ErrJobMissing", "twice"},
		},
		"outside name no sentinel": {
			owner(func(o *httpwire.Owner) { o.Outside["ErrGone"] = "never declared" }), []string{`owner "jobs"`, "ErrGone"},
		},
		"outside with no reason": {
			owner(func(o *httpwire.Owner) { o.Outside["ErrLocked"] = "" }), []string{`owner "jobs"`, "ErrLocked", "reason"},
		},
		"nil sentinel value": {
			owner(func(o *httpwire.Owner) { o.Sentinels["ErrNil"] = nil; o.Outside["ErrNil"] = "none" }), []string{`owner "jobs"`, "ErrNil", "nil"},
		},
		"code outside catalog": {
			owner(func(o *httpwire.Owner) { o.Codes[1].Code = "run_missing" }), []string{`owner "jobs"`, `"run_missing"`, "catalog"},
		},
	})
}

// An OwnerCode sets exactly one of Err and Type, a Type is a concrete error
// type, and every name of Types is mapped by a Type entry or listed in
// Through with a reason; a table-level owner is checked as a row's is.
func TestOwnerCodeShape(t *testing.T) {
	typed := func(f func(o *httpwire.Owner)) func(*httpwire.Table) {
		return edit("job.get", func(e *httpwire.Endpoint) {
			o := jobOwner()
			o.Types = map[string]reflect.Type{"incompleteError": incompleteType, "kindError": kindType}
			o.Codes = append(o.Codes, httpwire.OwnerCode{Type: incompleteType, Code: "job_running"})
			o.Through = map[string]string{"kindError": "answered through ErrJobMissing"}
			f(o)
			e.Owners = []*httpwire.Owner{o}
		})
	}
	at := `owner "jobs"`
	runRefusals(t, map[string]refusal{
		"both Err and Type": {typed(func(o *httpwire.Owner) { o.Codes[0].Type = incompleteType }), []string{at, "Codes[0] sets both Err and Type"}},
		"neither Err nor Type": {typed(func(o *httpwire.Owner) {
			o.Codes = append(o.Codes, httpwire.OwnerCode{Code: "job_running"})
		}), []string{at, "Codes[3] sets neither Err nor Type"}},
		"a Type that is no error":     {typed(func(o *httpwire.Owner) { o.Codes[2].Type = reflect.TypeFor[job]() }), []string{at, "Codes[2]'s Type", "does not implement error"}},
		"a Type that is an interface": {typed(func(o *httpwire.Owner) { o.Codes[2].Type = reflect.TypeFor[error]() }), []string{at, "Codes[2]'s Type error is an interface"}},
		"a type listed twice": {typed(func(o *httpwire.Owner) {
			o.Codes = append(o.Codes, httpwire.OwnerCode{Type: incompleteType, Code: "job_missing"})
		}), []string{at, "type *httpwire_test.incompleteError is listed twice in Codes"}},
		"an unmapped type":            {typed(func(o *httpwire.Owner) { o.Codes = o.Codes[:2] }), []string{at, "type incompleteError is in neither Codes nor Through"}},
		"a type in Codes and Through": {typed(func(o *httpwire.Owner) { o.Through["incompleteError"] = "x" }), []string{at, "type incompleteError is in both Codes and Through"}},
		"a Through name of no type":   {typed(func(o *httpwire.Owner) { o.Through["goneError"] = "x" }), []string{at, "Through names goneError, which is not one of its Types"}},
		"a Through with no reason":    {typed(func(o *httpwire.Owner) { o.Through["kindError"] = " " }), []string{at, "Through gives kindError no reason"}},
		"a nil Types value":           {typed(func(o *httpwire.Owner) { o.Types["nilError"] = nil }), []string{at, `Types["nilError"] is nil`}},
		"a Types value that is no error": {typed(func(o *httpwire.Owner) {
			o.Types["job"], o.Through["job"] = reflect.TypeFor[job](), "x"
		}), []string{at, `Types["job"] is httpwire_test.job, which does not implement error`}},
		"a Types key that is not the type's name": {typed(func(o *httpwire.Owner) {
			o.Types["otherError"], o.Through["otherError"] = untilType, "x"
		}), []string{at, `Types["otherError"] is *httpwire_test.untilError, whose name is not "otherError"`}},
		"a Type entry's empty code":               {typed(func(o *httpwire.Owner) { o.Codes[2].Code = "" }), []string{at, "type *httpwire_test.incompleteError maps to an empty code"}},
		"a Type entry's code outside the catalog": {typed(func(o *httpwire.Owner) { o.Codes[2].Code = "setup_gone" }), []string{at, `code "setup_gone" of type *httpwire_test.incompleteError is not in the catalog`}},
		"a nil table-level owner":                 {func(tb *httpwire.Table) { tb.Owners = []*httpwire.Owner{nil} }, []string{"Table.Owners holds a nil owner"}},
		"a table-level owner's refusal": {func(tb *httpwire.Table) {
			o := jobOwner()
			o.Name = "shared"
			o.Codes[0].Err = nil
			tb.Owners = []*httpwire.Owner{o}
		}, []string{`owner "shared"`, "Codes[0] sets neither Err nor Type"}},
	})
}

// A Type entry may name a type the owner package does not declare, such as
// errcode.FieldErrors: Types is what the package must map, not a limit on
// what an entry matches.
func TestOwnerTypeOutsideTypes(t *testing.T) {
	tb := fixtureTable(t)
	o := jobOwner()
	o.Codes = append(o.Codes, httpwire.OwnerCode{Type: incompleteType, Code: "job_running"})
	row(tb, "job.get").Owners = []*httpwire.Owner{o}
	if _, err := httpwire.Derive(described(tb), guardCodes); err != nil {
		t.Errorf("Derive = %v, want a Type entry outside Types accepted", err)
	}
}

// A row that is not Keyed, a GET or a write, may declare a PreLookup code,
// listed or mapped by an owner; a Keyed row may not, nor any row one of
// httpwire's own. No row lists a 401, PreLookup or not, and no owner maps
// one, the table's included: only the guard answers one.
func TestOwnCodePreLookup(t *testing.T) {
	lists := func(name string, code errcode.Code) func(*httpwire.Table) {
		return edit(name, func(e *httpwire.Endpoint) { e.Codes = append(e.Codes, code) })
	}
	maps := func(name string, code errcode.Code) func(*httpwire.Table) {
		return func(tb *httpwire.Table) {
			o := jobOwner()
			o.Codes[0].Code = code
			row(tb, name).Owners = []*httpwire.Owner{o}
		}
	}
	tableMaps := func(code errcode.Code) func(*httpwire.Table) {
		return func(tb *httpwire.Table) {
			o := jobOwner()
			o.Codes[0].Code = code
			tb.Owners = append(tb.Owners, o)
		}
	}
	ended := func(f func(*httpwire.Table)) func(*httpwire.Table) {
		return func(tb *httpwire.Table) {
			tb.Catalog = fixtureCatalog(t, map[errcode.Code]httpwire.Spec{"session_ended": {Status: http.StatusUnauthorized, Remediation: "Sign in again."}})
			f(tb)
		}
	}
	runRefusals(t, map[string]refusal{
		"a Keyed row":               {lists("jobs.start", "auth_forbidden"), []string{`row "jobs.start"`, `the row's own code "auth_forbidden" is PreLookup, which a Keyed row's handler never answers`}},
		"an owner's on a Keyed row": {maps("jobs.start", "auth_forbidden"), []string{`row "jobs.start"`, `"auth_forbidden" is PreLookup, which a Keyed row's handler never answers`}},
		"httpwire's own":            {lists("job.get", "bad_body"), []string{`row "job.get"`, `the row's own code "bad_body" is httpwire's, which only the binder answers`}},
		"held_limit":                {lists("job.get", "held_limit"), []string{`row "job.get"`, `"held_limit" is httpwire's`}},
		"a PreLookup 401":           {lists("job.get", "auth_required"), []string{`row "job.get"`, `the row's own code "auth_required" is a 401, which only the guard answers, with its challenge`}},
		"a 401 on a write":          {ended(lists("archive.export", "session_ended")), []string{`row "archive.export"`, `"session_ended" is a 401, which only the guard answers`}},
		"an owner's 401":            {ended(maps("job.get", "session_ended")), []string{`owner "jobs"`, `sentinel ErrJobMissing maps to "session_ended", a 401, which only the guard answers, with its challenge`}},
		"a table owner's 401":       {ended(tableMaps("session_ended")), []string{`owner "jobs"`, `sentinel ErrJobMissing maps to "session_ended", a 401`}},
		"a table owner's guard 401": {tableMaps("auth_required"), []string{`owner "jobs"`, `sentinel ErrJobMissing maps to "auth_required", a 401`}},
	})
	for name, tc := range map[string]struct {
		row string
		f   func(*httpwire.Table)
	}{
		"a Session GET row listing auth_forbidden":   {"job.get", lists("job.get", "auth_forbidden")},
		"a write that is not Keyed listing it":       {"archive.export", lists("archive.export", "auth_forbidden")},
		"an owner of a GET row mapping it":           {"job.get", maps("job.get", "auth_forbidden")},
		"an owner of a write that is not Keyed, too": {"settings.save", maps("settings.save", "auth_forbidden")},
	} {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			tc.f(tb)
			got, err := httpwire.Derive(described(tb), guardCodes)
			if err != nil {
				t.Fatalf("Derive = %v, want it accepted", err)
			}
			if errs := row(got, tc.row).Errors; !slices.Contains(errs, "auth_forbidden") {
				t.Errorf("%s's Errors = %v, want auth_forbidden in the union", tc.row, errs)
			}
		})
	}
}

// listErr is an error type == cannot compare.
type listErr struct{ items []string }

func (e listErr) Error() string { return strings.Join(e.items, ",") }

// heldErr can hold an incomparable value in a comparable struct.
type heldErr struct{ v any }

func (heldErr) Error() string { return "held" }

// emptyErr is a zero-length array of incomparable structs: == panics on it.
type emptyErr [0]struct{ items []string }

func (emptyErr) Error() string { return "empty" }

func TestDeriveRefusesAnIncomparableSentinel(t *testing.T) {
	for name, sentinel := range map[string]func() error{
		"a slice member":                    func() error { return listErr{items: []string{"a"}} },
		"an interface member holding slice": func() error { return heldErr{v: []string{"a"}} },
		"a zero-length array":               func() error { return emptyErr{} },
		"an interface member holding one":   func() error { return heldErr{v: emptyErr{}} },
	} {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			o := jobOwner()
			o.Sentinels["ErrList"] = sentinel()
			o.Codes = append(o.Codes, httpwire.OwnerCode{Err: sentinel(), Code: "job_missing"})
			row(tb, "job.get").Owners = []*httpwire.Owner{o}
			_, err := httpwire.Derive(described(tb), guardCodes)
			if err == nil || !strings.Contains(err.Error(), "Codes[2]") || !strings.Contains(err.Error(), "Sentinels") {
				t.Errorf("Derive = %v, want Codes[2] refused as no sentinel errors.Is can match", err)
			}
		})
	}
}

// claimsErr matches every error by its Is method, and == compares it.
type claimsErr struct{}

func (claimsErr) Error() string   { return "claims" }
func (claimsErr) Is(e error) bool { return true }

// A Codes entry names a sentinel by ==. One that errors.Is alone would match,
// by the Is method of either side, is not listed.
func TestDeriveMatchesASentinelByIdentity(t *testing.T) {
	for name, tc := range map[string]struct {
		listed, coded error
		ok            bool
	}{
		"the sentinel itself":          {claimsErr{}, claimsErr{}, true},
		"an error that claims it":      {errors.New("listed"), claimsErr{}, false},
		"an error the sentinel claims": {claimsErr{}, errors.New("coded"), false},
	} {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			o := jobOwner()
			o.Sentinels["ErrListed"] = tc.listed
			o.Codes = append(o.Codes, httpwire.OwnerCode{Err: tc.coded, Code: "job_missing"})
			row(tb, "job.get").Owners = []*httpwire.Owner{o}
			_, err := httpwire.Derive(described(tb), guardCodes)
			if tc.ok != (err == nil) || !tc.ok && !strings.Contains(err.Error(), "Codes[2]") {
				t.Errorf("Derive = %v, want it accepted: %v", err, tc.ok)
			}
		})
	}
}

// The whole message is checked, so even a fragment of the cause shows.
func TestAnUnlistedSentinelIsNamedByItsType(t *testing.T) {
	secret := errors.New("dial postgres://app:canary-pw@db.internal:5432/app")
	unlisted := func(tb *httpwire.Table) {
		o := jobOwner()
		o.Codes = append(o.Codes, httpwire.OwnerCode{Err: secret, Code: "job_missing"})
		row(tb, "job.get").Owners = []*httpwire.Owner{o}
	}
	t.Run("Derive", func(t *testing.T) {
		tb := fixtureTable(t)
		unlisted(tb)
		_, err := httpwire.Derive(described(tb), guardCodes)
		unlistedNamed(t, err, secret)
	})
	t.Run("New", func(t *testing.T) {
		c := newCase(t)
		unlisted(c.tb)
		_, err := c.build()
		unlistedNamed(t, err, secret)
	})
}

func unlistedNamed(t *testing.T, err, secret error) {
	t.Helper()
	if err == nil {
		t.Fatal("accepted an owner entry whose Err is none of its Sentinels")
	}
	want := fmt.Sprintf(`httpwire: owner "jobs": Codes[2] maps an error of type %T, which is not one of its Sentinels`, secret)
	if got := err.Error(); got != want {
		t.Errorf("error %q, want exactly %q", got, want)
	}
	if !errors.Is(err, secret) {
		t.Errorf("errors.Is(%v, the unlisted error) = false, want it behind Unwrap", err)
	}
}

func TestOneDiagnosticLineKeepsEveryCause(t *testing.T) {
	first, second := errors.New("first"), errors.New("second")
	twoOwners := func(tb *httpwire.Table) {
		a, b := jobOwner(), jobOwner()
		a.Codes = append(a.Codes, httpwire.OwnerCode{Err: first, Code: "job_missing"})
		b.Codes = append(b.Codes, httpwire.OwnerCode{Err: second, Code: "job_missing"})
		row(tb, "job.get").Owners = []*httpwire.Owner{a, b}
	}
	want := fmt.Sprintf(`httpwire: owner "jobs": Codes[2] maps an error of type %T, which is not one of its Sentinels`, first)
	check := func(t *testing.T, err error) {
		t.Helper()
		if err == nil || err.Error() != want || !errors.Is(err, first) || !errors.Is(err, second) {
			t.Errorf("error %v (errors.Is first %t, second %t), want exactly %q with both errors behind it", err, errors.Is(err, first), errors.Is(err, second), want)
		}
	}
	t.Run("Derive", func(t *testing.T) {
		tb := fixtureTable(t)
		twoOwners(tb)
		_, err := httpwire.Derive(described(tb), guardCodes)
		check(t, err)
	})
	t.Run("New", func(t *testing.T) {
		c := newCase(t)
		twoOwners(c.tb)
		_, err := c.build()
		check(t, err)
	})
}

func TestUnionOfARawRead(t *testing.T) {
	tb := fixtureTable(t)
	addRow(httpwire.Endpoint{Name: "files.get", Method: http.MethodGet, Path: "/file", Kind: httpwire.Raw, ContentTypes: []string{"text/csv"}})(tb)
	got, err := httpwire.Derive(described(tb), guardCodes)
	if err != nil {
		t.Fatal(err)
	}
	want := join([]errcode.Code{"http11_required", "idempotency_key_unsupported", "upgrade_required", "auth_required"}, everyRow)
	if e := row(got, "files.get").Errors; !slices.Equal(e, want) {
		t.Errorf("Errors = %v, want %v", e, want)
	}
}

func TestDeriveChecksASharedOwnerOnce(t *testing.T) {
	tb := fixtureTable(t)
	o := jobOwner()
	o.Codes[0].Err = nil
	row(tb, "job.get").Owners = []*httpwire.Owner{o}
	row(tb, "jobs.list").Owners = []*httpwire.Owner{o}
	_, err := httpwire.Derive(described(tb), guardCodes)
	if err == nil {
		t.Fatal("Derive accepted an owner entry with no Err")
	}
	if n := strings.Count(err.Error(), "sets neither Err nor Type"); n != 1 {
		t.Errorf("the entry with no Err is reported %d times, want once: %v", n, err)
	}
}

func TestDeriveRefusesNoneAsADeclaredType(t *testing.T) {
	none := reflect.TypeFor[httpwire.None]()
	runRefusals(t, map[string]refusal{
		"Params":   {edit("job.get", func(e *httpwire.Endpoint) { e.Params = none }), []string{`row "job.get": Params is httpwire.None`}},
		"Query":    {edit("job.get", func(e *httpwire.Endpoint) { e.Query = none }), []string{`row "job.get": Query is httpwire.None`}},
		"Request":  {edit("jobs.start", func(e *httpwire.Endpoint) { e.Request = none }), []string{`row "jobs.start": Request is httpwire.None`}},
		"Response": {edit("job.get", func(e *httpwire.Endpoint) { e.Response = none }), []string{`row "job.get": Response is httpwire.None`}},
		"a Success Response": {edit("events.wait", func(e *httpwire.Endpoint) {
			e.Successes = []httpwire.Success{{Status: http.StatusCreated, Response: none}}
		}), []string{`row "events.wait": extra success 201 sets Response to httpwire.None`}},
		"an event's Data": {edit("live.stream", func(e *httpwire.Endpoint) { e.Events[0].Data = none }), []string{`row "live.stream"`, `event "changed"`, "Data"}},
	})
}

// Derive refuses a row that is not Public when it is given no guard's
// codes, since its union would lack them: the Guard stays the table's.
func TestDeriveNeedsGuard(t *testing.T) {
	_, err := httpwire.Derive(described(fixtureTable(t)), nil)
	want := `row "jobs.list" admits a Session class, which needs a guard: pass WithGuard to New, or the guard's Codes to Derive`
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("Derive with no guard = %v, want a refusal holding %q", err, want)
	}
	if err != nil && strings.Count(err.Error(), "needs a guard") != 1 {
		t.Errorf("Derive with no guard printed the refusal more than once: %v", err)
	}
	tb := fixtureTable(t)
	tb.Endpoints = []httpwire.Endpoint{*row(tb, "auth.sso")}
	tb.Lists, tb.Schemes = httpwire.Access{}, nil
	if _, err := httpwire.Derive(described(tb), nil); err != nil {
		t.Errorf("Derive of a Public-only table with no guard = %v, want the table", err)
	}
}

// TestRecentAuthForms pins the codes each recency form brings: a row's union
// holds the guard's codes for its own form, and a row listing a person
// action holds the guard's codes for both forms, since PersonGuard.Person
// may ask either (access's key_rotate asks a full sign-in).
func TestRecentAuthForms(t *testing.T) {
	const stepUp, fullSignIn errcode.Code = "auth_recent_auth_required", "auth_full_sign_in_required"
	codes := func(a httpwire.Access) []errcode.Code {
		switch a.RecentAuth {
		case httpwire.RecentStepUp:
			return append(guardCodes(a), stepUp)
		case httpwire.RecentFullSignIn:
			return append(guardCodes(httpwire.Access{Class: a.Class}), fullSignIn)
		}
		return guardCodes(a)
	}
	for name, tc := range map[string]struct {
		row        httpwire.Endpoint
		has, lacks []errcode.Code
	}{
		"a step-up row": {
			row: httpwire.Endpoint{Name: "me.edit", Method: http.MethodPost, Path: "/me/edit", Access: httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}, RecentAuth: httpwire.RecentStepUp}},
			has: []errcode.Code{stepUp}, lacks: []errcode.Code{fullSignIn},
		},
		"a full sign-in row": {
			row: httpwire.Endpoint{Name: "keys.rotate", Method: http.MethodPost, Path: "/kr/rotate", Access: httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}, PersonOnly: true, RecentAuth: httpwire.RecentFullSignIn}},
			has: []errcode.Code{fullSignIn}, lacks: []errcode.Code{stepUp},
		},
		"a row listing a person action": {
			row: httpwire.Endpoint{Name: "secret.edit", Method: http.MethodPost, Path: "/sec/edit", Access: httpwire.Access{Class: httpwire.Session, Schemes: []string{"session"}}, PersonActions: []string{"secret_retarget"}},
			has: []errcode.Code{"person_required", stepUp, fullSignIn},
		},
	} {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			tb.Catalog = fixtureCatalog(t, guardSpecs(map[errcode.Code]int{fullSignIn: http.StatusForbidden}))
			addRow(tc.row)(tb)
			got, err := httpwire.Derive(described(tb), codes)
			if err != nil {
				t.Fatalf("Derive: %v", err)
			}
			union := row(got, tc.row.Name).Errors
			for _, c := range tc.has {
				if !slices.Contains(union, c) {
					t.Errorf("union %v lacks %s", union, c)
				}
			}
			for _, c := range tc.lacks {
				if slices.Contains(union, c) {
					t.Errorf("union %v holds %s", union, c)
				}
			}
		})
	}
}

// fixtureAreas describes each area of fixtureTable's rows.
func fixtureAreas() []httpwire.Area {
	return []httpwire.Area{
		{Name: "jobs", Description: "Jobs the app runs."},
		{Name: "job", Description: "One job the app runs."},
		{Name: "settings", Description: "The app's settings."},
		{Name: "archive", Description: "Archives of the app's data."},
		{Name: "events", Description: "Nudges a client waits for."},
		{Name: "live", Description: "The change stream."},
		{Name: "auth", Description: "Signing in."},
	}
}

func areaNames(areas []httpwire.Area) []string {
	names := make([]string, len(areas))
	for i, a := range areas {
		names[i] = a.Name
	}
	return names
}

// Derive holds Areas to the areas the mounted rows are in, each described
// once, by the table or by one adapter, whichever source its rows come from.
func TestAreas(t *testing.T) {
	toasts := httpwire.Area{Name: "toasts", Description: "Toasts the app shows."}
	withToasts := func(tb *httpwire.Table, areas ...httpwire.Area) *httpwire.Adapter {
		a := toastAdapter()
		a.Areas = areas
		mountToasts(tb, a)
		return a
	}
	appToast := httpwire.Endpoint{
		Name: "toasts.delete", Method: http.MethodDelete, Path: "/toasts", Summary: "Delete toasts", Description: "Deletes the toasts.",
		Access: session,
	}
	for name, tc := range map[string]struct {
		edit func(tb *httpwire.Table)
		want string   // "" derives
		got  []string // the derived Areas' names, when it derives
	}{
		"every area described once": {edit: func(*httpwire.Table) {}, got: []string{"jobs", "job", "settings", "archive", "events", "live", "auth"}},
		"a row in an undescribed area": {
			edit: func(tb *httpwire.Table) {
				tb.Areas = slices.DeleteFunc(tb.Areas, func(a httpwire.Area) bool { return a.Name == "auth" })
			},
			want: `row "auth.sso" is in area "auth", which no Areas entry of the table or its adapters describes`,
		},
		"an area no row is in": {
			edit: func(tb *httpwire.Table) {
				tb.Areas = append(tb.Areas, httpwire.Area{Name: "ghosts", Description: "Gone."})
			},
			want: `Areas describes "ghosts", which no row is in`,
		},
		"an area twice": {
			edit: func(tb *httpwire.Table) {
				tb.Areas = append(tb.Areas, httpwire.Area{Name: "jobs", Description: "Again."})
			},
			want: `area "jobs" is described twice`,
		},
		"an empty name": {
			edit: func(tb *httpwire.Table) { tb.Areas = append(tb.Areas, httpwire.Area{Description: "Nameless."}) },
			want: `Areas[7] has no name`,
		},
		"an empty description": {
			edit: func(tb *httpwire.Table) { tb.Areas[0].Description = " \n" },
			want: `area "jobs" has no description`,
		},
		"a description that is not UTF-8": {
			edit: func(tb *httpwire.Table) { tb.Areas[0].Description = "Jobs \xff." },
			want: `area "jobs": the description is not valid UTF-8`,
		},
		"an upper-case name": {
			edit: func(tb *httpwire.Table) { tb.Areas[0].Name = "Jobs" },
			want: `area "Jobs": the name is not one row-name segment`,
		},
		"a doubled underscore": {
			edit: func(tb *httpwire.Table) {
				tb.Areas = append(tb.Areas, httpwire.Area{Name: "job__runs", Description: "Runs."})
			},
			want: `area "job__runs": the name is not one row-name segment`,
		},
		"a whole row name": {
			edit: func(tb *httpwire.Table) {
				tb.Areas = append(tb.Areas, httpwire.Area{Name: "jobs.list", Description: "One row."})
			},
			want: `area "jobs.list": the name is not one row-name segment`,
		},
		"an adapter area folded for a mounted row": {
			edit: func(tb *httpwire.Table) { withToasts(tb, toasts) },
			got:  []string{"jobs", "job", "settings", "archive", "events", "live", "auth", "toasts"},
		},
		"an adapter area no mounted row is in is dropped": {
			edit: func(tb *httpwire.Table) {
				a := withToasts(tb, toasts)
				tb.Adapters[0] = httpwire.AdapterUse{Adapter: a, Skip: []string{"toasts.all", "toasts.mark_seen"}}
			},
			got: []string{"jobs", "job", "settings", "archive", "events", "live", "auth"},
		},
		"an app row in an adapter's area": {
			edit: func(tb *httpwire.Table) {
				a := withToasts(tb, toasts)
				tb.Adapters[0] = httpwire.AdapterUse{Adapter: a, Skip: []string{"toasts.all", "toasts.mark_seen"}}
				tb.Endpoints = append(tb.Endpoints, appToast)
			},
			got: []string{"jobs", "job", "settings", "archive", "events", "live", "auth", "toasts"},
		},
		"an adapter row in an app's area": {
			edit: func(tb *httpwire.Table) {
				withToasts(tb)
				tb.Areas = append(tb.Areas, toasts)
			},
			got: []string{"jobs", "job", "settings", "archive", "events", "live", "auth", "toasts"},
		},
		"an adapter row in an undescribed area": {
			edit: func(tb *httpwire.Table) { withToasts(tb) },
			want: `row "toasts.all" (adapter "toasthttp") is in area "toasts", which no Areas entry of the table or its adapters describes`,
		},
		"an area described by the table and an adapter": {
			edit: func(tb *httpwire.Table) {
				withToasts(tb, toasts)
				tb.Areas = append(tb.Areas, toasts)
			},
			want: `area "toasts" is described by the table and adapter "toasthttp"`,
		},
		"an area described by two adapters": {
			edit: func(tb *httpwire.Table) {
				withToasts(tb, toasts)
				tb.Adapters = append(tb.Adapters, httpwire.AdapterUse{Adapter: &httpwire.Adapter{Name: "toastmore", Areas: []httpwire.Area{toasts}}})
			},
			want: `area "toasts" is described by adapters "toasthttp" and "toastmore"`,
		},
		"an adapter area twice": {
			edit: func(tb *httpwire.Table) { withToasts(tb, toasts, toasts) },
			want: `adapter "toasthttp": area "toasts" is described twice`,
		},
		"an adapter area off grammar": {
			edit: func(tb *httpwire.Table) {
				withToasts(tb, toasts, httpwire.Area{Name: "Toasts", Description: "Toasts."})
			},
			want: `adapter "toasthttp": area "Toasts": the name is not one row-name segment`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			tb.Lists = httpwire.Access{} // its rows bring an area of their own
			row(tb, "jobs.list").Changes, row(tb, "job.get").Changes = nil, nil
			tc.edit(tb)
			got, err := httpwire.Derive(tb, guardCodes)
			switch {
			case tc.want != "":
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("Derive = %v, want an error holding %q", err, tc.want)
				}
			case err != nil:
				t.Fatalf("Derive: %v", err)
			case !slices.Equal(areaNames(got.Areas), tc.got):
				t.Errorf("derived Areas = %v, want %v", areaNames(got.Areas), tc.got)
			}
		})
	}
	t.Run("the input keeps its own Areas", func(t *testing.T) {
		tb := fixtureTable(t)
		a := withToasts(tb, toasts)
		got, err := httpwire.Derive(tb, guardCodes)
		if err != nil {
			t.Fatal(err)
		}
		got.Areas[0].Description = "changed"
		if len(tb.Areas) != 7 || tb.Areas[0].Description != "Jobs the app runs." || len(a.Areas) != 1 {
			t.Errorf("Derive or an edit of its result changed the input's Areas: %v, adapter %v", tb.Areas, a.Areas)
		}
	})
}

// Every row has a one-line summary of at most 200 bytes, which every
// generic viewer and the reference list it under.
func TestSummaryRequired(t *testing.T) {
	const tooLong = `row "jobs.list": the summary is not one line of at most 200 bytes`
	for name, tc := range map[string]struct {
		summary string
		want    string // "" derives
	}{
		"none":          {"", `row "jobs.list": Summary is empty`},
		"white space":   {" \t", `row "jobs.list": Summary is empty`},
		"two lines":     {"List jobs\nand runs", tooLong},
		"a CR":          {"List jobs\r", tooLong},
		"201 bytes":     {strings.Repeat("s", 201), tooLong},
		"200 bytes":     {strings.Repeat("é", 100), ""},
		"U+200E":        {"List \u200ejobs", tooLong},
		"U+061C":        {"List \u061cjobs", tooLong},
		"a C1 control":  {"List \u0085jobs", tooLong},
		"invalid UTF-8": {"List \xffjobs", tooLong},
	} {
		t.Run(name, func(t *testing.T) {
			tb := fixtureTable(t)
			row(tb, "jobs.list").Summary = tc.summary
			_, err := httpwire.Derive(tb, guardCodes)
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("Derive: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("Derive = %v, want an error holding %q", err, tc.want)
			}
		})
	}
}
