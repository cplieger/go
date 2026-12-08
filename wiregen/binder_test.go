package wiregen_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpserver/v2"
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

// binderGuard admits everyone and carries the fixture guard's codes.
type binderGuard struct{}

func (binderGuard) Wrap(_ *httpwire.Endpoint, next http.Handler) http.Handler { return next }
func (binderGuard) Codes(a httpwire.Access) []httpserver.ErrorCode            { return table.GuardCodes(a) }

func (binderGuard) Shape(*http.Request) httpwire.Shape {
	return httpwire.Shape{Principal: httpwire.ShapeAnonymous}
}

func (binderGuard) AccountHint(*http.Request) (string, bool) { return "", false }

// Scheme answers the session scheme servedTable's session rows name.
// httpwire answers internal_not_run for a scheme a row does not accept, so
// a files.get request, whose row takes the key scheme, would fail there.
func (binderGuard) Scheme(*http.Request) string { return table.SchemeSession }

func (binderGuard) Shapes() []httpwire.Shape {
	return []httpwire.Shape{{Principal: httpwire.ShapeAnonymous}}
}
func (binderGuard) Admits(httpwire.Shape, httpwire.Access) bool { return true }
func (binderGuard) Person(context.Context) error                { return nil }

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
	who := func(*http.Request) string { return "fixture" }
	return []httpwire.Option{
		httpwire.WithGuard(binderGuard{}),
		httpwire.WithCredential(who),
		httpwire.WithCursorOwner(who),
		httpwire.WithKeyRate(l, func(*http.Request) (string, bool) { return "", false }),
		httpwire.WithFeed(binderFeed{}),
		httpwire.WithHold(func(next http.Handler) http.Handler { return next }),
		httpwire.WithIdempotency(httpwire.IdempotencyOptions{Store: newMemStore()}),
		httpwire.WithClientFloor(httpwire.ClientFloor{
			Below:   func(string) bool { return false },
			Message: func(string) string { return "Install the current client." },
		}),
	}
}

func hostBindings() []httpwire.Binding {
	return []httpwire.Binding{
		stub[none, none, none, hosttable.Status]("host.status"),
		stub[none, none, hosttable.Restart, none]("host.restart"),
	}
}

// generatedDoc renders tbl's document as Generate writes it, from the
// table Derive answers under guardCodes.
func generatedDoc(t *testing.T, tbl *httpwire.Table, guardCodes func(httpwire.Access) []httpserver.ErrorCode) []byte {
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
						if want := c.PreLookup(httpserver.ErrorCode(code)); got != want {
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
	for _, c := range []struct {
		edit         func(op map[string]any)
		name, method string
		path, want   string
	}{
		{
			name: "an optional query parameter made required", method: http.MethodGet, path: "/api/notes",
			edit: func(op map[string]any) { paramOf(t, op, "query", "limit")["required"] = true },
			want: `Query field "limit" is optional`,
		},
		{
			name: "the If-Match header made optional", method: http.MethodPut, path: "/api/notes/{id}",
			edit: func(op map[string]any) { paramOf(t, op, "header", "If-Match")["required"] = false },
			want: "If-Match header parameter is not required",
		},
		{
			name: "a query list's maxItems moved", method: http.MethodGet, path: "/api/notes",
			edit: func(op map[string]any) { obj(paramOf(t, op, "query", "label")["schema"])["maxItems"] = 9 },
			want: `Query field "label" takes maxItems 8`,
		},
		{
			name: "a query list sent as one value", method: http.MethodGet, path: "/api/notes",
			edit: func(op map[string]any) { paramOf(t, op, "query", "label")["explode"] = false },
			want: "style form and explode true",
		},
		{
			name: "a required row header made optional", method: http.MethodGet, path: "/api/notes/{id}/audit",
			edit: func(op map[string]any) { paramOf(t, op, "header", "Fixture-As")["required"] = false },
			want: `Headers field "Fixture-As" is required, but the document's parameter is optional`,
		},
		{
			name: "an optional row header made required", method: http.MethodGet, path: "/api/notes/{id}/audit",
			edit: func(op map[string]any) { paramOf(t, op, "header", "Fixture-Trace")["required"] = true },
			want: `Headers field "Fixture-Trace" is optional, but the document's parameter is required`,
		},
		{
			name: "a row header dropped", method: http.MethodGet, path: "/api/notes/{id}/audit",
			edit: func(op map[string]any) {
				params, _ := op["parameters"].([]any)
				op["parameters"] = slices.DeleteFunc(slices.Clone(params), func(p any) bool { return obj(p)["name"] == "Fixture-As" })
			},
			want: `Headers field "Fixture-As" has no header parameter in the document`,
		},
		{
			name: "a bytes body dropped", method: http.MethodPost, path: "/api/notes/{id}/attachment",
			edit: func(op map[string]any) { delete(op, "requestBody") },
			want: "takes a image/png or image/jpeg request body, but the document's operation has none",
		},
		{
			name: "a bytes body's media type dropped", method: http.MethodPost, path: "/api/notes/{id}/attachment",
			edit: func(op map[string]any) { delete(obj(obj(op["requestBody"])["content"]), "image/jpeg") },
			want: "the document's request body declares image/png, but the row takes image/png, image/jpeg",
		},
		{
			name: "a conditional row's 304 dropped", method: http.MethodGet, path: "/api/covers/{id}",
			edit: func(op map[string]any) { delete(obj(op["responses"]), "304") },
			want: `row "covers.get" is Conditional, but the document's operation declares no 304`,
		},
		{
			name: "a conditional row's If-None-Match dropped", method: http.MethodGet, path: "/api/covers/{id}",
			edit: func(op map[string]any) {
				params, _ := op["parameters"].([]any)
				op["parameters"] = slices.DeleteFunc(params, func(p any) bool { return obj(p)["name"] == "If-None-Match" })
			},
			want: `row "covers.get" is Conditional, but the document's operation takes no If-None-Match header`,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			bad := editOperation(t, doc, c.method, c.path, c.edit)
			opts := append(productOptions(t), httpwire.WithSchema(bad))
			_, err := httpwire.New(queryTable(), queryBindings(), opts...)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("New(edited document) = %v, want an error containing %q", err, c.want)
			}
		})
	}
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
		if got, want := operationIDs(t, host), []string{"host.restart", "host.status"}; !slices.Equal(got, want) {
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
	t.Run("each document parses as httpwire reads it", func(t *testing.T) {
		for name, doc := range map[string][]byte{"product": product, "host": host} {
			if _, err := httpwire.ParseSchema(doc); err != nil {
				t.Errorf("ParseSchema(%s document): %v", name, err)
			}
		}
	})
	t.Run("two wire versions", func(t *testing.T) {
		if httpwire.WireVersion(product) == httpwire.WireVersion(host) {
			t.Errorf("both documents hash to %s", httpwire.WireVersion(host))
		}
	})
	t.Run("each document starts its own table and refuses the other", func(t *testing.T) {
		if _, err := httpwire.New(hosttable.Table(), hostBindings(), httpwire.WithSchema(host)); err != nil {
			t.Errorf("New(host table, host document): %v", err)
		}
		_, err := httpwire.New(hosttable.Table(), hostBindings(), httpwire.WithSchema(product))
		if err == nil || !strings.Contains(err.Error(), `row "host.status" has no operation`) {
			t.Errorf("New(host table, product document) = %v, want the host rows refused", err)
		}
	})
}
