package wiregen_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/errcode"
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
	}
	return httpwire.Admitted(r.Context(), httpwire.KeyPrincipal("k:fixture", nil), a.Schemes[0])
}

func (binderGuard) Codes(a httpwire.Access) []errcode.Code { return table.GuardCodes(a) }
func (binderGuard) Person(context.Context, string) error   { return nil }

type binderFeed struct{}

func (binderFeed) Position(*http.Request, []string) string { return `store=1;epoch="a"` }

// notFound is the producer the Raw rows bind: the binder tests never call it.
func notFound(w http.ResponseWriter, r *http.Request) error {
	http.NotFound(w, r)
	return nil
}

// productBindings binds every row of servedTable.
func productBindings() []httpwire.Binding {
	return []httpwire.Binding{
		stub[table.NoteParams, none, none, table.Note]("notes.read"),
		stub[none, none, table.Registration, httpwire.Status[table.User]]("users.register"),
		httpwire.BindProducer("covers.get", notFound),
		httpwire.BindProducer("auth.sso", notFound),
		httpwire.BindProducer("files.get", notFound),
		httpwire.BindStream("events.stream", http.NotFoundHandler()),
	}
}

// queryTable is servedTable with a list whose query takes a page and a
// label list, a save that needs If-Match and an audit taking row headers,
// for the binder's query and header checks; queryBindings binds it.
func queryTable() *httpwire.Table {
	tbl := servedTable()
	withRowsNamed("notes.list", "notes.audit", "notes.save", "notes.attach", "covers.put")(tbl)
	return tbl
}

func queryBindings() []httpwire.Binding {
	return append(productBindings(),
		stub[none, table.NotesQuery, none, httpwire.List[table.Note]]("notes.list"),
		httpwire.Bind("notes.audit", func(context.Context, httpwire.Call[table.NoteParams, none, none, table.AuditHeaders]) (table.Note, error) {
			return table.Note{}, nil
		}),
		stub[table.NoteParams, none, table.NoteBody, table.Note]("notes.save"),
		stub[table.NoteParams, none, none, table.Note]("notes.attach"),
		stub[table.NoteParams, none, none, none]("covers.put"))
}

// servedTable is the fixture table New starts at the pinned httpwire.
func servedTable() *httpwire.Table {
	tbl := table.Table()
	table.Unkeyed(tbl)
	return tbl
}

// productOptions are the options New requires of the fixture table, the
// document aside.
func productOptions(t *testing.T) []httpwire.Option {
	t.Helper()
	l, err := httpserver.NewKeyedRateLimiter(httpserver.KeyedRate{})
	if err != nil {
		t.Fatal(err)
	}
	return []httpwire.Option{
		httpwire.WithGuard(binderGuard{}),
		httpwire.WithCursorOwner(func(httpwire.Principal) string { return "fixture" }),
		httpwire.WithKeyRate(l),
		httpwire.WithFeed(binderFeed{}),
		httpwire.WithHold(func(*http.Request) (func(), *httpwire.Error) { return nil, nil }),
		httpwire.WithIdempotency(httpwire.IdempotencyOptions{Store: newMemStore()}),
		httpwire.WithClientFloor(httpwire.ClientFloor{
			Below:   func(string) bool { return false },
			Message: func(string) string { return "Install the current client." },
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

// editOperation answers doc after f edits the operation of method and path.
func editOperation(t *testing.T, doc []byte, method, path string, f func(op map[string]any)) []byte {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(doc, &m); err != nil {
		t.Fatal(err)
	}
	op := obj(obj(obj(m["paths"])[path])[strings.ToLower(method)])
	if op == nil {
		t.Fatalf("the document has no %s %s", method, path)
	}
	f(op)
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// paramOf is op's parameter of that place and name.
func paramOf(t *testing.T, op map[string]any, in, name string) map[string]any {
	t.Helper()
	params, _ := op["parameters"].([]any)
	for _, p := range params {
		if n, _ := obj(p)["name"].(string); obj(p)["in"] == in && strings.EqualFold(n, name) {
			return obj(p)
		}
	}
	t.Fatalf("the operation has no %s parameter %s", in, name)
	return nil
}

func TestDocumentStartsBinder(t *testing.T) {
	doc := generatedDoc(t, queryTable(), table.GuardCodes)
	t.Run("the generated document", func(t *testing.T) {
		// The served union holds the guard's PreLookup codes (table.Catalog),
		// so New reads entries carrying pre_lookup, each where the catalog
		// flags the code and nowhere else.
		c := table.Catalog()
		flagged := 0
		for _, item := range obj(decodeDoc(t, string(doc))["paths"]) {
			for _, op := range obj(item) {
				for _, resp := range obj(obj(op)["responses"]) {
					for code, entry := range obj(obj(resp)["x-error-codes"]) {
						got, _ := obj(entry)["pre_lookup"].(bool)
						if want := c.PreLookup(errcode.Code(code)); got != want {
							t.Errorf("%s: %s pre_lookup = %v, want %v", obj(op)["operationId"], code, got, want)
						}
						if got && code == "auth_required" {
							flagged++
						}
					}
				}
			}
		}
		if flagged == 0 {
			t.Error("no served row's union carries the guard's PreLookup auth_required")
		}
		opts := append(productOptions(t), httpwire.WithSchema(doc))
		if _, err := httpwire.New(queryTable(), queryBindings(), opts...); err != nil {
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

// TestNewRefusesKeyedRow pins why the startup tests run servedTable: the
// pinned httpwire's New refuses a table with a Keyed row (its api.go
// idempotency check), naming the row.
func TestNewRefusesKeyedRow(t *testing.T) {
	bindings := append(productBindings(),
		stub[none, none, table.JobStart, table.Job]("jobs.start"),
		stub[none, none, table.JobStart, table.Job]("jobs.import"),
		stub[none, none, table.NoteBody, table.Note]("notes.import"))
	opts := append(productOptions(t), httpwire.WithSchema(generatedDoc(t, table.Table(), table.GuardCodes)))
	_, err := httpwire.New(table.Table(), bindings, opts...)
	if want := `row "jobs.start" is Keyed: this v1.0.0 dev tag serves no Keyed row`; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("New(a table with Keyed rows) = %v, want an error containing %q", err, want)
	}
}

func TestTablesGenerateApart(t *testing.T) {
	product := generatedDoc(t, table.Table(), table.GuardCodes)
	host := generatedDoc(t, hosttable.Table(), nil)
	t.Run("each document holds only its table's rows", func(t *testing.T) {
		if got, want := operationIDs(t, host), []string{"events.stream", hosttable.DocumentRow, "runners.delete", "runners.list", "status.get"}; !slices.Equal(got, want) {
			t.Errorf("the host document's operations = %v, want %v", got, want)
		}
		var rows []string
		for _, ep := range tableRows(table.Table()) {
			rows = append(rows, ep.Name)
		}
		slices.Sort(rows)
		if got := operationIDs(t, product); !slices.Equal(got, rows) {
			t.Errorf("the product document's operations = %v, want %v", got, rows)
		}
	})
	t.Run("two wire versions", func(t *testing.T) {
		if httpwire.WireVersion(product) == httpwire.WireVersion(host) {
			t.Errorf("both documents hash to %s", httpwire.WireVersion(host))
		}
	})
	t.Run("the host document starts its table", func(t *testing.T) {
		if _, err := httpwire.New(hosttable.Table(), hostBindings(), httpwire.WithSchema(host)); err != nil {
			t.Errorf("New(host table, host document): %v", err)
		}
	})
}
