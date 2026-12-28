package wiregen_test

import (
	"bytes"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3/testdata/hosttable"
)

func hostBindings() []httpwire.Binding {
	return []httpwire.Binding{
		stub[none, none, none, hosttable.Status]("status.get"),
		stub[none, none, none, hosttable.RunnerList]("runners.all"),
		httpwire.BindProducer("runners.delete", notFound[hosttable.RunnerParams]),
		httpwire.BindStream("events.stream", http.NotFoundHandler()),
	}
}

func opsBindings() []httpwire.Binding {
	return []httpwire.Binding{
		stub[none, none, none, hosttable.Health]("ops.healthz"),
		httpwire.BindProducer("ops.metrics", func(w http.ResponseWriter, _ *http.Request, _ httpwire.NoParts) error {
			_, err := w.Write([]byte("up 1\n"))
			return err
		}),
	}
}

// anyHold has a place for everybody, which the host's public stream asks for.
func anyHold() httpwire.Option {
	return httpwire.WithHold(func(*http.Request) (func(), *httpwire.Error) { return nil, nil })
}

// startAPI starts tbl on doc, its generated document.
func startAPI(t *testing.T, tbl *httpwire.Table, bs []httpwire.Binding, doc []byte) *httpwire.API {
	t.Helper()
	api, err := httpwire.New(tbl, bs, httpwire.WithSchema(doc), anyHold())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return api
}

// answerOf answers h's response to a GET of path.
func answerOf(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, http.NoBody))
	return w
}

func TestTwoListeners(t *testing.T) {
	opsDoc := generatedDoc(t, hosttable.Ops(), nil)
	hostDoc := generatedDoc(t, hosttable.Table(), nil)
	t.Run("the ops document holds only the ops rows, at the root", func(t *testing.T) {
		if got, want := operationIDs(t, opsDoc), []string{httpwire.DocumentRow, httpwire.VersionRow, "ops.healthz", "ops.metrics"}; !slices.Equal(got, want) {
			t.Errorf("the ops document's operations = %v, want %v", got, want)
		}
		paths := slices.Sorted(maps.Keys(obj(decodeDoc(t, string(opsDoc))["paths"])))
		if want := []string{"/healthz", "/metrics", "/openapi.json", "/version"}; !slices.Equal(paths, want) {
			t.Errorf("the ops document's paths = %v, want %v", paths, want)
		}
	})
	t.Run("the host document holds only the host rows, under its prefix", func(t *testing.T) {
		want := []string{httpwire.DocumentRow, httpwire.VersionRow, "events.stream", "runners.all", "runners.delete", "status.get"}
		if got := operationIDs(t, hostDoc); !slices.Equal(got, want) {
			t.Errorf("the host document's operations = %v, want %v", got, want)
		}
		for path := range obj(decodeDoc(t, string(hostDoc))["paths"]) {
			if !strings.HasPrefix(path, "/api/") {
				t.Errorf("the host document's path %s is outside /api", path)
			}
		}
	})
	t.Run("a stream with no sources writes no feed", func(t *testing.T) {
		ep := httpwire.Endpoint{Name: "events.stream", Method: http.MethodGet}
		if got, ok := operationOf(decodeDoc(t, string(hostDoc)), &ep)["x-feed"]; ok {
			t.Errorf("events.stream x-feed = %v, want none", got)
		}
	})
	ops := startAPI(t, hosttable.Ops(), opsBindings(), opsDoc)
	host := startAPI(t, hosttable.Table(), hostBindings(), hostDoc)
	for _, path := range []string{"/healthz", "/metrics", "/openapi.json", "/version"} {
		t.Run("each listener answers "+path+" as its own table says", func(t *testing.T) {
			if got := answerOf(t, ops, path).Code; got != http.StatusOK {
				t.Errorf("ops GET %s = %d, want 200", path, got)
			}
			if got := answerOf(t, host, path).Code; got != http.StatusNotFound {
				t.Errorf("host GET %s = %d, want 404", path, got)
			}
		})
	}
	t.Run("the host listener answers its own rows", func(t *testing.T) {
		if got := answerOf(t, host, "/api/status").Code; got != http.StatusOK {
			t.Errorf("host GET /api/status = %d, want 200", got)
		}
		if got := answerOf(t, ops, "/api/status").Code; got != http.StatusNotFound {
			t.Errorf("ops GET /api/status = %d, want 404", got)
		}
	})
}

func TestDocumentRow(t *testing.T) {
	for _, c := range []struct {
		name     string
		tbl      func() *httpwire.Table
		bindings func() []httpwire.Binding
		path     string
	}{
		{name: "the root table", tbl: hosttable.Ops, bindings: opsBindings, path: "/openapi.json"},
		{name: "the prefixed table", tbl: hosttable.Table, bindings: hostBindings, path: "/api/openapi.json"},
	} {
		t.Run(c.name, func(t *testing.T) {
			doc := generatedDoc(t, c.tbl(), nil)
			w := answerOf(t, startAPI(t, c.tbl(), c.bindings(), doc), c.path)
			if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), doc) {
				t.Errorf("GET %s = %d with %d bytes, want 200 with the written document's %d", c.path, w.Code, w.Body.Len(), len(doc))
			}
			if got := w.Header().Get("Content-Type"); got != "application/json" {
				t.Errorf("GET %s Content-Type = %q, want application/json", c.path, got)
			}
			op := obj(obj(obj(decodeDoc(t, string(doc))["paths"])[c.path])["get"])
			if op["operationId"] != httpwire.DocumentRow {
				t.Fatalf("the document has no GET %s operation %s", c.path, httpwire.DocumentRow)
			}
			if got := jsonOf(t, obj(obj(op["responses"])["200"])["content"]); got != `{"application/json":{}}` {
				t.Errorf("%s 200 content = %s, want a Raw row's application/json", httpwire.DocumentRow, got)
			}
		})
	}
	t.Run("the client calls it as a Raw GET", func(t *testing.T) {
		d, err := httpwire.Derive(hosttable.Ops(), nil)
		if err != nil {
			t.Fatal(err)
		}
		client := mustGen(t, tableRegistry(t, d).clientFile)
		for _, fn := range []string{"documentGet", "opsMetrics"} {
			want := "export function " + fn + "(opts?: ClientOpts): globalThis.Promise<ClientResult<globalThis.Blob, "
			if !strings.Contains(client, want) {
				t.Errorf("the client has no %q", want)
			}
		}
	})
}
