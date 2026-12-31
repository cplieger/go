package wiregen_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/core/sealed"
	"github.com/cplieger/go/httpserver/v3"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3/testdata/hosttable"
	"github.com/cplieger/go/wiregen/v3/testdata/table"
)

// httpwire.New is the oracle here: an app whose generated document New
// refuses, matched row by row with its table, cannot start.

type none = httpwire.None

// stub binds a JSON row with no Headers to a handler answering R's zero
// value.
func stub[P, Q, B, R any](name string) httpwire.Binding {
	return httpwire.Bind(name, func(context.Context, httpwire.Call[P, Q, B, none]) (R, error) {
		var r R
		return r, nil
	})
}

// binderGuard admits every request as the row's class requires, by the
// row's first scheme, and carries the fixture guard's codes.
type binderGuard struct{}

func (binderGuard) Admit(r *http.Request, _ string, a httpwire.Access, _ bool) httpwire.Admission {
	switch a.Class {
	case httpwire.Public:
		return httpwire.Admitted(r.Context(), httpwire.Anonymous(), "")
	case httpwire.Session:
		return httpwire.Admitted(r.Context(), httpwire.SessionPrincipal("s:fixture", "AAAAAAAAAAAAAAAAAAAAAA", nil), a.Schemes[0])
	default:
		return httpwire.Admitted(r.Context(), httpwire.KeyPrincipal("k:fixture", nil), a.Schemes[0])
	}
}

func (binderGuard) Codes(a httpwire.Access) []errcode.Code { return table.GuardCodes(a) }
func (binderGuard) Person(context.Context, string) error   { return nil }

func (binderGuard) MayRead(_ context.Context, _ httpwire.Principal, reads []httpwire.Access) ([]bool, error) {
	return slices.Repeat([]bool{true}, len(reads)), nil
}

func (binderGuard) PersonOf(httpwire.Principal) string { return "fixture" }

// notFound is the producer the Raw rows bind: the binder tests never call it.
func notFound[P any](w http.ResponseWriter, r *http.Request, _ httpwire.Call[P, none, none, none]) error {
	http.NotFound(w, r)
	return nil
}

// product serves the fixture table: jobs.start's runs, which runs counts,
// commit to store, the store its options hand New.
type product struct {
	store *memStore
	runs  atomic.Int32
}

func newProduct() *product { return &product{store: newMemStore()} }

// startJob binds jobs.start to a handler committing its job to p.store.
func (p *product) startJob() httpwire.Binding {
	return httpwire.Bind("jobs.start", func(ctx context.Context, _ httpwire.Call[none, none, table.JobStart, none]) (table.Job, error) {
		job := table.Job{ID: "j" + strconv.Itoa(int(p.runs.Add(1)))}
		return job, p.store.keep(ctx, job)
	})
}

// bindings binds every row of table.Table.
func (p *product) bindings() []httpwire.Binding {
	return []httpwire.Binding{
		stub[table.NoteParams, none, none, table.Note]("notes.get"),
		p.startJob(),
		stub[none, none, table.Registration, httpwire.Status[table.User]]("users.register"),
		httpwire.BindProducer("covers.get", notFound[table.NoteParams]),
		httpwire.BindProducer("auth.sso", notFound[none]),
		httpwire.BindProducer("files.get", notFound[table.FileParams]),
		httpwire.BindStream("events.stream", http.NotFoundHandler()),
	}
}

// queryTable is the fixture table with a list whose query takes a page and a
// label list, a save that needs If-Match and an audit taking row headers,
// for the binder's query and header checks; queryBindings binds it.
func queryTable() *httpwire.Table {
	tbl := table.Table()
	withRowsNamed("notes.list", "notes.audit", "notes.save", "notes.attach", "covers.save")(tbl)
	return tbl
}

func queryBindings(p *product) []httpwire.Binding {
	return append(p.bindings(),
		stub[none, table.NotesQuery, none, httpwire.List[table.Note]]("notes.list"),
		httpwire.Bind("notes.audit", func(context.Context, httpwire.Call[table.NoteParams, none, none, table.AuditHeaders]) (table.Note, error) {
			return table.Note{}, nil
		}),
		stub[table.NoteParams, none, table.NoteBody, table.Note]("notes.save"),
		stub[table.NoteParams, none, none, table.Note]("notes.attach"),
		stub[table.NoteParams, none, none, none]("covers.save"))
}

// options are the options New requires of the fixture table, the document
// aside.
func (p *product) options(t *testing.T) []httpwire.Option {
	t.Helper()
	l, err := httpserver.NewKeyedRateLimiter(httpserver.KeyedRate{})
	if err != nil {
		t.Fatal(err)
	}
	return []httpwire.Option{
		httpwire.WithGuard(binderGuard{}),
		httpwire.WithCursorOwner(func(httpwire.Principal) string { return "fixture" }),
		httpwire.WithSealer(sealed.New([32]byte{1})),
		httpwire.WithKeyRate(l),
		anyHold(),
		httpwire.WithIdempotency(httpwire.IdempotencyOptions{Store: p.store}),
		httpwire.WithClientFloor(httpwire.ClientFloor{
			Below:   func(string) bool { return false },
			Message: "Install the current client.",
		}),
	}
}

// generatedDoc renders tbl's document as Generate writes it, from the
// table Derive answers under guardCodes.
func generatedDoc(t *testing.T, tbl *httpwire.Table, guardCodes func(httpwire.Access) []errcode.Code) []byte {
	t.Helper()
	d, err := httpwire.Derive(tbl, guardCodes)
	if err != nil {
		t.Fatalf("Derive: %v", err)
	}
	return []byte(mustGen(t, tableRegistry(t, d).openapiFile))
}

func TestDocumentStartsBinder(t *testing.T) {
	doc := generatedDoc(t, queryTable(), table.GuardCodes)
	t.Run("the generated document", func(t *testing.T) {
		// The served union holds the guard's PreLookup codes (table.Catalog),
		// so New reads entries carrying pre_lookup, each where the catalog
		// flags the code and nowhere else.
		c := table.Catalog()
		flagged := 0
		for code, entry := range obj(decodeDoc(t, string(doc))["x-error-codes"]) {
			got, _ := obj(entry)["pre_lookup"].(bool)
			if want := c.PreLookup(errcode.Code(code)); got != want {
				t.Errorf("%s pre_lookup = %v, want %v", code, got, want)
			}
			if got && code == "auth_required" {
				flagged++
			}
		}
		if flagged == 0 {
			t.Error("no served row's union carries the guard's PreLookup auth_required")
		}
		p := newProduct()
		opts := append(p.options(t), httpwire.WithSchema(doc))
		if _, err := httpwire.New(queryTable(), queryBindings(p), opts...); err != nil {
			t.Fatalf("New refused the generated document:\n%v", err)
		}
	})
}

// operationIDs lists a document's operationIds, sorted.
func operationIDs(t *testing.T, doc []byte) []string {
	t.Helper()
	var ids []string
	for _, item := range obj(decodeDoc(t, string(doc))["paths"]) {
		for _, op := range obj(item) {
			if id, ok := obj(op)["operationId"].(string); ok {
				ids = append(ids, id)
			}
		}
	}
	slices.Sort(ids)
	return ids
}

// TestNewServesKeyedRow: a resend under the same key replays the answer
// the handler committed and runs the handler once.
func TestNewServesKeyedRow(t *testing.T) {
	p := newProduct()
	doc := generatedDoc(t, table.Table(), table.GuardCodes)
	api, err := httpwire.New(table.Table(), p.bindings(), append(p.options(t), httpwire.WithSchema(doc))...)
	if err != nil {
		t.Fatalf("New refused the Keyed row:\n%v", err)
	}
	key := `"` + strings.Repeat("k", httpwire.IdempotencyKeyMin) + `"`
	var bodies []string
	for range 2 {
		req := httptest.NewRequestWithContext(httpserver.WithTestAuthorityCovering(t.Context(), "example.com", httpserver.CredentialNames{EveryWrite: true}), http.MethodPost, "/api/jobs", strings.NewReader(`{"kind":"scan"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		req.Header.Set("Wire-Version", "1.0")
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, req)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("POST /api/jobs = %d %s, want 202", rec.Code, rec.Body)
		}
		bodies = append(bodies, rec.Body.String())
	}
	if bodies[0] != bodies[1] {
		t.Errorf("the resend answered %s, want the kept %s", bodies[1], bodies[0])
	}
	if n := p.runs.Load(); n != 1 {
		t.Errorf("the handler ran %d times, want once", n)
	}
}

func TestTablesGenerateApart(t *testing.T) {
	product := generatedDoc(t, table.Table(), table.GuardCodes)
	host := generatedDoc(t, hosttable.Table(), nil)
	t.Run("each document holds only its table's rows", func(t *testing.T) {
		if got, want := operationIDs(t, host), []string{httpwire.DocumentRow, httpwire.VersionRow, "events.stream", "machine.get", "runners.all", "runners.delete"}; !slices.Equal(got, want) {
			t.Errorf("the host document's operations = %v, want %v", got, want)
		}
		var rows []string
		for _, ep := range tableRows(derivedTable(t)) {
			rows = append(rows, ep.Name)
		}
		slices.Sort(rows)
		if got := operationIDs(t, product); !slices.Equal(got, rows) {
			t.Errorf("the product document's operations = %v, want %v", got, rows)
		}
	})
	t.Run("two digests", func(t *testing.T) {
		if httpwire.DocumentDigest(product) == httpwire.DocumentDigest(host) {
			t.Errorf("both documents hash to %s", httpwire.DocumentDigest(host))
		}
	})
	t.Run("the host document starts its table", func(t *testing.T) {
		if _, err := httpwire.New(hosttable.Table(), hostBindings(), httpwire.WithSchema(host), anyHold()); err != nil {
			t.Errorf("New(host table, host document): %v", err)
		}
	})
}
