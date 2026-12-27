package httpwire_test

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/cplieger/go/httpwire"
)

// exampleID is a path value of at most 32 bytes.
type exampleID string

func (exampleID) Bytes() (lo, hi int) { return 0, 32 }

type exampleRef struct {
	ID exampleID `json:"id"`
}

type exampleItem struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// itemDoc is the OpenAPI document wiregen writes for the table below; an app
// commits it and embeds it.
const itemDoc = `{
  "openapi": "3.1.0",
  "info": {"title": "items", "version": "1"},
  "paths": {
    "/api/items/{id}": {
      "get": {
        "operationId": "items.get",
        "summary": "Read an item",
        "parameters": [
          {"in": "path", "name": "id", "required": true, "schema": {"type": "string", "minLength": 1, "maxLength": 32}}
        ],
        "responses": {
          "200": {
            "description": "OK",
            "content": {"application/json": {"schema": {
              "type": "object",
              "properties": {"id": {"type": "string"}, "name": {"type": "string"}},
              "required": ["id", "name"]
            }}}
          }
        }
      }
    }
  }
}`

// A table row and its typed handler: the binder decodes the path value into
// its type, and a value outside its bounds names no resource, so it answers
// invalid_path without running the handler.
func ExampleNew() {
	catalog, err := httpwire.NewCatalog()
	if err != nil {
		fmt.Println(err)
		return
	}
	table := &httpwire.Table{
		Prefix:  "/api",
		Catalog: catalog,
		Endpoints: []httpwire.Endpoint{{
			Name: "items.get", Method: http.MethodGet, Path: "/items/{id}",
			Summary: "Read an item", Description: "Reads one item.",
			Params: reflect.TypeFor[exampleRef](), Response: reflect.TypeFor[exampleItem](),
			Access: httpwire.Access{Class: httpwire.Public},
		}},
		Areas: []httpwire.Area{{Name: "items", Description: "The items the app keeps."}},
	}
	get := func(_ context.Context, c httpwire.Call[exampleRef, httpwire.None, httpwire.None, httpwire.None]) (exampleItem, error) {
		return exampleItem{ID: string(c.Params.ID), Name: "first"}, nil
	}
	api, err := httpwire.New(table, []httpwire.Binding{httpwire.Bind("items.get", get)},
		httpwire.WithSchema([]byte(itemDoc)))
	if err != nil {
		fmt.Println(err)
		return
	}

	for _, target := range []string{"/api/items/a1", "/api/items/" + strings.Repeat("x", 33)} {
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, gatedRequest(http.MethodGet, target, http.NoBody))
		env, _ := httpwire.DecodeEnvelope(rec.Body.Bytes())
		fmt.Println(rec.Code, env.Code, rec.Header().Get("Wire-Version") != "")
	}
	// Output:
	// 200  true
	// 404 invalid_path true
}

// adminDoc is the admin table's document: its rows sit at the root.
const adminDoc = `{"openapi": "3.1.0", "info": {"title": "admin", "version": "1"}, "paths": {
  "/openapi.json": {"get": {"operationId": "document.get", "summary": "Read the API document",
    "description": "Answers this API's committed OpenAPI document.",
    "responses": {"200": {"description": "OK", "content": {"application/json": {"schema": {}}}}}}},
  "/status": {"get": {"operationId": "admin.status", "summary": "Read the status", "description": "Reads the server's status.",
    "responses": {"200": {"description": "OK", "content": {"application/json": {"schema": {
      "type": "object", "properties": {"up": {"type": "boolean"}}, "required": ["up"]}}}}}}}
}}`

type adminStatus struct {
	Up bool `json:"up"`
}

// An admin table served on its own listener, apart from the public one. In
// an app the listener is ownersock.Listen's, which admits only the server's
// own user, so the rows are Public: the socket is their admission.
func ExampleNew_adminSocket() {
	catalog, err := httpwire.NewCatalog()
	if err != nil {
		fmt.Println(err)
		return
	}
	description := httpwire.DescriptionAdapter()
	table := &httpwire.Table{
		Catalog: catalog,
		Endpoints: []httpwire.Endpoint{
			{
				Name: "admin.status", Method: http.MethodGet, Path: "/status",
				Summary: "Read the status", Description: "Reads the server's status.",
				Response: reflect.TypeFor[adminStatus](), Access: httpwire.Access{Class: httpwire.Public},
			},
		},
		Areas: []httpwire.Area{{Name: "admin", Description: "The server's own state."}},
		// The admin socket serves its document and its version, not the
		// reference or the catalog, which belong to the public listener.
		Adapters: []httpwire.AdapterUse{{
			Adapter: &description, Mount: []string{httpwire.DocumentRow, httpwire.VersionRow},
			Skip: []string{httpwire.ReferenceRow, httpwire.APICatalogRow},
		}},
	}
	status := func(context.Context, httpwire.Call[httpwire.None, httpwire.None, httpwire.None, httpwire.None]) (adminStatus, error) {
		return adminStatus{Up: true}, nil
	}
	api, err := httpwire.New(table, []httpwire.Binding{
		httpwire.Bind("admin.status", status),
	}, httpwire.WithSchema([]byte(adminDoc)))
	if err != nil {
		fmt.Println(err)
		return
	}

	dir, err := os.MkdirTemp("", "admin")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = os.RemoveAll(dir) }()
	sock := filepath.Join(dir, "admin.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		fmt.Println(err)
		return
	}
	srv := &http.Server{Handler: api, ReadHeaderTimeout: time.Second}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Close() }()

	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		},
	}}
	for _, path := range []string{"/status", "/openapi.json"} {
		res, err := client.Get("http://admin" + path)
		if err != nil {
			fmt.Println(err)
			return
		}
		body, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		fmt.Println(res.StatusCode, res.Header.Get("Content-Type"), path == "/status" || string(body) == adminDoc)
		if path == "/status" {
			fmt.Println(strings.TrimSpace(string(body)))
		}
	}
	// Output:
	// 200 application/json true
	// {"up":true}
	// 200 application/json true
}
