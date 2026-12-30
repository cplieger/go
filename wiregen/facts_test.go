package wiregen_test

import (
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/table"
)

// The rows of the live lists reach the document and the client like any row: a
// page takes their paths from the client.
func TestTheRowsOfTheLiveLists(t *testing.T) {
	d := derivedTable(t)
	doc := tableDoc(t, d)
	if got := operationOf(doc, rowNamed(t, d, "notes.get"))["x-changes"]; jsonOf(t, got) != `["notes"]` {
		t.Errorf("notes.get's x-changes = %v, want its list", got)
	}
	live := operationOf(doc, rowNamed(t, d, "lists.live"))
	if got := jsonOf(t, live["responses"]); !strings.Contains(got, `"lists":{"$ref":"#/components/schemas/ListsWord"}`) {
		t.Errorf("lists.live answers %s, want the lists event with its word", got)
	}
	client := mustGen(t, tableRegistry(t, d).clientFile)
	for _, want := range []string{"/api/lists/live", "/api/lists/now", "listsNow("} {
		if !strings.Contains(client, want) {
			t.Errorf("the client holds no %s", want)
		}
	}
	for _, gone := range []string{"KINDS", "LOGGED_SOURCES", "FEED_VERSION", "CHANGES"} {
		if strings.Contains(client, "export const "+gone) {
			t.Errorf("the client still exports %s", gone)
		}
	}
}

// A page learns from the document which fields a list searches, and from the
// client which orders it has and what stands behind its filters.
func TestAListInTheOneForm(t *testing.T) {
	d := derivedTable(t, withRowsNamed("notes.list"), func(tbl *httpwire.Table) {
		tbl.Endpoints = append(tbl.Endpoints, httpwire.Endpoint{
			Name: "notes.counted", Method: http.MethodGet, Path: "/all-notes/counted", Summary: "List and count", Description: "Lists the notes.",
			Query: reflect.TypeFor[table.CountedQuery](), Response: reflect.TypeFor[table.CountedNotes](), List: true, Access: fixtureSession,
		})
	})
	if got := jsonOf(t, operationOf(tableDoc(t, d), rowNamed(t, d, "notes.list"))["x-searches"]); got != `["text","label"]` {
		t.Errorf("notes.list's x-searches = %s, want its fields in their order", got)
	}
	dir := t.TempDir()
	if err := tableRegistry(t, d).Generate(t.Context(), wiregen.WithOpenAPIFiles(filepath.Join(dir, "openapi.json")), refFiles(dir)); err != nil {
		t.Fatal(err)
	}
	page, err := os.ReadFile(filepath.Join(dir, "api-reference.md"))
	if err != nil || !strings.Contains(string(page), "finds words in `text`, `label`") {
		t.Errorf("the reference does not say what the search looks into: %v", err)
	}
	types := mustGen(t, tableRegistry(t, d).typesFile)
	for _, want := range []string{`"-added"`, "counts?: ", "counts_more?: "} {
		if !strings.Contains(types, want) {
			t.Errorf("the types hold no %s", want)
		}
	}
}
