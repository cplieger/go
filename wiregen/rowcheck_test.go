package wiregen_test

import (
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/table"
)

// The expected words come from httpwire: Derive makes the check of a row with
// one, and IsSecret says which text is a secret.

// connections is the fixture table with a save that has a check and takes two
// secrets.
func connections(t *testing.T) *httpwire.Table {
	t.Helper()
	return derivedTable(t, func(tb *httpwire.Table) {
		tb.Endpoints = append(tb.Endpoints, httpwire.Endpoint{
			Name: "links.set", Method: http.MethodPost, Path: "/links/{id}/set", Summary: "Save a link", Description: "Saves a link.",
			Params: reflect.TypeFor[table.NoteParams](), Request: reflect.TypeFor[table.Link](), Response: reflect.TypeFor[table.Note](), Access: fixtureSession,
			Codes: []errcode.Code{"note_missing"}, Check: true, Warns: []errcode.Code{"slow_link", "open_link"},
		})
	})
}

func TestTheDocumentNamesTheCheckOfASave(t *testing.T) {
	d := connections(t)
	doc := tableDoc(t, d)
	if got, want := jsonOf(t, operationOf(doc, rowNamed(t, d, "links.set"))["x-check"]), `{"operation":"links.set.check","warns":["open_link","slow_link"]}`; got != want {
		t.Errorf("x-check is %s, want %s", got, want)
	}
	for _, ep := range tableRows(d) {
		if _, has := operationOf(doc, &ep)["x-check"]; has != ep.Check {
			t.Errorf("%s: x-check there %v, want %v", ep.Name, has, ep.Check)
		}
	}
	path, op := operationAt(doc, rowNamed(t, d, "links.set.check"))
	if !strings.HasSuffix(path, "/links/{id}/set/check") || op["requestBody"] == nil {
		t.Errorf("the check is at %q: %v", path, op)
	}
	client := mustGen(t, tableRegistry(t, d).clientFile)
	for _, want := range []string{`operation: "links.set.check"`, `"links.set.check": linksSetCheckEndpoint,`, "globalThis.Promise<ClientResult<Checked, LinksSetCheckError, 200>>"} {
		if !strings.Contains(client, want) {
			t.Errorf("the client has no %s", want)
		}
	}
}

func TestTheDocumentMarksASecret(t *testing.T) {
	d := connections(t)
	doc := tableDoc(t, d)
	body := obj(obj(obj(operationOf(doc, rowNamed(t, d, "links.set"))["requestBody"])["content"])["application/json"])
	props := obj(deref(doc, obj(body["schema"]))["properties"])
	for name, want := range map[string]string{
		"token":    `{"format":"password","maxLength":4096,"type":"string","writeOnly":true,"x-max-bytes":4096}`,
		"password": `{"format":"password","maxLength":40,"type":["string","null"],"writeOnly":true,"x-max-bytes":40}`,
		"address":  `{"maxLength":32,"type":"string","x-max-bytes":32}`,
	} {
		if got := jsonOf(t, props[name]); got != want {
			t.Errorf("%s is %s, want %s", name, got, want)
		}
	}
	types := mustGen(t, tableRegistry(t, d).typesFile)
	_, link, _ := strings.Cut(types, "export interface Link {")
	if link, _, _ = strings.Cut(link, "\n}"); !strings.Contains(link, "token?: string;") || !strings.Contains(link, "password: string | null;") {
		t.Errorf("the client's Link is %s", link)
	}
}

func TestTheReferenceSaysWhatACheckIs(t *testing.T) {
	dir := t.TempDir()
	r := newTestRegistry()
	r.Table, r.OpenAPI = connections(t), fixtureInfo()
	if err := r.Generate(t.Context(), wiregen.WithOpenAPIFiles(filepath.Join(dir, "openapi.json")), refFiles(dir)); err != nil {
		t.Fatal(err)
	}
	page, err := os.ReadFile(filepath.Join(dir, "api-reference.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"takes the same request, changes nothing and says what this call would refuse; it warns with `open_link`, `slow_link`",
		"a secret, sent and never answered",
	} {
		if !strings.Contains(string(page), want) {
			t.Errorf("the reference does not say %q", want)
		}
	}
}

func TestGenerateRefusesASecretInAnAnswer(t *testing.T) {
	r := newTestRegistry()
	r.Types = []wiregen.Type{wiregen.TypeRef[table.Link]()}
	err := generateErr(t, r)
	if err == nil || !strings.Contains(err.Error(), "is an httpwire.Secret, which a request carries and no answer") {
		t.Errorf("Generate = %v, want the secret refused", err)
	}
}
